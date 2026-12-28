// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

func TestHumanAuthorityMCPToolInventory(t *testing.T) {
	// Each group names the boundary in the implementation. A catalog entry
	// and a hidden dispatch arm both need an explicit decision. The main,
	// joined, and invitation transports share these dispatch arms after
	// applying their own method and tool scope.
	groups := map[string]string{
		"engine writer": `register resume update vouch_child sign_off prune claim_coordinator heartbeat
			declare undeclare send respond queue_update ack claim release force_release open_space join_space
			create_project join_project leave_project decline_project publish_project_charter leave_space
			watch_space lock_space post announce ack_announcement unlock_space evict merge_spaces
			adopt_agent retitle_space close_space admit`,
		"engine agent admission": `check_in seat_status diagnose_wake retry_antigravity_quota nudge put_blob
			upload download get_blob inbox read_mail mail_history read_space board list_projects
			all_mail broadcast events_since await_events queue_lock`,
		"engine recovery and admin admission": "host_credentials service_senders relocate recover_agent merge_agents settings",
		"invitation store admission":          "invite",
		"legacy bootstrap admission":          "human_unlock",
		"harness and coordination evidence":   "hook_poll hook_session hook_blocked spawned_agents guard_path bind_session",
	}
	classified := map[string]string{}
	for boundary, names := range groups {
		for _, name := range strings.Fields(names) {
			if other := classified[name]; other != "" {
				t.Errorf("%s has both %q and %q boundaries", name, other, boundary)
			}
			classified[name] = boundary
		}
	}

	dispatched := toolDispatchNames(t)
	defined := map[string]bool{}
	for _, tool := range toolDefs() {
		name, _ := tool["name"].(string)
		defined[name] = true
		if classified[name] == "" {
			t.Errorf("MCP catalog tool %q has no human authority classification", name)
		}
		if !dispatched[name] {
			t.Errorf("MCP catalog tool %q has no classified dispatch arm", name)
		}
	}
	for name := range dispatched {
		if classified[name] == "" {
			t.Errorf("MCP dispatch tool %q has no human authority classification", name)
		}
	}
	for name := range classified {
		if !defined[name] || !dispatched[name] {
			t.Errorf("human authority inventory retains missing MCP tool %q", name)
		}
	}
}

func toolDispatchNames(t *testing.T) map[string]bool {
	t.Helper()
	src, err := parser.ParseFile(token.NewFileSet(), "mcp.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range src.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "run" {
			continue
		}
		for _, stmt := range fn.Body.List {
			dispatch, ok := stmt.(*ast.SwitchStmt)
			if !ok {
				continue
			}
			name, ok := dispatch.Tag.(*ast.Ident)
			if ok && name.Name == "name" {
				return toolDispatchCases(t, dispatch)
			}
		}
	}
	t.Fatal("MCP tool dispatcher is missing or changed shape")
	return nil
}

func toolDispatchCases(t *testing.T, dispatch *ast.SwitchStmt) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, stmt := range dispatch.Body.List {
		for _, expr := range stmt.(*ast.CaseClause).List {
			lit, ok := expr.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Fatal("classify the nonliteral MCP tool dispatch arm")
			}
			name, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			names[name] = true
		}
	}
	return names
}
