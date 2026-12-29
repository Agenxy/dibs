// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestRecoveryAdmissionRequiresSelfDescribingFenceShape(t *testing.T) {
	legacy := "sha256:" + strings.Repeat("a", 64)
	currentVersion, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(sharedRecoveryFencePrefix, "v"), ":"))
	if err != nil || currentVersion < 1 {
		t.Fatalf("invalid shared-process recovery prefix %q: %v", sharedRecoveryFencePrefix, err)
	}
	unknownPrefix := "v" + strconv.Itoa(currentVersion+1) + ":"
	for _, tc := range []struct {
		name, fence string
		valid       bool
	}{
		{"v1", legacy, true},
		{"v2", "v2:" + legacy, true},
		{"v3", "v3:" + legacy, true},
		{"v4", recoveryConsentV4Prefix + legacy, true},
		{"current", recoveryCurrentFencePrefix + legacy, true},
		{"shared-process", sharedRecoveryFencePrefix + legacy, true},
		{"shared-process-short", sharedRecoveryFencePrefix + legacy[:70], false},
		{"shared-process-long", sharedRecoveryFencePrefix + legacy + "a", false},
		{"nested-shared", sharedRecoveryFencePrefix + recoveryCurrentFencePrefix + legacy, false},
		{"empty", "", false},
		{"short", legacy[:70], false},
		{"long", legacy + "a", false},
		{"v2-short", "v2:" + legacy[:70], false},
		{"v2-long", "v2:" + legacy + "a", false},
		{"unknown-version", unknownPrefix + legacy, false},
		{"v3-short", "v3:" + legacy[:70], false},
		{"v3-long", "v3:" + legacy + "a", false},
		{"v4-short", recoveryConsentV4Prefix + legacy[:70], false},
		{"v4-long", recoveryConsentV4Prefix + legacy + "a", false},
		{"wrong-hash", "sha512:" + strings.Repeat("a", 64), false},
		{"wrong-v2-hash", "v2:sha512:" + strings.Repeat("a", 64), false},
		{"wrong-v4-hash", recoveryConsentV4Prefix + "sha512:" + strings.Repeat("a", 64), false},
		{"non-hex", "sha256:" + strings.Repeat("g", 64), false},
		{"upper-hex", "sha256:" + strings.Repeat("A", 64), false},
		{"v4-non-hex", recoveryConsentV4Prefix + "sha256:" + strings.Repeat("g", 64), false},
		{"v4-upper-hex", recoveryConsentV4Prefix + "sha256:" + strings.Repeat("A", 64), false},
		{"nested-prefix", "v2:v2:" + legacy, false},
		{"nested-v3-prefix", "v3:v3:" + legacy, false},
		{"mixed-prefix", "v3:v2:" + legacy, false},
		{"reverse-mixed-prefix", "v2:v3:" + legacy, false},
		{"nested-current-prefix", recoveryCurrentFencePrefix + recoveryCurrentFencePrefix + legacy, false},
		{"mixed-current-v3-prefix", recoveryCurrentFencePrefix + recoveryConsentV3Prefix + legacy, false},
		{"mixed-v3-current-prefix", recoveryConsentV3Prefix + recoveryCurrentFencePrefix + legacy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := &Op{Kind: OpSendMessage, MsgType: MsgRequest, Recovery: &RecoveryRequest{From: "source", Into: "survivor", SourceCreated: 1, SurvivorCreated: 2, CoordinatorCreated: 3, Fence: tc.fence}}
			err := admitRecoveryRequest(op)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
			if err != nil {
				var e *Error
				if !errors.As(err, &e) || e.Code != "E_BAD_ARG" || e.Hint == "" {
					t.Fatalf("malformed fence has no corrective refusal: %v", err)
				}
			}
		})
	}
}
