// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/hostauth"
)

// Enter through the actual doctor command and its pinned joined-host HTTP
// transport. A generic command-table warning does not tell a fleet which
// harness is missing which route, and a missing observation is not coverage.
func runJoinedDoctorFixture(
	t *testing.T, rows []boardAgent, evidence map[string]map[string]any, hosts []map[string]any,
	config string, asJSON bool,
	alerts ...[]appBindingDiagnostic,
) (doctorReport, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	profile := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", profile)
	machine := hostID()
	for i := range rows {
		if rows[i].Agent != nil && rows[i].Agent.HostID == "" {
			rows[i].Agent.HostID = machine
		}
	}
	for _, h := range hosts {
		if h["host"] == nil {
			h["host"] = machine
		}
	}
	if config != "" {
		if err := os.WriteFile(filepath.Join(profile, "dibs.toml"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	board := boardView{Node: "fixture-hub", HostID: "fixture-hub-host", Agents: rows}
	if len(alerts) != 0 {
		board.AppBindingAlerts = alerts[0]
	}
	raw, err := json.Marshal(board)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	for _, row := range payload["agents"].([]any) {
		a := row.(map[string]any)
		if e, exists := evidence[a["id"].(string)]; exists {
			a["joined_wake"] = e
		}
	}
	raw, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	key := hostauth.Prefix + strings.Repeat("a", 64)
	var boardReads, hostReads atomic.Int64
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(hostauth.Header) != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/mcp":
			var request struct {
				Method string
				Params struct{ URI string }
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Method != "resources/read" ||
				request.Params.URI != "dibs://board" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			boardReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"contents": []map[string]string{{"text": string(raw)}}},
			})
		case "/api/hosts":
			hostReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"hosts": hosts, "self": []string{"fixture-hub-host"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(hub.Close)
	pinAntigravityWakeHub(t, hub, profile, key)
	var args []string
	if asJSON {
		args = []string{"--json"}
	}
	out, _ := captureStdout(t, func() error { return doctor(args) })
	var report doctorReport
	if asJSON {
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("doctor did not produce JSON: %v", err)
		}
	}
	if boardReads.Load() != 1 || hostReads.Load() != 1 {
		t.Fatalf("setup: doctor did not read the joined fixture: board=%d hosts=%d; %s",
			boardReads.Load(), hostReads.Load(), out)
	}
	return report, out
}

func joinedDoctorAgent(id, harness, surface string) boardAgent {
	a := agentRow(id, "persistent", harness)
	a.Agent.Surface = surface
	return a
}

func TestJoinedDoctorReportsMissingHumanEnrollment(t *testing.T) {
	seat := joinedDoctorAgent("seat", "codex", "chatgpt-app")
	report, out := runJoinedDoctorFixture(t, []boardAgent{seat}, nil, []map[string]any{joinedFixtureBridge()},
		joinedQueueConfig, true)
	for _, check := range report.Checks {
		if check.Level == "warning" && strings.Contains(check.What, "human requests cannot be shown") &&
			strings.Contains(check.What, "HTTP 404") && strings.Contains(check.Fix, "hub") {
			return
		}
	}
	t.Fatalf("doctor did not explain why this joined host cannot show human requests: %s", out)
}

func TestJoinedDoctorHumanEnrollmentProbeMakesNoKey(t *testing.T) {
	const marker = "fixture-host-credential"
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 || r.Method != http.MethodPost || r.URL.Path != hostHumanEnrollPath ||
			r.Header.Get("X-Dibs-Local") != marker {
			t.Error("doctor did not send the empty authenticated check to human enrollment")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "the body did not parse: EOF"})
	}))
	t.Cleanup(hub.Close)
	d := &diagnosis{json: true}
	d.checkJoinedHumanEnrollment(hub.Client(), hub.URL, marker)
	if len(d.checks) != 1 || d.checks[0].Level != "ok" || !strings.Contains(d.checks[0].What, "human enrollment route") {
		t.Fatalf("doctor did not recognize the reachable route: %+v", d.checks)
	}
}

