// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDoctorPrivateAuditPassesBeyondOldEntryLimit(t *testing.T) {
	dir := usedDoctorProfile(t)
	for i := range 4200 {
		usedDoctorFile(t, filepath.Join(dir, fmt.Sprintf("part-%05d", i)), 0o600)
	}
	report, out, err := usedDoctorReport(t)
	if err != nil || !report.Healthy || strings.Contains(out, "INCOMPLETE") {
		t.Fatalf("complete private tree still truncated at the old entry limit: err=%v report=%s", err, out)
	}
}

func privateAuditText(d *diagnosis) string {
	var out strings.Builder
	for _, check := range d.checks {
		fmt.Fprintln(&out, check.What, check.Fix)
	}
	return out.String()
}

func TestDoctorPrivateAuditCurrentBoardPrecedesOtherProfiles(t *testing.T) {
	homeBoard := usedDoctorProfile(t)
	selected := filepath.Join(filepath.Dir(homeBoard), "active-board")
	if err := os.Mkdir(selected, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 32 {
		usedDoctorFile(t, filepath.Join(homeBoard, fmt.Sprintf("old-%03d", i)), 0o600)
	}
	bad := filepath.Join(selected, "active-credential")
	usedDoctorFile(t, bad, 0o644)
	d := &diagnosis{dataDir: selected}
	budget := defaultPrivateAuditBudget()
	budget.entries = 8
	d.auditPrivateDataWithBudget(selected, budget)
	out := privateAuditText(d)
	if !strings.Contains(out, bad) || !strings.Contains(out, "INCOMPLETE") ||
		strings.Index(out, "private audit scope "+selected) > strings.Index(out, "private audit scope "+homeBoard) {
		t.Fatalf("current board was starved by another profile: %s", out)
	}
}

func TestDoctorPrivateAuditDoesNotFollowSymlink(t *testing.T) {
	dir := usedDoctorProfile(t)
	outside := t.TempDir()
	marker := filepath.Join(outside, "must-never-be-enumerated")
	usedDoctorFile(t, marker, 0o644)
	link := filepath.Join(dir, "linked-private-tree")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, "unsafe link") ||
		!strings.Contains(out, link) || strings.Contains(out, marker) {
		t.Fatalf("private audit followed or missed the link: %v %s", err, out)
	}
	if info, statErr := os.Lstat(link); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("audit replaced link", statErr)
	}
}

func TestDoctorPrivateAuditDirectoryVanishesOrBecomesALink(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprint(replacement), func(t *testing.T) {
			dir := usedDoctorProfile(t)
			vanishing := filepath.Join(dir, "vanishing")
			if err := os.Mkdir(vanishing, 0o700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			marker := filepath.Join(outside, "must-never-be-enumerated")
			usedDoctorFile(t, marker, 0o644)
			mutated := false
			budget := defaultPrivateAuditBudget()
			budget.beforeOpen = func(path string) {
				if path != vanishing || mutated {
					return
				}
				if err := os.Remove(vanishing); err != nil {
					t.Fatal(err)
				}
				if replacement {
					if err := os.Symlink(outside, vanishing); err != nil {
						t.Fatal(err)
					}
				}
				mutated = true
			}
			d := &diagnosis{dataDir: dir}
			d.auditPrivateDataWithBudget(dir, budget)
			out := privateAuditText(d)
			if !mutated || d.probs == 0 || !strings.Contains(out, "INCOMPLETE") ||
				!strings.Contains(out, "cannot enumerate private directory") || strings.Contains(out, marker) {
				t.Fatalf("vanishing/replaced folder concealed or traversed: %s", out)
			}
		})
	}
}

