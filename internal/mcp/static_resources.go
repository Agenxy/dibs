// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

// Only descriptors are static. Their content, authority and per-agent data
// remain behind the real daemon's resources/read path, never the bootstrap.
func staticResources() map[string]any {
	return cacheable(map[string]any{"resources": []map[string]any{
		{
			"uri": "dibs://board", "name": "board", "description": "Full public board: all agents, slots, claims",
			"mimeType": "application/json",
		},
		{
			"uri": "dibs://inbox", "name": "inbox", "description": "Your agent's mailbox: subscribe via " +
				"subscriptions/listen to be notified of new mail (requires an agent token in _meta['" +
				metaTokenKey + "'])",
			"mimeType": "application/json",
		},
		{
			"uri": "dibs://skills", "name": "skills",
			"description": "How to work with Dibs well: the counterintuitive parts, the " +
				"mistakes that look like success, and the defaults that are not what you would " +
				"guess. Read this once on your first connection: it is short, and it is the " +
				"difference between using the protocol and using it correctly.",
			"mimeType": "text/markdown",
		},
		{
			"uri": "dibs://staff", "name": "staff",
			"description": "For COORDINATORS and ADMINS: what the role lets you do, what it " +
				"deliberately does not, and the two-step reconciliation for an agent that " +
				"forked a sibling. Ordinary agents do not need it; role-holders do, and " +
				"`prune`'s own description understates what a coordinator may prune.",
			"mimeType": "text/markdown",
		},
		{
			"uri": "dibs://plugin", "name": "plugin",
			"description": "The Dibs plugin for YOUR harness: the actual files, plus " +
				"an ordered setup procedure where every step carries its own check. " +
				"Read it once on your first connection: on some harnesses it turns mail " +
				"from something you must remember to poll for into something that " +
				"arrives in your session, and nothing else advertises that it exists.",
			"mimeType": "application/json",
		},
		uiResourceDescriptor(),
	}}, ttlStatic, scopePublic)
}
