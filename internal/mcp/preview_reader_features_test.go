// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestCanonicalRecoveryMCPWritesReaderFenceBeforeDataAndApprovesAfterRestart(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, direction := range []string{"survivor", "coordinator"} {
			t.Run(version+"/"+direction, func(t *testing.T) {
				f := recoveryFixture(t, version)
				request, approver := recoveryRequest, f.lead
				if direction == "coordinator" {
					request, approver = coordinatorRecoveryRequest, f.into
				}
				serial := request(f)
				f.stop()
				assertCanonicalPreviewMarkerBeforeData(t, f.dir, "recovery")
				f.srv, f.e, f.stop = supportedMergeServer(t, f.dir)
				approved := f.call("respond", map[string]any{
					"token": approver["token"], "msg_serial": serial, "disposition": "approve",
				})
				if approved["recovered"] == nil {
					t.Fatal("current reader lost the new-format pending consent")
				}
				f.call("read_mail", map[string]any{"token": f.into["token"], "msg_serial": f.mail})
			})
		}
	}
}

func TestCanonicalMergeMCPWritesReaderFenceBeforeDataAndApprovesAfterRestart(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			f := newSupportedMerge(t, version)
			human, token, err := f.e.HumanAgent(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			f.call("check_in", map[string]any{"token": token})
			plan := f.call("merge_agents", f.args())
			request := f.call("send", map[string]any{
				"token": f.lead["token"], "to": "human", "type": "request", "body": "typed merge",
				"merge": map[string]any{"from": f.source["agent_id"], "into": f.into["agent_id"], "fence": plan["fence"]},
			})
			f.stop()
			assertCanonicalPreviewMarkerBeforeData(t, f.dir, "merge")
			f.srv, f.e, f.stop = supportedMergeServer(t, f.dir)
			actor, token, err := f.e.HumanAgent(t.Context())
			if err != nil || actor != human {
				t.Fatal("restart lost the actual human's identity", err)
			}
			f.call("respond", map[string]any{"token": token, "msg_serial": request["msg_serial"], "disposition": "approve"})
			f.call("read_mail", map[string]any{"token": f.into["token"], "msg_serial": f.mail})
		})
	}
}

func assertCanonicalPreviewMarkerBeforeData(t *testing.T, dir, kind string) {
	t.Helper()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	marker, data, markers := uint64(0), uint64(0), 0
	for scan.Scan() {
		var line ledger.Line
		if err := json.Unmarshal(scan.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if err := box.DecryptOp(line.Op); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(line.Op.RequiredFeatures, core.FeatureCanonicalPreviewCollections) {
			if line.Op.Kind != core.OpRequireV24Features {
				t.Fatal("canonical preview requirement used the wrong reader generation")
			}
			marker, markers = line.S, markers+1
		}
		var fence, prefix string
		switch kind {
		case "recovery":
			if line.Op.Recovery == nil {
				continue
			}
			fence, prefix = line.Op.Recovery.Fence, "v4:sha256:"
		case "merge":
			if line.Op.Merge == nil {
				continue
			}
			fence, prefix = line.Op.Merge.Fence, "merge:v3:sha256:"
		default:
			t.Fatal("setup: unknown preview kind", kind)
		}
		if !strings.HasPrefix(fence, prefix) {
			t.Fatal("fresh MCP preview did not record its explicit canonical encoding", kind)
		}
		data = line.S
		break
	}
	if err := scan.Err(); err != nil || markers != 1 || marker == 0 || data <= marker {
		t.Fatalf("canonical data preceded its exact reader fence: markers=%d marker=%d data=%d err=%v", markers, marker, data, err)
	}
}
