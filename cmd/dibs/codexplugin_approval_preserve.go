// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The previous approval comes from Codex itself, before replacing its cache.
// Only an enabled, already trusted hook in the prior installed Dibs root can
// carry approval forward. The manifest and MCP wiring must also agree.
func (p *codexPluginPlan) previousHookApproval() []codexHook {
	root := p.previousApprovalRoot()
	if root == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		return nil
	}
	defer app.close()
	hooks, err := app.dibsHooks()
	if err != nil {
		return nil
	}
	var trusted []codexHook
	for _, hook := range hooks {
		if hook.TrustStatus == "trusted" && hook.Enabled != nil && *hook.Enabled && hook.inDibsRoot(root) {
			trusted = append(trusted, hook)
		}
	}
	return trusted
}

func (p *codexPluginPlan) previousApprovalRoot() string {
	entries, err := os.ReadDir(p.cacheBase())
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return ""
	}
	root := filepath.Join(p.cacheBase(), entries[0].Name())
	if !exactApprovalInventory(root, p.files) {
		return ""
	}
	// #nosec G304 G703 -- regular, fixed files in the preceding Dibs cache root.
	mcp, err := os.ReadFile(filepath.Join(root, ".mcp.json"))
	if err != nil || string(mcp) != p.files[".mcp.json"] {
		return ""
	}
	// #nosec G304 G703 -- same verified inventory, fixed manifest path.
	manifest, err := os.ReadFile(filepath.Join(root, ".codex-plugin", "plugin.json"))
	if err != nil || !sameApprovalManifest(manifest, []byte(p.files[".codex-plugin/plugin.json"])) {
		return ""
	}
	return root
}

func exactApprovalInventory(root string, files map[string]string) bool {
	// #nosec G703 -- inspect only the previous or verified new version below the local Dibs cache.
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return false
	}
	count := 0
	err = fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if entry.IsDir() {
			for file := range files {
				if strings.HasPrefix(file, path+"/") {
					return nil
				}
			}
			return fs.ErrInvalid
		}
		if _, expected := files[path]; !expected || !entry.Type().IsRegular() {
			return fs.ErrInvalid
		}
		count++
		return nil
	})
	return err == nil && count == len(files)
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
) []codexHook {
	root := filepath.Join(p.cacheBase(), p.version)
	if !exactApprovalInventory(root, p.files) || p.verifyFiles(root) != nil {
		return current
	}
	state, version := app.userHookApprovals(p.home)
	if version == "" {
		return current
	}
	refresh := eligibleHookApprovals(root, previous, current, state)
	if len(refresh) == 0 {
		return current
	}
	if err := app.trustAtVersion(refresh, version); err != nil {
		_, _ = fmt.Fprintln(out, "Codex could not carry forward prior hook approval. "+
			"Review approval with `dibs codex-hooks`.")
		return current
	}
	verified, err := app.dibsHooks()
	if err != nil || len(verified) != len(current) {
		_, _ = fmt.Fprintln(out, "Codex could not verify carried-forward hook approval. "+
			"Run `dibs codex-hooks` to inspect it.")
		return current
	}
	reportCarriedHookApprovals(out, verified, refresh)
	return verified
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
