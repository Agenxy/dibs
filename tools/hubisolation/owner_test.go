// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDarwinNobodyUIDUsesUnsignedKernelRepresentation(t *testing.T) {
	if normalizedID(-2) != 4294967294 || normalizedID(501) != 501 || normalizedID(0) != 0 {
		t.Fatal("Go and id disagree about the same kernel UID")
	}
}

func TestOwnerPolicyNeedsNamedExplicitDenialEvenWithExitZero(t *testing.T) {
	if !ownerSudoResult("nobody", []byte("User nobody is not allowed to run sudo on fixture."), nil).pass {
		t.Fatal("macOS EXIT0 denial refused")
	}
	for _, tc := range []struct {
		body string
		err  error
	}{
		{"User admin is not allowed to run sudo", nil},
		{"a password is required", errors.New("exit1")},
		{"User nobody may run the following commands: (ALL) ALL", nil},
		{"User nobody is not allowed to run sudo", errors.New("query did not complete")},
	} {
		if ownerSudoResult("nobody", []byte(tc.body), tc.err).pass {
			t.Fatal("unknown or granted policy passed")
		}
	}
}

func TestReceiptBindsExactPathsIdentityTransportAndTime(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "receipt.json")
	now := time.Now().UTC()
	plan := auditPlan{
		User: "synthetic-limited", UID: os.Getuid() + 1, Primary: 4777, Join: 4779, CAHash: "public-ca",
		Targets: []auditTarget{{"board", filepath.Join(dir, "protected"), true}},
	}
	r := receipt{
		Version: 1, OwnerUID: os.Getuid(), User: plan.User, UID: plan.UID, Primary: plan.Primary, Join: plan.Join,
		PathListSHA256: plan.pathHash(), PlanSHA256: plan.hash(), Created: now,
	}
	if err := writeReceipt(path, r); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := digest(b)
	if err := verifyReceipt(path, hash, plan, now); err != nil {
		t.Fatal(err)
	}
	if err := verifyReceipt(path, hash, plan, now.Add(16*time.Minute)); err == nil {
		t.Fatal("stale receipt passed")
	}
	if err := verifyReceipt(path, "", plan, now); err == nil {
		t.Fatal("unpinned receipt passed")
	}
	variants := []auditPlan{plan, plan, plan, plan, plan, plan}
	variants[0].UID++
	variants[1].User = "another-user"
	variants[2].Primary++
	variants[3].PrimaryTLS = true
	variants[4].CAHash = "another-ca"
	variants[5].Targets = []auditTarget{{"board", filepath.Join(dir, "typo"), true}}
	for _, changed := range variants {
		if verifyReceipt(path, hash, changed, now) == nil {
			t.Fatal("changed audit inputs passed")
		}
	}
	if err := writeReceipt(path, r); err == nil {
		t.Fatal("receipt overwritten")
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if verifyReceipt(path, hash, plan, now) == nil {
		t.Fatal("writable receipt passed")
	}
}