// The generic command verdict included the hub identity, but app-specific
// coverage replaced that verdict and silently lost the identity with it.
// Enter through doctor on an app-only board: another harness must not supply
// the missing note and make this pass.
func TestJoinedDoctorAlwaysNamesServingHubForAppCoverage(t *testing.T) {
	for _, surface := range []string{"chatgpt-app", "claude-desktop"} {
		harness := "codex"
		if surface == "claude-desktop" {
			harness = "Claude Code"
		}
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%t", surface, asJSON), func(t *testing.T) {
				report, out := runJoinedDoctorFixture(t,
					[]boardAgent{joinedDoctorAgent("app-only", harness, surface)}, nil, nil, "", asJSON)
				if !strings.Contains(out, "this board is served by another daemon (node fixture-hub)") {
					t.Fatalf("app-only doctor lost the serving hub identity: %s", out)
				}
				if asJSON {
					found := false
					for _, check := range report.Checks {
						if strings.Contains(check.What, "this board is served by another daemon (node fixture-hub)") {
							found = check.Level == "note"
						}
					}
					if !found {
						t.Fatalf("hub identity must be informational, not route coverage: %s", out)
					}
				}
			})
		}
	}
}

func TestJoinedDoctorNamesEachHarnessMissingWakeHalf(t *testing.T) {
	rows := []boardAgent{
		joinedDoctorAgent("fixture-code", "Claude Code", ""),
		joinedDoctorAgent("fixture-desktop", "Claude Code", "claude-desktop"),
		joinedDoctorAgent("fixture-chatgpt", "codex", "chatgpt-app"),
		joinedDoctorAgent("fixture-antigravity", "antigravity", ""),
		joinedDoctorAgent("fixture-other", "opencode", ""),
	}
	report, out := runJoinedDoctorFixture(t, rows, nil, nil, "", true)
	var missing []string
	for _, want := range []struct{ harness, missing string }{
		{"Claude Code", "self-wake"},
		{"Claude Desktop", "relay"},
		{"ChatGPT", "host bridge"},
		{"Antigravity", "host-bridge"},
		{"opencode", "wake.exec"},
	} {
		found := false
		for _, check := range report.Checks {
			if check.Level != "ok" && strings.Contains(check.What, want.harness) &&
				strings.Contains(check.What+" "+check.Fix, want.missing) && check.Fix != "" {
				found = true
			}
		}
		if !found {
			missing = append(missing, want.harness+": "+want.missing)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("missing joined wake diagnoses %v: %s", missing, out)
	}
}

const joinedQueueConfig = `[wake.exec.codex]
argv = ["codex", "queue", "--thread", "{thread}", "--message", "{message}"]
[wake.exec.opencode]
argv = ["fixture-deliver", "{thread}", "{message}"]
`

func joinedFixtureBridge() map[string]any {
	return map[string]any{
		"harnesses":          []string{"codex", "opencode"},
		"native_app":         true,
		"native_only":        true,
		"claude_observation": true,
	}
}

func joinedFixtureSeat() map[string]any {
	return map[string]any{
		"self_wake":              true,
		"claude_observation":     "cold",
		"claude_relay_ready":     false,
		"claude_relay_available": true,
		"claude_contact":         true,
	}
}

func TestJoinedDoctorSeparatesAdvertisedRoutesFromAcceptance(t *testing.T) {
	for _, asJSON := range []bool{true, false} {
		t.Run(map[bool]string{true: "json", false: "prose"}[asJSON], func(t *testing.T) {
			rows := []boardAgent{
				joinedDoctorAgent("code-seat", "Claude Code", ""),
				joinedDoctorAgent("desktop-seat", "Claude Code", "claude-desktop"),
				joinedDoctorAgent("chatgpt-seat", "codex", "chatgpt-app"),
				joinedDoctorAgent("other-seat", "opencode", ""),
			}
			desktop := joinedFixtureSeat()
			desktop["self_wake"] = false
			evidence := map[string]map[string]any{"code-seat": joinedFixtureSeat(), "desktop-seat": desktop}
			report, out := runJoinedDoctorFixture(t, rows, evidence, []map[string]any{joinedFixtureBridge()}, joinedQueueConfig, asJSON)
			for _, want := range []string{"Claude Code", "Claude Desktop", "ChatGPT", "opencode", "acceptance not measured"} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q: %s", want, out)
				}
			}
			for _, check := range report.Checks {
				if strings.HasPrefix(check.What, "joined wake coverage:") && check.Level != "ok" {
					t.Fatalf("advertised routes were not described accurately: %+v", check)
				}
			}
			if strings.Contains(out, "delivery confirmed") || strings.Contains(out, "turn started") {
				t.Fatal("configuration was promoted to delivery/turn proof")
			}
		})
	}
}

