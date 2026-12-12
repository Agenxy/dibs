// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

func (b toolSchemas) projectTools() []map[string]any {
	id := b.str("Project ID from list_projects.")
	version := b.num("Exact charter version.")
	charter := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"outside_mail": map[string]any{"type": "string", "enum": []string{"open", "via_manager"}, "default": "open"},
		"assignment": map[string]any{
			"type": "string", "enum": []string{"advisory", "manager_assigns"}, "default": "advisory",
		},
		"leave": map[string]any{"type": "string", "enum": []string{"free", "manager_approves"}, "default": "free"},
	}}
	return []map[string]any{
		{
			"name":        "create_project",
			"description": "Create an empty project.",
			"inputSchema": b.obj(map[string]any{
				"token": b.tok, "name": b.str("Project name."), "managers": b.stringArray("Current agent names or IDs."),
				"charter": charter,
			}, "token", "name", "managers"),
		},
		{
			"name":        "list_projects",
			"description": "List projects, accepted charters and linked directories.",
			"inputSchema": b.obj(map[string]any{"token": b.tok}, "token"),
		},
		{
			"name":        "join_project",
			"description": "Accept the current charter.",
			"inputSchema": b.obj(map[string]any{"token": b.tok, "project_id": id, "charter_version": version},
				"token", "project_id", "charter_version"),
		},
		{
			"name":        "leave_project",
			"description": "Leave or request approval under your accepted charter.",
			"inputSchema": b.obj(map[string]any{
				"token": b.tok, "project_id": id, "agent": b.str("Member to remove (person/admin)."),
			}, "token", "project_id"),
		},
		{
			"name":        "decline_project",
			"description": "Dismiss a suggestion for this host and directory.",
			"inputSchema": b.obj(map[string]any{"token": b.tok, "project_id": id}, "token", "project_id"),
		},
		{
			"name":        "publish_project_charter",
			"description": "Publish the next charter or export members.",
			"inputSchema": b.obj(map[string]any{
				"token": b.tok, "project_id": id, "charter_version": version, "charter": charter,
				"public_members": b.stringArray("Export these member IDs."),
			}, "token", "project_id", "charter_version", "charter"),
		},
	}
}

func fillProjectOp(op *core.Op, a *toolArgs, kind string) {
	op.Kind, op.ProjectID, op.ProjectVersion = kind, a.ProjectID, a.CharterVersion
	op.Name, op.ProjectManagers, op.ProjectCharter = strings.TrimSpace(a.Name), a.Managers, a.Charter
	if kind == core.OpProjectPublish {
		op.PublicMembers = a.PublicMembers
	}
}
