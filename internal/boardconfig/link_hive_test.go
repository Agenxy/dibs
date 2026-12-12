// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHiveLinkPolicyRequiresCompleteLocalPeerRuleAtLoad(t *testing.T) {
	hive, node := strings.Repeat("a", 64), strings.Repeat("b", 64)
	path := filepath.Join(t.TempDir(), "dibs.toml")
	base := "[link]\naddr = \"127.0.0.1:4780\"\n"
	policy := "accept_from_hive = \"" + hive + "\"\n"
	rule := "[link.accept_peer.\"" + node + "\"]\nalias = \"alpha\"\n"
	via := "via = \"127.0.0.1:14780\"\n"
	for _, test := range []struct {
		body string
		ok   bool
	}{
		{base, true},
		{base + policy, false},
		{base + rule + via, false},
		{base + policy + rule, false},
		{base + policy + rule + via, true},
	} {
		if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(filepath.Dir(path))
		if (err == nil) != test.ok {
			t.Fatalf("load returned %v for %q", err, test.body)
		}
		if test.ok && strings.Contains(test.body, "accept_from_hive") && cfg.Link.AcceptPeers[node].Via != "127.0.0.1:14780" {
			t.Fatalf("load lost the locally configured forwarding route: %+v", cfg.Link)
		}
	}
}