func TestJoinedDoctorNamesTheMissingHalfNotJustTheHarness(t *testing.T) {
	for _, test := range []struct {
		name, harness, surface, want, config string
		mutate                               func(*boardAgent, map[string]any, map[string]any)
		noBridge                             bool
	}{
		{name: "missing self-wake", harness: "Claude Code", want: "no self-wake bridge", mutate: func(_ *boardAgent, e, _ map[string]any) { e["self_wake"] = false }},
		{name: "legacy self-wake", harness: "Claude Code", want: "UNKNOWN", mutate: func(_ *boardAgent, e, _ map[string]any) { delete(e, "self_wake") }},
		{name: "socket refusal", harness: "Claude Code", want: "socket wake refused", mutate: func(a *boardAgent, _, _ map[string]any) {
			a.SocketWake = &boardSocketWake{State: "refused", Reason: "fixture binding refused"}
		}},
		{name: "headless is not visible", harness: "Claude Code", surface: "headless", want: "no operator-visible thread"},
		{name: "unknown harness", want: "no harness recorded"},
		{name: "malformed seat evidence", harness: "Claude Code", want: "UNKNOWN", mutate: func(_ *boardAgent, e, _ map[string]any) { e["self_wake"] = "invalid" }},
		{name: "disabled sockets", harness: "Claude Code", want: "sockets are disabled", config: "[wake]\nsockets = false\n"},
		{name: "desktop detached", harness: "Claude Code", surface: "claude-desktop", want: "missing its host bridge", noBridge: true},
		{name: "legacy observer", harness: "Claude Code", surface: "claude-desktop", want: "observer capability is UNKNOWN", mutate: func(_ *boardAgent, _, b map[string]any) { delete(b, "claude_observation") }},
		{name: "stale observation", harness: "Claude Code", surface: "claude-desktop", want: "no fresh joined-host Claude observation", mutate: func(_ *boardAgent, e, _ map[string]any) { e["claude_observation"] = "unknown" }},
		{name: "legacy relay availability", harness: "Claude Code", surface: "claude-desktop", want: "relay availability is UNKNOWN", mutate: func(_ *boardAgent, e, _ map[string]any) { delete(e, "claude_relay_available") }},
		{name: "malformed relay availability", harness: "Claude Code", surface: "claude-desktop", want: "UNKNOWN", mutate: func(_ *boardAgent, e, _ map[string]any) { e["claude_relay_available"] = "invalid" }},
		{name: "contact is not wake", harness: "Claude Code", surface: "claude-desktop", want: "contact-only", mutate: func(_ *boardAgent, e, _ map[string]any) { e["claude_relay_available"] = false }},
		{name: "live without route", harness: "Claude Code", surface: "claude-desktop", want: "no self-wake or eligible relay", mutate: func(_ *boardAgent, e, _ map[string]any) {
			e["claude_observation"], e["claude_relay_available"], e["claude_contact"] = "live", false, false
		}},
		{name: "ChatGPT detached", harness: "codex", surface: "chatgpt-app", want: "no host bridge", noBridge: true},
		{name: "legacy native", harness: "codex", surface: "chatgpt-app", want: "capability are UNKNOWN", mutate: func(_ *boardAgent, _, b map[string]any) { delete(b, "native_app") }},
		{name: "malformed capability", harness: "codex", surface: "chatgpt-app", want: "capability is UNKNOWN", mutate: func(_ *boardAgent, _, b map[string]any) { b["native_app"] = "invalid" }},
		{name: "native refused", harness: "codex", surface: "chatgpt-app", want: "missing native IPC", mutate: func(_ *boardAgent, _, b map[string]any) { b["native_app"] = false }},
		{name: "navigation safety missing", harness: "codex", surface: "chatgpt-app", want: "no-navigation support", mutate: func(_ *boardAgent, _, b map[string]any) { b["native_only"] = false }},
		{name: "route not advertised", harness: "codex", surface: "chatgpt-app", want: "did not advertise", mutate: func(_ *boardAgent, _, b map[string]any) { b["harnesses"] = []string{"opencode"} }},
		{name: "missing thread", harness: "codex", surface: "chatgpt-app", want: "cannot name a current app thread", mutate: func(a *boardAgent, _, _ map[string]any) { a.Resumable = false }},
		{name: "gone thread", harness: "codex", surface: "chatgpt-app", want: "cannot name a current app thread", mutate: func(a *boardAgent, _, _ map[string]any) { a.QueueWake = &boardQueueWake{ThreadState: "gone"} }},
		{name: "noncanonical queue", harness: "codex", surface: "chatgpt-app", want: "missing canonical", config: "[wake.exec.codex]\nargv = [\"codex\", \"queue\", \"--profile\", \"other\", \"--thread\", \"{thread}\", \"--message\", \"{message}\"]\n"},
		{name: "no local command", harness: "opencode", want: "no [wake.exec]", config: "[wake]\nsockets = true\n"},
		{name: "generic thread missing", harness: "opencode", want: "never supplied a harness thread", mutate: func(a *boardAgent, _, _ map[string]any) { a.Resumable = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := joinedDoctorAgent("seat", test.harness, test.surface)
			e, bridge := joinedFixtureSeat(), joinedFixtureBridge()
			if test.surface == "claude-desktop" {
				e["self_wake"] = false
			}
			if test.mutate != nil {
				test.mutate(&a, e, bridge)
			}
			var hosts []map[string]any
			if !test.noBridge {
				hosts = []map[string]any{bridge}
			}
			config := test.config
			if config == "" {
				config = joinedQueueConfig
			}
			report, out := runJoinedDoctorFixture(t, []boardAgent{a}, map[string]map[string]any{"seat": e}, hosts, config, true)
			var coverage []doctorCheck
			for _, check := range report.Checks {
				if strings.HasPrefix(check.What, "joined wake coverage:") {
					coverage = append(coverage, check)
				}
			}
			if len(coverage) != 1 || coverage[0].Level != "warning" || coverage[0].Fix == "" ||
				!strings.Contains(coverage[0].What, test.want) {
				t.Fatalf("wrong missing-half diagnosis, want %q: %s", test.want, out)
			}
		})
	}
}

