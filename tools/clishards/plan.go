// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"sort"
)

type shard struct {
	Names  []string
	Weight float64
}

// Ordinary Go1.27.5 Mac race timings at037efc13,2026-12-21 (703.107s).
// Credential-custody weights are from focused Pro race run35c92335 that day.
// Parallel descendants' durations are included because shards use parallel=1.
// These are scheduling estimates, never a substitute for observed completion.
// Unmeasured tests receive one second in makePlan.
var recordedWeights = map[string]float64{
	"TestSocketEconomyFreshMailBeyondOldCooldown":                      65.28,
	"TestBridgeColdStartRecoversWithoutHarnessRestart":                 53.80,
	"TestBridgeBootstrapPreservesSpecificRefusals":                     36.59,
	"TestWake835ActualJoinedCodexAppRestart":                           34.48,
	"TestRegisterSnapshotBudgetProbe":                                  33.08,
	"TestBridgeMemoryBudget":                                           33.00,
	"TestConfigureAppServiceLaunchOutcome":                             25.84,
	"TestHostHumanWorkerSurvivesOpeningFailures":                       20.23,
	"TestHostBridgeReportsCommandAmbiguityWithoutRetry":                22.28,
	"TestCustodyResumesSameMailboxAcrossVerifiedTransportChanges":      20.93,
	"TestHostHumanReenrollsAfterHostReissue":                           16.72,
	"TestFirstBridgeRegisterOnlyInventoriesAncestry":                   15.69,
	"TestReconnectReceiptSurvivesOneInventoryTimeout":                  13.06,
	"TestConfigureStaleJobRepairBoundsAndRefusals":                     13.02,
	"TestWake835ActualJoinRestartRecoversUnconfirmed":                  10.62,
	"TestWake835ActualJoinedMatrix":                                    10.43,
	"TestBootstrapOpeningMetadataAndDoctorEvidence":                    9.52,
	"TestDoctorInstalledCodexHookTrustIsAProblemThroughCommand":        9.41,
	"TestBridgeBoardAppearsDuringOpening":                              8.94,
	"TestCLIDistinguishesForeignBoardFromChangedSecret":                8.83,
	"TestAppReconnectRecoversMailBeforeAModelCall":                     8.36,
	"TestConfigureEnabledAppServiceRequiresItsOwnRunningDaemonForNoOp": 8.28,
	"TestConfigureAppServiceLoadedRefresh":                             7.99,
	"TestMailWakesTheSession":                                          7.64,
	"TestWake835ActualJoinRestart":                                     7.41,
	"TestProductionFlappingCoalescesUntilFiveStableHealthyMinutes":     7.20,
	"TestManagedCredentialLaneFollowsNativeSidecarAcrossTurns":         1.73,
	"TestManagedCredentialStdioPreservesOwnMailboxAndExplicitChild":    1.06,
}

// These cases inspect host resources rather than only their private files.
// launchd uses a unique throwaway label; the other cases measure the native
// process table or footprint. Keep them together even though all TCP binds
// are ephemeral and TestMain gives every process a private HOME.
var hostSensitive = map[string]bool{
	"TestReloadedLaunchdServiceStartsExactlyOnce":    true,
	"TestRegisterSnapshotBudgetProbe":                true,
	"TestFirstBridgeRegisterOnlyInventoriesAncestry": true,
	"TestBridgeMemoryBudget":                         true,
	"TestCodexCheckoutPreservesInstalledPlugin":      true,
}

func makePlan(names []string, weights map[string]float64, count int) ([]shard, error) {
	if count < 1 {
		return nil, fmt.Errorf("shard count must be positive")
	}
	plan := make([]shard, count)
	weight := func(name string) float64 {
		if value := weights[name]; value > 0 {
			return value
		}
		return 1 // new/unmeasured tests are work, never silently free
	}
	ordered := append([]string(nil), names...)
	sort.Slice(ordered, func(i, j int) bool {
		a, b := weight(ordered[i]), weight(ordered[j])
		return a > b || a == b && ordered[i] < ordered[j]
	})
	for _, name := range ordered {
		if hostSensitive[name] {
			plan[0].Names = append(plan[0].Names, name)
			plan[0].Weight += weight(name)
		}
	}
	for _, name := range ordered {
		if hostSensitive[name] {
			continue
		}
		lightest := 0
		for i := 1; i < len(plan); i++ {
			if plan[i].Weight < plan[lightest].Weight {
				lightest = i
			}
		}
		plan[lightest].Names = append(plan[lightest].Names, name)
		plan[lightest].Weight += weight(name)
	}
	return plan, checkPlan(names, plan)
}

func checkPlan(names []string, plan []shard) error {
	counts := map[string]int{}
	for _, part := range plan {
		for _, name := range part.Names {
			counts[name]++
		}
	}
	for _, name := range names {
		if counts[name] != 1 {
			return fmt.Errorf("plan includes %s %d times, want exactly once", name, counts[name])
		}
		delete(counts, name)
	}
	if len(counts) != 0 {
		return fmt.Errorf("plan contains unlisted tests: %v", counts)
	}
	return nil
}
