// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
)

type priorHookApproval struct {
	previous []codexHook
	updated  []codexHook
	reason   string
}

// Resolve both sides with Codex before publishing the candidate. The staged
// probe has its own config and cache, so it cannot publish into this profile.
// Carry forward only a saved user approval for the same enabled shipped hook.
func (p *codexPluginPlan) prepareHookApproval() (priorHookApproval, error) {
	root, reason := p.previousApprovalRoot()
	if reason != "" {
		return priorHookApproval{reason: reason}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		return priorHookApproval{}, fmt.Errorf("could not inspect existing Codex hook approval before publishing: %w", err)
	}
	defer app.close()
	// Fence the live approval check as well as the staged probe. An edit
	// during either must invalidate this install's write.
	state, version := app.userHookApprovals(p.home)
	hooks, err := app.dibsHooksAt(p.home)
	if err != nil {
		return priorHookApproval{}, fmt.Errorf("could not read the existing Codex hook list before publishing: %w", err)
	}
	approval := priorHookApproval{previous: slices.DeleteFunc(hooks, func(h codexHook) bool {
		return h.TrustStatus != "trusted" || h.Enabled == nil || !*h.Enabled || !h.inDibsRoot(root)
	})}
	if len(approval.previous) == 0 {
		return priorHookApproval{reason: "Codex reported no enabled trusted Dibs hook in the previous cache root"}, nil
	}
	if version == "" {
		return approval, errors.New("missing versioned Codex user approval configuration before publishing")
	}
	candidate, err := p.stagedHooks(ctx)
	if err != nil {
		return approval, err
	}
	approval.updated = eligibleHookApprovals(approval.previous, candidate, state)
	if len(approval.updated) == 0 {
		approval.reason = "no verified prior approval matched the current hook declaration and saved content"
		return approval, nil
	}
	if err := p.saveHookApproval(app, approval.updated, version); err != nil {
		return approval, fmt.Errorf("could not save carried-forward Codex hook approval before publishing: %w", err)
	}
	approval.reason = "Codex did not report the carried-forward approval after publishing"
	return approval, nil
}

