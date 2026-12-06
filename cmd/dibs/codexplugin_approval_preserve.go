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
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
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
		if hook.inDibsRoot("dibs@dibs", root) && hook.Enabled != nil {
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
	legacy := maps.Clone(p.files)
	legacy["hooks.json"] = ""
	if !exactApprovalInventory(root, legacy) ||
		!plugins.CodexHookSourceShipped(filepath.Join(root, "hooks.json")) {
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
	var legacy, split map[string]json.RawMessage
	if json.Unmarshal(old, &legacy) != nil || json.Unmarshal(new, &split) != nil ||
		string(legacy["hooks"]) != `"./hooks.json"` {
		return false
	}
	delete(legacy, "hooks")
	delete(legacy, "version")
	delete(split, "version")
	a, _ := json.Marshal(legacy)
	b, _ := json.Marshal(split)
	return bytes.Equal(a, b)
}

func (h codexHook) inDibsRoot(pluginID, root string) bool {
	return h.PluginID == pluginID && filepath.Base(h.SourcePath) == "hooks.json" &&
		samePluginDirectory(filepath.Dir(h.SourcePath), root)
}

type savedHookApproval struct {
	Declaration string `json:"trusted_hash"`
	Content     string `json:"trusted_content_hash"`
	Enabled     *bool  `json:"enabled"`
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
	files, hookVersion, err := plugins.CodexHookPayload()
	base := plugins.CodexComponentCache(p.home, plugins.CodexHooksName)
	if err != nil || verifyCodexComponent(base, hookVersion, files) != nil {
		return current
	}
	root := filepath.Join(base, hookVersion)
	state, version := app.userHookApprovals(p.home)
	if version == "" {
		return current
	}
	refresh, disabled := eligibleHookApprovals(root, previous, current, state)
	if len(refresh) == 0 && len(disabled) == 0 {
		return current
	}
	if err := app.writeHookState(refresh, disabled, version); err != nil {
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

func (a savedHookApproval) hasChoice() bool {
	return a.Declaration != "" || a.Content != "" || a.Enabled != nil
}

func (a savedHookApproval) disabled() bool {
	return a.Enabled != nil && !*a.Enabled
}

func eligibleHookApprovals(
	root string, previous, current []codexHook, state map[string]savedHookApproval,
) (refresh []codexHook, disabled []string) {
	oldHooks := make(map[string]codexHook, len(previous))
	for _, hook := range previous {
		oldHooks[hook.Key] = hook
	}
	for _, h := range current {
		suffix, exists := strings.CutPrefix(h.Key, "dibs-hooks@dibs:hooks.json:")
		if !exists || !h.inDibsRoot("dibs-hooks@dibs", root) || state[h.Key].hasChoice() {
			continue // leave an existing choice for the companion alone
		}
		priorKey := "dibs@dibs:hooks.json:" + suffix
		old, known := oldHooks[priorKey]
		if !known {
			continue
		}
		saved := state[priorKey]
		if old.off() {
			if !saved.disabled() {
				continue
			}
			disabled = append(disabled, h.Key)
		}
		if canMigrateHookApproval(h, old, saved) {
			refresh = append(refresh, h)
		}
	}
	return refresh, disabled
}

func canMigrateHookApproval(h, old codexHook, saved savedHookApproval) bool {
	return h.TrustStatus == "untrusted" && h.Enabled != nil && *h.Enabled &&
		old.TrustStatus == "trusted" && priorHookApprovalMatches(h, old, saved)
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

func priorHookApprovalMatches(h, previous codexHook, stored savedHookApproval) bool {
	declaration, content, combined := strings.Cut(h.CurrentHash, "/")
	return combined && declaration != "" && content != "" && stored.Content != "" &&
		stored.Declaration == declaration && previous.CurrentHash == stored.Declaration+"/"+stored.Content
}
