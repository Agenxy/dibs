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

const fixtureStopKey = "dibs@dibs:hooks.json:stop:0:0"

type fixtureApproval struct {
	Declaration string `json:"trusted_hash"`
	Content     string `json:"trusted_content_hash"`
}

func approvalRefreshFixture(method string, params json.RawMessage) any {
	home := os.Getenv("CODEX_HOME")
	statePath := filepath.Join(home, "fixture-hook-approval.json")
	stored, _ := os.ReadFile(statePath)
	var prior fixtureApproval
	_ = json.Unmarshal(stored, &prior)
	const configVersion = "fixture-user-config-version"
	switch method {
	case "hooks/list":
		return approvalHookList(home, prior)
	case "config/read":
		return map[string]any{"layers": []map[string]any{{
			"name":    map[string]string{"type": "user", "file": filepath.Join(home, "config.toml")},
			"version": configVersion, "config": map[string]any{"hooks": map[string]any{
				"state": map[string]fixtureApproval{fixtureStopKey: prior},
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
		if prior.Declaration != "" && write.ExpectedVersion != configVersion {
			panic("refresh did not fence the user config version")
		}
		declaration, content, found := strings.Cut(write.Edits[0].Value[fixtureStopKey].Declaration, "/")
		if !found {
			panic("approval write must use the compound value from hooks/list")
		}
		if source := os.Getenv("DIBS_TEST_APPROVAL_PENDING_SOURCE"); source != "" &&
			content == fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(filepath.Base(source)))) {
			if _, err := os.Stat(source); !os.IsNotExist(err) {
				panic("marketplace source already visible when saving the candidate approval")
			}
		}
		body, _ := json.Marshal(fixtureApproval{declaration, content})
		if err := os.WriteFile(statePath, body, 0o600); err != nil {
			panic(err)
		}
	}
	return map[string]any{}
}

func approvalHookList(home string, prior fixtureApproval) any {
	cache := filepath.Join(home, "plugins", "cache", "dibs", "dibs")
	versions, err := os.ReadDir(cache)
	if err != nil || len(versions) != 1 {
		panic("approval fixture requires an installed version")
	}
	source := filepath.Join(cache, versions[0].Name(), "hooks.json")
	raw, err := os.ReadFile(source)
	if err != nil {
		panic(err)
	}
	declaration := fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
	content := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(versions[0].Name())))
	status := "untrusted"
	if prior.Declaration != "" {
		status = "modified"
		if prior.Declaration == declaration && prior.Content == content {
			status = "trusted"
		}
	}
	return map[string]any{"data": []map[string]any{{"hooks": []map[string]any{{
		"key": fixtureStopKey, "eventName": "stop", "handlerType": "mcpTool", "server": "dibs",
		"tool": "hook_poll", "pluginId": "dibs@dibs", "sourcePath": source, "enabled": true,
		"currentHash": declaration + "/" + content, "trustStatus": status,
	}}}}}
}
