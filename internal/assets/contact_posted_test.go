// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package assets

import (
	"os/exec"
	"testing"
)

func TestContactRendererShowsPostingTimeWithoutClaimingMailWasRead(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun unavailable")
	}
	js := BoardJS() + `
const stamp = "2026-10-09T17:00:00Z";
const html = Board.contactAlertsHTML([{recipient:"worker", oldest_serial:42, count:3, notified_at:stamp}]);
if (!html.includes(stamp) || !html.includes("posted") || !html.includes("still unread") || html.includes("not yet confirmed")) throw new Error(html);
const unposted = Board.contactAlertsHTML([{recipient:"worker", oldest_serial:42, count:3}]);
if (!unposted.includes("not yet confirmed") || unposted.includes("posted at")) throw new Error(unposted);
const link = "codex://threads/019ffe52-0eaf-7f60-81cc-6ab1298d76ec";
const open = Board.contactAlertsHTML([{recipient:"worker", open_hint:"open ChatGPT on Workstation; thread "+link}]);
if (!open.includes(link) || !open.includes("Workstation")) throw new Error(open);
const capacity = Board.contactAlertsHTML([{recipient:"worker", mailbox_full:true, oldest_serial:42, count:1}]);
if (!capacity.includes("read mail to free capacity") || capacity.includes("human") || capacity.includes("not yet confirmed")) {
  throw new Error(capacity);
}
const escaped = Board.contactAlertsHTML([{recipient:"worker", notified_at:"<script>", open_hint:"<img src=x>"}]);
if (escaped.includes("<script>") || !escaped.includes("&lt;script&gt;") || !escaped.includes("&lt;img src=x&gt;")) throw new Error(escaped);
const claude = "claude://code/continue?session=local_08697f65-6786-4c61-96f8-9af1aa07b24e";
const cold = Board.contactAlertsHTML([], {since:stamp, seats:[
  {name:"lead<&", open_url:claude}, {name:"worker", open_url:"https://example.invalid"}
]});
if (!cold.includes("2 Claude Desktop seats cold since " + stamp) || !cold.includes('href="' + claude + '"') ||
    !cold.includes("lead&lt;&amp;") || cold.includes("example.invalid")) throw new Error(cold);
`
	if out, err := exec.Command(bun, "-e", js).CombinedOutput(); err != nil {
		t.Fatalf("shared contact renderer lost posting evidence: %v: %s", err, out)
	}
}
