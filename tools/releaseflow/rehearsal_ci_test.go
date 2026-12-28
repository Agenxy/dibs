// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

const rehearsalCICondition = "github.repository != 'Agenxy/dibs-release-rehearsal'"

// Job eligibility is a static workflow property. Do not filter the workflow
// trigger or whitelist production: forks and PRs must keep the same checks.
func rehearsalCIBoundary(body string) error {
	if !strings.HasPrefix(body, "name: ci\n\non:\n  push:\n    branches: [main]\n  pull_request:\n") {
		return errors.New("CI name or main-push/PR triggers changed")
	}
	_, jobs, ok := strings.Cut(body, "\njobs:\n")
	if !ok {
		return errors.New("CI jobs missing")
	}
	starts := workflowJobStart.FindAllStringIndex(jobs, -1)
	// The native system-service proof is a required member of the same exact
	// inventory, not an exception to the rehearsal-only exclusion boundary.
	want := map[string]bool{
		"gate": true, "linux": true, "linux-e2e": true, "linux-riscv64": true,
		"linux-system-service": true, "windows": true,
	}
	if len(starts) != len(want) {
		return errors.New("CI check inventory changed")
	}
	condition := regexp.MustCompile(`(?m)^    if: (.*)$`)
	for i, start := range starts {
		name := strings.TrimSuffix(strings.TrimSpace(jobs[start[0]:start[1]]), ":")
		end := len(jobs)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		job := jobs[start[1]:end]
		matches := condition.FindAllStringSubmatch(job, -1)
		if !want[name] || len(matches) != 1 || matches[0][1] != rehearsalCICondition ||
			strings.Contains(job, "\n    name:") {
			return fmt.Errorf("CI check %s must keep its name and exclude only the exact rehearsal repository", name)
		}
		delete(want, name)
	}
	return nil
}

func TestCIExcludesOnlyTheRehearsalRepository(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if err := rehearsalCIBoundary(s); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []struct{ from, to string }{
		{rehearsalCICondition, "github.repository == 'Agenxy/dibs'"},
		{rehearsalCICondition, "github.repository_owner == 'Agenxy'"},
		{rehearsalCICondition, "github.event_name != 'push'"},
		{"    if: " + rehearsalCICondition + "\n", ""},
		{"  gate:\n", "  mac-gate:\n"},
		{"  linux:\n", "  linux:\n    name: renamed-check\n"},
		{"  linux-system-service:\n", "  renamed-system-service:\n"},
		{
			"  linux-system-service:\n    if: " + rehearsalCICondition,
			"  linux-system-service:\n    if: github.repository_owner == 'Agenxy'",
		},
		{"  pull_request:\n", ""},
		{"    branches: [main]", "    branches: [other]"},
	} {
		changed := strings.Replace(s, mutation.from, mutation.to, 1)
		if changed == s || rehearsalCIBoundary(changed) == nil {
			t.Fatalf("guard missed rehearsal CI boundary mutation: %s", mutation.from)
		}
	}
}
