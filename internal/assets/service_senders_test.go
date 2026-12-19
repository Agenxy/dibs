// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package assets

import (
	"os/exec"
	"testing"
)

func TestServiceRowsShowStaleGrantsWithoutAgentLifecycle(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal("bun is required for the service rendering proof")
	}
	js := BoardJS() + `
const html=Board.servicesHTML([{id:"job",name:"<job>",kind:"service",recipients:["allowed"],stale_recipients:["allowed"]}]);
if(!html.includes("Service")||!html.includes("stale grant")||!html.includes("re-mint")||!html.includes("&lt;job&gt;")||html.includes("data-agent=")||html.includes("sleeping")||html.includes("unreachable"))throw new Error(html);
if(!html.includes("No human paging (low/normal only)"))throw new Error(html);
const paging=Board.servicesHTML([{id:"pager",name:"pager",may_alert_human:true}]);
if(!paging.includes("Human paging allowed (high/urgent)"))throw new Error(paging);
`
	if out, err := exec.Command(bun, "-e", js).CombinedOutput(); err != nil {
		t.Fatalf("service row rendering: %v %s", err, out)
	}
}