func (p *codexPluginPlan) stagedHooks(ctx context.Context) ([]codexHook, error) {
	stage, err := os.MkdirTemp("", "dibs-codex-approval-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(stage) }() // #nosec G703 -- private scratch Codex profile
	candidateRoot := filepath.Join(plugins.CodexCacheBase(stage), p.version)
	if err := p.stageForHookApproval(stage, candidateRoot); err != nil {
		return nil, err
	}
	probe, err := startAppServerForHome(ctx, p.bin, stage)
	if err != nil {
		return nil, fmt.Errorf("starting Codex to inspect the staged hooks: %w", err)
	}
	defer probe.close()
	candidate, err := probe.dibsHooksAt(stage)
	if err != nil {
		return nil, fmt.Errorf("could not read staged Codex hooks before publishing: %w", err)
	}
	candidate = slices.DeleteFunc(candidate, func(h codexHook) bool { return !h.inDibsRoot(candidateRoot) })
	if len(candidate) == 0 {
		return nil, errors.New("no staged Dibs hooks reported by Codex before publishing")
	}
	return candidate, nil
}

func (p *codexPluginPlan) saveHookApproval(app *appServer, hooks []codexHook, version string) error {
	if err := app.trustAtVersion(hooks, version); err != nil {
		return err
	}
	saved, _ := app.userHookApprovals(p.home)
	for _, h := range hooks {
		if saved[h.Key].hash() != h.CurrentHash {
			return errors.New("saved approval could not be confirmed by Codex")
		}
	}
	return nil
}

func (p *codexPluginPlan) stageForHookApproval(stage, root string) error {
	if err := p.writePayload(root); err != nil {
		return fmt.Errorf("stage the verified Codex plugin: %w", err)
	}
	if !plugins.ExactCodexInventory(root, p.files) || p.verifyFiles(root) != nil {
		return errors.New("the staged Dibs plugin could not be verified")
	}
	return writePluginFile(filepath.Join(stage, "config.toml"), []byte("[plugins.\"dibs@dibs\"]\nenabled = true\n"))
}

func (p *codexPluginPlan) previousApprovalRoot() (root, reason string) {
	entries, err := os.ReadDir(p.cacheBase())
	switch {
	case os.IsNotExist(err), err == nil && len(entries) == 0:
		return "", "no previous Dibs plugin cache was present"
	case err != nil:
		return "", "the previous Dibs plugin cache could not be read: " + err.Error()
	case len(entries) != 1 || !entries[0].IsDir():
		return "", "the previous Dibs plugin cache did not contain a single unambiguous version directory"
	}
	root = filepath.Join(p.cacheBase(), entries[0].Name())
	if !plugins.ExactCodexInventory(root, p.files) {
		return "", "the previous Dibs plugin inventory differs from the installed payload"
	}
	shipped, ok := plugins.For("codex")
	if !ok || p.files["hooks.json"] != shipped.Files["hooks.json"] ||
		!plugins.CodexHookSourceShipped(filepath.Join(root, "hooks.json")) {
		return "", "the previous or staged Dibs hook bytes differ from the shipped declaration"
	}
	// #nosec G304 G703 -- regular, fixed files in the preceding Dibs cache root.
	mcp, err := os.ReadFile(filepath.Join(root, ".mcp.json"))
	if err != nil {
		return "", "the previous Dibs MCP wiring could not be read: " + err.Error()
	}
	if string(mcp) != p.files[".mcp.json"] {
		return "", "the Dibs MCP wiring changed"
	}
	// #nosec G304 G703 -- same verified inventory, fixed manifest path.
	manifest, err := os.ReadFile(filepath.Join(root, ".codex-plugin", "plugin.json"))
	if err != nil {
		return "", "the previous Dibs plugin manifest could not be read: " + err.Error()
	}
	if !sameApprovalManifest(manifest, []byte(p.files[".codex-plugin/plugin.json"])) {
		return "", "the Dibs plugin manifest changed or could not be verified"
	}
	return root, ""
}

func sameApprovalManifest(old, new []byte) bool {
	withoutVersion := func(data []byte) []byte {
		var manifest map[string]json.RawMessage
		if json.Unmarshal(data, &manifest) != nil || len(manifest) == 0 {
			return nil
		}
		delete(manifest, "version")
		body, _ := json.Marshal(manifest)
		return body
	}
	a, b := withoutVersion(old), withoutVersion(new)
	return a != nil && bytes.Equal(a, b)
}

func (h codexHook) inDibsRoot(root string) bool {
	return h.PluginID == "dibs@dibs" && filepath.Base(h.SourcePath) == "hooks.json" &&
		samePluginDirectory(filepath.Dir(h.SourcePath), root)
}

type savedHookApproval struct {
	Declaration string `json:"trusted_hash"`
	Content     string `json:"trusted_content_hash"`
}

func (a savedHookApproval) hash() string { return a.Declaration + "/" + a.Content }

// Codex exposes the config version and the prior approval through config/read.
// The expected version lets a concurrent operator edit take precedence.
func (a *appServer) userHookApprovals(home string) (map[string]savedHookApproval, string) {
	var result struct {
		Layers []struct {
			Name    struct{ Type, File, Profile string }
			Version string
			Config  struct {
				Hooks struct{ State map[string]savedHookApproval }
			}
		}
	}
	if err := a.call("config/read", map[string]bool{"includeLayers": true}, &result); err != nil {
		return nil, ""
	}
	for _, layer := range result.Layers {
		if layer.Name.Type == "user" && layer.Name.Profile == "" && filepath.Base(layer.Name.File) == "config.toml" &&
			samePluginDirectory(filepath.Dir(layer.Name.File), home) {
			return layer.Config.Hooks.State, layer.Version
		}
	}
	return nil, ""
}

// Restore only hashes still equal to this install's write. Keep unrelated
// config and operator edits, and let Codex enforce the latest config version.
func (p *codexPluginPlan) restoreHookApproval(approval priorHookApproval) error {
	if len(approval.updated) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		return fmt.Errorf("restoring prior Codex hook approval: %w", err)
	}
	defer app.close()
	state, version := app.userHookApprovals(p.home)
	if version == "" {
		return errors.New("restoring prior Codex hook approval: no versioned user configuration")
	}
	var restore []codexHook
	for _, current := range approval.updated {
		if state[current.Key].hash() != current.CurrentHash {
			continue
		}
		for _, previous := range approval.previous {
			if previous.Key == current.Key {
				restore = append(restore, previous)
				break
			}
		}
	}
	if len(restore) == 0 {
		return nil
	}
	if err := app.trustAtVersion(restore, version); err != nil {
		return fmt.Errorf("restoring prior Codex hook approval: %w", err)
	}
	return nil
}

func eligibleHookApprovals(previous, current []codexHook, state map[string]savedHookApproval) []codexHook {
	var refresh []codexHook
	for _, h := range current {
		if h.TrustStatus == "untrusted" && h.Enabled != nil && *h.Enabled &&
			priorHookApprovalMatches(h, previous, state[h.Key]) {
			refresh = append(refresh, h)
		}
	}
	return refresh
}

func reportCarriedHookApprovals(out io.Writer, verified, updated []codexHook) {
	for _, approved := range verified {
		for _, h := range updated {
			if approved.Key == h.Key && approved.CurrentHash == h.CurrentHash && approved.TrustStatus == "trusted" {
				_, _ = fmt.Fprintf(out, "Codex carried forward prior Dibs hook approval for %s.\n", h.EventName)
			}
		}
	}
}

func priorHookApprovalMatches(h codexHook, previous []codexHook, stored savedHookApproval) bool {
	declaration, content, combined := strings.Cut(h.CurrentHash, "/")
	if !combined || declaration == "" || content == "" || stored.Content == "" || stored.Content == content ||
		stored.Declaration != declaration {
		return false
	}
	for _, old := range previous {
		if old.Key == h.Key && old.CurrentHash == stored.hash() {
			return true
		}
	}
	return false
}
