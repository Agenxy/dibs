// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// Pointers distinguish an older hub's omission from a negotiated refusal.
// Capability is not proof of input acceptance or a started model turn.
type joinedBridgeCapabilities struct {
	NativeApp         *bool `json:"native_app"`
	NativeOnly        *bool `json:"native_only"`
	ClaudeObservation *bool `json:"claude_observation"`
}

// The engine owns freshness, binding and relay eligibility. Doctor renders
// that current evidence, never inferring a live route from a harness name.
type joinedSeatWake struct {
	SelfWake             *bool  `json:"self_wake"`
	ClaudeObservation    string `json:"claude_observation"`
	ClaudeRelayReady     *bool  `json:"claude_relay_ready"`
	ClaudeRelayAvailable *bool  `json:"claude_relay_available"`
	ClaudeContact        *bool  `json:"claude_contact"`
}

func joinedSeatEvidence(raw []byte) (map[string]*joinedSeatWake, error) {
	var view struct {
		Agents []struct {
			ID   string          `json:"id"`
			Wake *joinedSeatWake `json:"joined_wake"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return nil, err
	}
	out := make(map[string]*joinedSeatWake, len(view.Agents))
	for _, a := range view.Agents {
		out[a.ID] = a.Wake
	}
	return out, nil
}

type joinedCoverageCheck struct {
	dir       string
	node      string
	cfg       boardconfig.WakeConfig
	configErr error
	changed   map[string]string
	bridge    *engine.HostBridgeInfo
	caps      joinedBridgeCapabilities
	hostError string
	evidence  map[string]*joinedSeatWake
	bindings  map[string]appBindingDiagnostic
}

func checkJoinedCoverage(
	dir string, b *boardView, hosts hubHosts, installed bool, evidence map[string]*joinedSeatWake,
	ok reportFn, warn fixFn,
) {
	if b == nil {
		warn("joined wake coverage is UNKNOWN: no board view", "restore the joined hub connection and repeat dibs doctor")
		return
	}
	// Identity is independent of route coverage. The generic command verdict
	// used to supply this fact incidentally; app-only fleets never took that
	// branch and lost the serving node from both text and JSON diagnostics.
	if b.Node != "" {
		ok(fmt.Sprintf("this board is served by another daemon (node %s); "+
			"its own wake coverage is reported on that machine", b.Node))
	}
	machine := hostID()
	c := joinedCoverageCheck{dir: dir, node: b.Node, hostError: hosts.readError, evidence: evidence}
	c.bindings = map[string]appBindingDiagnostic{}
	for _, alert := range b.AppBindingAlerts {
		c.bindings[alert.Agent] = alert
	}
	cfg, err := boardconfig.Load(dir)
	c.configErr = err
	if err == nil {
		c.cfg = cfg.Wake
		c.cfg.Exec, c.changed = boardconfig.DeliveringWakeRoutes(cfg.Wake.Exec)
		reportRemovedWakeCooldowns(dir, cfg, warn)
	}
	for i := range hosts.bridges {
		if hosts.bridges[i].Host == machine {
			c.bridge = &hosts.bridges[i]
			c.caps = hosts.capabilities[machine]
			break
		}
	}
	groups := map[string][]boardAgent{}
	for _, a := range b.Agents {
		if a.Kind == "persistent" && wakeable(a) && a.Agent != nil && a.Agent.HostID == machine {
			label := joinedHarnessLabel(a)
			groups[label] = append(groups[label], a)
		}
	}
	labels := make([]string, 0, len(groups))
	for label := range groups {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	if len(labels) == 0 {
		warn(fmt.Sprintf("joined wake coverage: this board is served by another daemon (node %s); "+
			"no persistent wakeable agents recorded for this host; coverage not measured", b.Node),
			"run dibs doctor on the machine that runs the daemon for its own coverage; "+
				"check that this machine's agents registered with its host identity")
	}
	for _, label := range labels {
		c.reportGroup(label, groups[label], installed, ok, warn)
	}
}

func joinedHarnessLabel(a boardAgent) string {
	h := strings.ToLower(a.Agent.Harness)
	switch {
	case isAntigravityHarness(h):
		return "Antigravity"
	case a.Agent.Surface == harnessenv.ClaudeDesktop || h == "claude desktop":
		return "Claude Desktop"
	case a.Agent.Surface == harnessenv.ChatGPTApp:
		return "ChatGPT"
	case h == "claude code":
		return "Claude Code"
	case h == "":
		return "(no harness recorded)"
	default:
		return h
	}
}

func (c joinedCoverageCheck) reportGroup(label string, agents []boardAgent, installed bool, ok reportFn, warn fixFn) {
	sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })
	prefix := fmt.Sprintf("joined wake coverage: %s (%d agent(s)): ", label, len(agents))
	if label == "Antigravity" {
		reportJoinedAntigravity(agents, installed, c.bridge != nil, c.bridge != nil && c.bridge.Antigravity,
			func(s string) { ok(prefix + s + "; acceptance not measured") },
			func(s, fix string) { warn(prefix+s, fix) })
		return
	}
	for _, a := range agents {
		what, fix := c.verdict(label, a)
		if fix != "" {
			warn(prefix+a.ID+": "+what, fix)
		} else {
			ok(prefix + a.ID + ": " + what + "; delivery acceptance not measured")
		}
	}
}

func (c joinedCoverageCheck) verdict(label string, a boardAgent) (what, fix string) {
	if a.Agent.Surface == harnessenv.Headless {
		return "no operator-visible thread: this agent is running headlessly",
			"ask the agent's existing host to continue its work; moving it to a visible thread needs separate authorization"
	}
	if alert, exists := c.bindings[a.ID]; exists {
		hint := alert.Hint
		if hint == "" {
			hint = "review this agent's app binding and check in through its existing visible thread"
		}
		return "app delivery held: " + alert.Reason, hint
	}
	if a.Agent.Harness == "" {
		return "no harness recorded; wake coverage is UNKNOWN",
			"update this agent through its actual harness's Dibs bridge; do not configure a guessed wake command"
	}
	if why := c.changed[strings.ToLower(a.Agent.Harness)]; why != "" {
		return "configured wake.exec would host an agent: " + why,
			"replace it with a route that DELIVERS into the existing harness; never start or resume a headless agent"
	}
	switch label {
	case "Claude Code":
		return c.selfWake(a)
	case "Claude Desktop":
		return c.claudeDesktop(a)
	case "ChatGPT":
		return c.chatGPT(a)
	default:
		return c.command(a)
	}
}

func (c joinedCoverageCheck) selfWake(a boardAgent) (string, string) {
	if a.SocketWake != nil && a.SocketWake.State == "refused" {
		hint := a.SocketWake.Hint
		if hint == "" {
			hint = "check in through this agent's current session bridge to repair the socket binding"
		}
		return "socket wake refused: " + a.SocketWake.Reason, hint
	}
	if c.configErr != nil {
		return "self-wake policy is UNKNOWN: unreadable local configuration", c.repairConfig()
	}
	if c.cfg.Sockets != nil && !*c.cfg.Sockets {
		return "self-wake sockets are disabled on this joined machine",
			"review [wake] sockets in this join profile; no command that hosts Claude Code is a substitute"
	}
	e := c.evidence[a.ID]
	if e == nil || e.SelfWake == nil {
		return "current-binding self-wake bridge evidence is UNKNOWN",
			"upgrade the hub and use the session's Dibs plugin bridge; check the receiving harness's peer-message policy"
	}
	if !*e.SelfWake {
		return "no self-wake bridge attached for the current binding",
			"update or restart that existing session's Dibs plugin bridge, then reattach; " +
				"a socket alone is not coverage, and a host peer writer must not replace the session's own bridge"
	}
	return "self-wake bridge attached for the current binding (socket input is best effort)", ""
}

func (c joinedCoverageCheck) claudeDesktop(a boardAgent) (string, string) {
	e := c.evidence[a.ID]
	if e != nil && e.SelfWake != nil && *e.SelfWake {
		return c.selfWake(a)
	}
	if c.hostError != "" {
		return "relay/contact host evidence is UNKNOWN", c.repairHost()
	}
	if c.bridge == nil {
		return "relay/contact observation is missing its host bridge", "start dibs host-bridge in this join profile"
	}
	if c.caps.ClaudeObservation == nil || !*c.caps.ClaudeObservation {
		return "relay/contact observer capability is UNKNOWN or unavailable",
			"upgrade the hub and restart this host bridge with Claude Desktop observation enabled"
	}
	return joinedClaudeSeat(e)
}

func joinedClaudeSeat(e *joinedSeatWake) (string, string) {
	if e == nil || (e.ClaudeObservation != "live" && e.ClaudeObservation != "cold") {
		return "relay/contact coverage is UNKNOWN: no fresh joined-host Claude observation",
			"keep the observing host bridge connected and check in through the actual Claude Desktop session"
	}
	if e.ClaudeRelayAvailable != nil && *e.ClaudeRelayAvailable {
		return "eligible live opt-in Claude Desktop relay route recorded", ""
	}
	if e.ClaudeObservation == "live" && e.ClaudeRelayReady != nil && *e.ClaudeRelayReady {
		return "live opted-in Claude Desktop relay with its own wake route recorded", ""
	}
	if e.ClaudeObservation == "cold" && e.ClaudeRelayAvailable == nil {
		return "cold Claude Desktop target identified; relay availability is UNKNOWN",
			"upgrade the hub for per-target relay availability; a different seat's readiness does not prove this route"
	}
	if e.ClaudeObservation == "cold" && e.ClaudeContact != nil && *e.ClaudeContact {
		return "contact-only: cold Claude Desktop target identified, but no eligible live opt-in relay",
			"keep an opted-in live Claude Desktop relay on this host with its own wake route; " +
				"otherwise use the board contact link"
	}
	return "no self-wake or eligible relay; contact target unconfirmed",
		"check in from the existing desktop session and configure an opted-in live relay; do not start a headless agent"
}

func (c joinedCoverageCheck) chatGPT(a boardAgent) (string, string) {
	if goneQueueWake(a) || !a.Resumable {
		return "host bridge cannot name a current app thread for native IPC/queue",
			"bind this same agent through its Dibs plugin in an existing ChatGPT app thread; its mailbox is retained"
	}
	if c.hostError != "" {
		return "host bridge native IPC/queue capability is UNKNOWN", c.repairHost()
	}
	if c.bridge == nil {
		return "no host bridge attached for native IPC/queue", "start dibs host-bridge in this join profile"
	}
	if c.configErr != nil {
		return "local native IPC/queue configuration is UNKNOWN", c.repairConfig()
	}
	h := strings.ToLower(a.Agent.Harness)
	x, exists := c.cfg.Exec[h]
	if !exists || !wakeexec.NativeQueueTemplate(x.Argv) {
		return "missing canonical native IPC/queue command for this harness",
			"configure [wake.exec." + h + "] with the canonical codex queue --thread {thread} --message {message} route"
	}
	if !c.advertises(h) {
		return "host bridge did not advertise the configured queue route",
			"restart dibs host-bridge in this join profile so it advertises the current route"
	}
	if c.caps.NativeApp == nil || c.caps.NativeOnly == nil {
		return "queue route advertised; native IPC and no-navigation capability are UNKNOWN",
			"upgrade the hub and restart this host bridge; legacy omission is not native-delivery evidence"
	}
	if !*c.caps.NativeApp || !*c.caps.NativeOnly {
		return "queue route advertised; missing native IPC or no-navigation support",
			"upgrade and restart this host bridge to negotiate native input and native-only plan support"
	}
	if !wakeDirHere(a) {
		return "native IPC/queue working directory is unavailable on this joined machine",
			"correct the agent's cwd through update or restore that directory on this host"
	}
	return "host bridge advertises native IPC/no-navigation support and canonical queue; thread binding recorded", ""
}

func (c joinedCoverageCheck) command(a boardAgent) (string, string) {
	if c.configErr != nil {
		return "wake.exec configuration is UNKNOWN", c.repairConfig()
	}
	if c.hostError != "" {
		return "wake.exec host bridge attachment is UNKNOWN", c.repairHost()
	}
	h := strings.ToLower(a.Agent.Harness)
	j := joinedWake{attached: c.bridge != nil, agents: map[string]int{h: 1}}
	if _, exists := c.cfg.Exec[h]; exists {
		j.configured = []string{h}
	}
	if c.bridge != nil {
		for _, advertised := range c.bridge.Harnesses {
			j.advertised = append(j.advertised, strings.ToLower(advertised))
		}
	}
	if !a.Resumable {
		j.threadless = 1
	}
	if a.Resumable && !wakeDirHere(a) {
		return "wake.exec working directory is unavailable on this joined machine",
			"correct the agent's cwd through update or restore that directory on this host"
	}
	ok, problem, fix := joinedWakeAdvice(j, c.node, c.dir)
	if fix != "" {
		return problem, fix
	}
	return ok + "; wake.exec route advertised, not a delivery receipt", ""
}

func (c joinedCoverageCheck) advertises(harness string) bool {
	for _, h := range c.bridge.Harnesses {
		if strings.ToLower(h) == harness {
			return true
		}
	}
	return false
}

func (c joinedCoverageCheck) repairHost() string {
	return "restore the authenticated /api/hosts response and repeat dibs doctor: " + c.hostError
}

func (c joinedCoverageCheck) repairConfig() string {
	return "fix the local dibs.toml and repeat dibs doctor: " + c.configErr.Error()
}
