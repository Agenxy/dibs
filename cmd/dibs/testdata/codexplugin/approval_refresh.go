// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type fixtureApproval struct {
	Declaration string `json:"trusted_hash"`
	Content     string `json:"trusted_content_hash"`
	Enabled     *bool  `json:"enabled,omitempty"`
}

func approvalRefreshFixture(method string, params json.RawMessage) any {
	home := os.Getenv("CODEX_HOME")
	statePath := filepath.Join(home, "fixture-hook-approval.json")
	stored, _ := os.ReadFile(statePath)
	prior := map[string]fixtureApproval{}
	_ = json.Unmarshal(stored, &prior)
	const configVersion = "fixture-user-config-version"
	switch method {
	case "hooks/list":
		return approvalHookList(home, prior)
	case "config/read":
		return map[string]any{"layers": []map[string]any{{
			"name":    map[string]string{"type": "user", "file": filepath.Join(home, "config.toml")},
			"version": configVersion, "config": map[string]any{"hooks": map[string]any{
				"state": prior,
			}},
		}}}
	case "config/batchWrite":
		var write struct {
			ExpectedVersion string
			Edits           []struct {
				KeyPath string
				Value   map[string]fixtureApproval
			}
		}
		if json.Unmarshal(params, &write) != nil || len(write.Edits) != 1 ||
			write.Edits[0].KeyPath != "hooks.state" || len(write.Edits[0].Value) != 1 {
			panic("unexpected approval write")
		}
		if len(prior) != 0 && write.ExpectedVersion != configVersion {
			panic("refresh did not fence the user config version")
		}
		for key, value := range write.Edits[0].Value {
			if value.Declaration != "" {
				declaration, content, found := strings.Cut(value.Declaration, "/")
				if !found {
					panic("approval write must use the compound value from hooks/list")
				}
				value.Declaration, value.Content = declaration, content
			}
			prior[key] = value
		}
		body, _ := json.Marshal(prior)
		if err := os.WriteFile(statePath, body, 0o600); err != nil {
			panic(err)
		}
	}
	return map[string]any{}
}

func approvalHookList(home string, state map[string]fixtureApproval) any {
	var hooks []map[string]any
	for _, name := range []string{"dibs", "dibs-hooks"} {
		cache := filepath.Join(home, "plugins", "cache", "dibs", name)
		versions, err := os.ReadDir(cache)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || len(versions) != 1 {
			panic("approval fixture requires one installed version")
		}
		source := filepath.Join(cache, versions[0].Name(), "hooks.json")
		raw, err := os.ReadFile(source)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			panic(err)
		}
		id := name + "@dibs"
		key := id + ":hooks.json:stop:0:0"
		prior := state[key]
		declaration := fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
		content := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(versions[0].Name())))
		status := "untrusted"
		if prior.Declaration != "" {
			status = "modified"
			if prior.Declaration == declaration && prior.Content == content {
				status = "trusted"
			}
		}
		hooks = append(hooks, map[string]any{
			"key": key, "eventName": "stop", "handlerType": "mcpTool", "server": "dibs",
			"tool": "hook_poll", "pluginId": id, "sourcePath": source,
			"enabled":     prior.Enabled == nil || *prior.Enabled,
			"currentHash": declaration + "/" + content, "trustStatus": status,
		})
	}
	return map[string]any{"data": []map[string]any{{"hooks": hooks}}}
}
