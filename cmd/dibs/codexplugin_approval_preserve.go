// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
)

type priorHookApproval struct {
	hooks  []codexHook
	reason string
}

// The previous approval comes from Codex itself, before replacing its cache.
// Only an enabled, already trusted hook in the prior installed Dibs root can
// carry approval forward. The manifest and MCP wiring must also agree.
func (p *codexPluginPlan) previousHookApproval() priorHookApproval {
	root, reason := p.previousApprovalRoot()
	if reason != "" {
		return priorHookApproval{reason: reason}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		return priorHookApproval{reason: "the prior Codex app-server could not start: " + err.Error()}
	}
	defer app.close()
	hooks, err := app.dibsHooks()
	if err != nil {
		return priorHookApproval{reason: "Codex could not read the prior hook list: " + err.Error()}
	}
	var trusted []codexHook
	for _, hook := range hooks {
		if hook.TrustStatus == "trusted" && hook.Enabled != nil && *hook.Enabled && hook.inDibsRoot(root) {
			trusted = append(trusted, hook)
		}
	}
	if len(trusted) == 0 {
		return priorHookApproval{reason: "Codex reported no enabled trusted Dibs hook in the previous cache root"}
	}
	return priorHookApproval{hooks: trusted}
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

func (p *codexPluginPlan) preserveHookApproval(
	out io.Writer, app *appServer, previous, current []codexHook,
) ([]codexHook, string) {
	root := filepath.Join(p.cacheBase(), p.version)
	if !plugins.ExactCodexInventory(root, p.files) || p.verifyFiles(root) != nil {
		return current, "the newly installed Dibs plugin could not be verified"
	}
	state, version := app.userHookApprovals(p.home)
	if version == "" {
		return current, "Codex did not provide a versioned user approval configuration"
	}
	refresh := eligibleHookApprovals(root, previous, current, state)
	if len(refresh) == 0 {
		return current, "no verified prior approval matched the current hook declaration and saved content"
	}
	if err := app.trustAtVersion(refresh, version); err != nil {
		return current, "Codex declined to carry forward prior hook approval: " + err.Error()
	}
	verified, err := app.dibsHooks()
	if err != nil || len(verified) != len(current) {
		return current, "Codex could not verify the carried-forward approval"
	}
	reportCarriedHookApprovals(out, verified, refresh)
	return verified, "some hooks still lack a confirmed approval for their current declaration and content"
}

func eligibleHookApprovals(root string, previous, current []codexHook, state map[string]savedHookApproval) []codexHook {
	var refresh []codexHook
	for _, h := range current {
		if h.TrustStatus == "modified" && h.Enabled != nil && *h.Enabled && h.inDibsRoot(root) &&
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
		if old.Key == h.Key && old.CurrentHash == stored.Declaration+"/"+stored.Content {
			return true
		}
	}
	return false
}
