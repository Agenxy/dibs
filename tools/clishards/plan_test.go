// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"reflect"
	"testing"
)

func TestPlanBalancesKnownAndUnknownWeightsAndKeepsHostCasesTogether(t *testing.T) {
	names := []string{"TestBridgeMemoryBudget", "TestReloadedLaunchdServiceStartsExactlyOnce", "TestHeavy", "TestNew", "Example", "FuzzNew"}
	plan, err := makePlan(names, map[string]float64{"TestHeavy": 30}, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TestBridgeMemoryBudget", "TestReloadedLaunchdServiceStartsExactlyOnce"} {
		if !slicesContain(plan[0].Names, name) {
			t.Fatal("host-sensitive tests were separated", plan)
		}
	}
	if plan[1].Weight != 30 || plan[0].Weight == 0 || plan[2].Weight == 0 {
		t.Fatal("known or default weights did not balance work", plan)
	}
	again, err := makePlan(names, map[string]float64{"TestHeavy": 30}, 3)
	if err != nil || !reflect.DeepEqual(plan, again) {
		t.Fatal("plan is not deterministic", err)
	}
	for _, broken := range [][]shard{
		{{Names: names[:len(names)-1]}},
		{{Names: names}, {Names: []string{names[0]}}},
		{{Names: append(append([]string(nil), names...), "TestUnlisted")}},
	} {
		if checkPlan(names, broken) == nil {
			t.Fatal("lost/duplicated/unlisted plan was accepted", broken)
		}
	}
}

func TestOtherPackagesExcludesOnlyCLIAndRefusesPartialInventory(t *testing.T) {
	all := []string{"module/cmd/dibd", "module/cmd/dibs", "module/internal/core", "module/tools/clishards"}
	got, err := otherPackages(all, "module/cmd/dibs")
	if err != nil || !reflect.DeepEqual(got, []string{all[0], all[2], all[3]}) {
		t.Fatal("ordinary race package coverage changed", got, err)
	}
	if _, err := otherPackages(all, "missing"); err == nil {
		t.Fatal("missing CLI was treated as a complete inventory")
	}
}