func TestJoinedDoctorKeepsAppBindingAlertsOnThisHost(t *testing.T) {
	seat := joinedDoctorAgent("seat", "codex", "chatgpt-app")
	alerts := []appBindingDiagnostic{
		{Agent: "seat", Reason: "fixture navigation fence", Hint: "use the existing visible thread"},
		{Agent: "foreign-seat", Reason: "foreign alert must not leak into this host's report"},
	}
	report, out := runJoinedDoctorFixture(t, []boardAgent{seat}, nil, []map[string]any{joinedFixtureBridge()},
		joinedQueueConfig, true, alerts)
	found := false
	for _, check := range report.Checks {
		if strings.Contains(check.What, "fixture navigation fence") && check.Level == "warning" &&
			check.Fix == "use the existing visible thread" {
			found = true
		}
	}
	if !found || strings.Contains(out, "foreign alert") {
		t.Fatalf("app binding evidence was hidden or attributed to the wrong host: %s", out)
	}
}

func TestJoinedDoctorDoesNotBorrowOtherHostsEvidence(t *testing.T) {
	for _, test := range []string{"foreign bridge", "foreign seat", "ephemeral", "human"} {
		t.Run(test, func(t *testing.T) {
			a := joinedDoctorAgent("seat", "codex", "chatgpt-app")
			b := joinedFixtureBridge()
			switch test {
			case "foreign bridge":
				b["host"] = "not-this-host"
			case "foreign seat":
				a.Agent.HostID = "not-this-host"
			case "ephemeral":
				a.Kind = "ephemeral"
			case "human":
				a.Human = true
			}
			report, out := runJoinedDoctorFixture(t, []boardAgent{a}, nil, []map[string]any{b}, joinedQueueConfig, true)
			coverageCount := 0
			for _, check := range report.Checks {
				if !strings.HasPrefix(check.What, "joined wake coverage:") {
					continue
				}
				coverageCount++
				if test == "foreign bridge" {
					if check.Level != "warning" || !strings.Contains(check.What, "no host bridge") {
						t.Fatalf("foreign bridge supplied coverage: %s", out)
					}
				} else if !strings.Contains(check.What, "coverage not measured") {
					t.Fatalf("nonlocal/non-wakeable seat counted here: %s", out)
				}
			}
			if coverageCount != 1 {
				t.Fatalf("missing coverage observation: %s", out)
			}
		})
	}
}
