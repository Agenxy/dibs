// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

func (b toolSchemas) projectTools() []map[string]any {
	id := b.str("Project ID from list_projects or register.")
	version := b.num("Exact charter version you accept or publish.")
	charter := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"outside_mail": map[string]any{"type": "string", "enum": []string{"open", "via_manager"}, "default": "open"},
	}}
	return []map[string]any{
		{
			"name":        "create_project",
			"description": "Create a chartered project with version 1 and no enrolled members.",
			"inputSchema": b.obj(map[string]any{
				"token": b.tok, "name": b.str("Project name."), "managers": b.stringArray("Current agent names or IDs."),
				"charter": charter,
			}, "token", "name", "managers"),
		},
		{
			"name":        "list_projects",
			"description": "Show project IDs, managers, current charters and members' accepted versions.",
			"inputSchema": b.obj(map[string]any{"token": b.tok}, "token"),
		},
		{
			"name":        "join_project",
			"description": "Join a project or accept its current charter version. Review it first.",
			"inputSchema": b.obj(map[string]any{"token": b.tok, "project_id": id, "charter_version": version},
				"token", "project_id", "charter_version"),
		},
		{
			"name":        "leave_project",
			"description": "Leave this project freely.",
			"inputSchema": b.obj(map[string]any{"token": b.tok, "project_id": id}, "token", "project_id"),
		},
		{
			"name":        "decline_project",
			"description": "Suppress this registration suggestion for your current host and directory.",
			"inputSchema": b.obj(map[string]any{"token": b.tok, "project_id": id}, "token", "project_id"),
		},
		{
			"name":        "publish_project_charter",
			"description": "Managers publish the next version. Members keep their accepted rules.",
			"inputSchema": b.obj(map[string]any{
				"token": b.tok, "project_id": id, "charter_version": version, "charter": charter,
			}, "token", "project_id", "charter_version", "charter"),
		},
	}
}

func fillProjectOp(op *core.Op, a *toolArgs, kind string) {
	op.Kind, op.ProjectID, op.ProjectVersion = kind, a.ProjectID, a.CharterVersion
	op.Name, op.ProjectManagers, op.ProjectCharter = strings.TrimSpace(a.Name), a.Managers, a.Charter
}