func TestDoctorPrivateAuditReportsTimeAndDepthBudgets(t *testing.T) {
	for _, limit := range []string{"time", "depth"} {
		t.Run(limit, func(t *testing.T) {
			dir := usedDoctorProfile(t)
			budget := defaultPrivateAuditBudget()
			want := "64-directory depth limit"
			if limit == "time" {
				clock := time.Unix(100, 0)
				budget.now = func() time.Time { return clock }
				budget.beforeOpen = func(string) { clock = clock.Add(time.Minute) }
				want = "30s cooperative metadata time budget"
			} else {
				path := dir
				for range privateAuditDepth {
					path = filepath.Join(path, "d")
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			d := &diagnosis{dataDir: dir}
			d.auditPrivateDataWithBudget(dir, budget)
			out := privateAuditText(d)
			if d.probs == 0 || !strings.Contains(out, "INCOMPLETE") ||
				!strings.Contains(out, want) || !strings.Contains(out, "unfinished directory chain") {
				t.Fatalf("actual budget omitted or reported healthy: %s", out)
			}
		})
	}
}

func TestDoctorPrivateAuditBoundsFindingGroupsWithoutHidingFailures(t *testing.T) {
	dir := usedDoctorProfile(t)
	for i := range privateFindingGroupLimit + 5 {
		folder := filepath.Join(dir, fmt.Sprintf("folder-%03d", i))
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		usedDoctorFile(t, filepath.Join(folder, "bad-token"), 0o644)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, "5 additional unsafe objects") ||
		report.Problems != privateFindingGroupLimit+1 || strings.Contains(out, "INCOMPLETE") {
		t.Fatalf("bounded finding detail lost unsafe objects or ended scan: %v %s", err, out)
	}
}

func TestDoctorPrivateAuditReportsBoundedSiblingInventory(t *testing.T) {
	dir := usedDoctorProfile(t)
	bad := filepath.Join(dir, "current-credential")
	usedDoctorFile(t, bad, 0o644)
	for i := range privateAuditRoots + 1 {
		if err := os.Mkdir(filepath.Join(filepath.Dir(dir), fmt.Sprintf(".dibs-profile-%03d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d := &diagnosis{dataDir: dir, json: true}
	d.auditPrivateData(dir)
	out := privateAuditText(d)
	if !d.privateAuditIncomplete || !strings.Contains(out, bad) ||
		!strings.Contains(out, "256-root inventory limit") ||
		!strings.Contains(out, "other HOME/.dibs-* roots may not have been inventoried") ||
		strings.Count(out, "private audit scope ") != privateAuditRoots {
		t.Fatalf("sibling inventory grew without bound, hid its remainder or starved current state: %s", out)
	}
}

func TestDoctorPrivateAuditVanishedProgramBoundaryIsPartial(t *testing.T) {
	dir := usedDoctorProfile(t)
	path := filepath.Join(dir, "rollback-disappearing")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := openPrivateAuditDirectory(nil, dir, info)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	// A genuine batch from the production enumerator, then a disappearance
	// before its metadata lookup. No timing assumption or invented entry.
	names, err := f.Readdirnames(privateAuditBatch)
	if err != nil || len(names) != 1 || names[0] != filepath.Base(path) {
		t.Fatal("setup batch", names, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d := &diagnosis{dataDir: dir, json: true}
	a := newPrivateAudit(d, defaultPrivateAuditBudget())
	scope := &privateAuditScope{root: privateAuditRoot{dir, true}, info: info}
	if a.inspectBatch(scope, f, dir, names, true) || !a.incomplete {
		t.Fatal("vanished program metadata was reported as a complete boundary pass")
	}
	a.findings.report(d)
	if !strings.Contains(privateAuditText(d), "unsafe retained-program boundary") {
		t.Fatal("vanished program boundary disappeared from findings")
	}
}

func TestDoctorPrivateAuditFindsExposureBeyondOldEntryLimit(t *testing.T) {
	dir := usedDoctorProfile(t)
	for i := range 4200 {
		usedDoctorFile(t, filepath.Join(dir, fmt.Sprintf("part-%05d", i)), 0o600)
	}
	bad := filepath.Join(dir, "zz-private-key")
	usedDoctorFile(t, bad, 0o644)
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, bad) {
		t.Fatalf("private exposure after the old entry limit disappeared: err=%v report=%s", err, out)
	}
	info, statErr := os.Lstat(bad)
	if statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatal("audit changed private data", statErr)
	}
	if strings.Contains(out, "synthetic fixture only") {
		t.Fatal("audit printed file contents")
	}
}
