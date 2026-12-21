// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/engine"
)

func (d *diagnosis) checkJoinedHostCredential(dir string) error {
	d.checkOutageReceipt(dir)
	marker, err := coordinationCredentialIn(dir)
	if err != nil {
		d.bad("joined host credential unavailable", err.Error())
		return earlyDoctorResult(d.probs, d.warns)
	}
	if _, err := os.Stat(filepath.Join(dir, "local.secret")); err == nil {
		d.warn("this joining profile still holds the hub's shared local.secret",
			"once the joined host credential is verified, remove the obsolete copied secret from this profile")
	}
	req, err := http.NewRequest(http.MethodPost, origin()+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"dibs://board"}}`))
	if err != nil {
		d.bad("joined board address is invalid", err.Error())
		return earlyDoctorResult(d.probs, d.warns)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", marker)
	client := daemonClient(4 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		d.bad("joined board unreachable", err.Error())
		return earlyDoctorResult(d.probs, d.warns)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		d.bad("joined board refused coordination ("+resp.Status+")",
			"verify the board address and ask the hub admin to check dibs host list before reimporting")
		return earlyDoctorResult(d.probs, d.warns)
	}
	var rpc struct {
		Result struct {
			Contents []struct {
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
	}
	var board boardView
	if json.NewDecoder(resp.Body).Decode(&rpc) != nil || len(rpc.Result.Contents) != 1 ||
		json.Unmarshal([]byte(rpc.Result.Contents[0].Text), &board) != nil || board.Node == "" {
		d.bad("joined board did not return its coordination view", "check that the hub supports joined-host credentials")
		return earlyDoctorResult(d.probs, d.warns)
	}
	d.ok("joined host credential accepted over HTTPS")
	d.noteJoinedHub(&board)
	d.ok("joined board: the ledger lives on the daemon serving it")
	d.checkJoinedHumanEnrollment(client, origin(), marker)
	evidence, err := joinedSeatEvidence([]byte(rpc.Result.Contents[0].Text))
	if err != nil {
		d.warn("joined wake evidence is unreadable; coverage is UNKNOWN",
			"upgrade the hub and repeat dibs doctor: "+err.Error())
	}
	checkJoinedCoverage(dir, &board, attachedHosts(), antigravity.Installed(), evidence, d.ok, d.warn)
	return earlyDoctorResult(d.probs, d.warns)
}

// The real enrollment handler refuses an empty body before creating a key.
// This distinguishes reaching that handler from having a relay or GUI ready.
func (d *diagnosis) checkJoinedHumanEnrollment(client *http.Client, board, credential string) {
	const unavailable = "human requests cannot be shown on this computer"
	const checkHub = "ask the hub operator to check human enrollment on the joined listener"
	req, err := http.NewRequest(http.MethodPost, board+hostHumanEnrollPath, http.NoBody)
	if err != nil {
		d.warn(unavailable+" because the hub address is invalid", checkHub)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", credential)
	resp, err := client.Do(req)
	if err != nil {
		d.warn(unavailable+" because the hub did not answer the human enrollment check", checkHub)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusBadRequest {
		var emptyBodyRefusal struct{ Error string }
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&emptyBodyRefusal) == nil &&
			strings.HasPrefix(emptyBodyRefusal.Error, "the body did not parse:") {
			d.ok("the hub's human enrollment route accepts the joined host credential")
			return
		}
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		d.warn(unavailable+" because the hub returned HTTP 404 for human enrollment",
			"ask the hub operator to update dibd so the joined listener serves human enrollment")
	case http.StatusUnauthorized, http.StatusForbidden:
		d.warn(fmt.Sprintf("%s because the hub refused this host's human enrollment (HTTP %d)",
			unavailable, resp.StatusCode), checkHub)
	default:
		d.warn(fmt.Sprintf("could not verify joined human delivery because the enrollment check returned HTTP %d",
			resp.StatusCode), checkHub)
	}
}

// Identity is not route coverage. The generic command verdict supplied this
// incidentally; app-only fleets never took it. Keep it outside the coverage
// success callback, in both the scoped-host and legacy shared-secret paths.
func (d *diagnosis) noteJoinedHub(b *boardView) {
	if b != nil && b.Node != "" {
		d.note(fmt.Sprintf("this board is served by another daemon (node %s); "+
			"its own wake coverage is reported on that machine", b.Node))
	}
}

// checkJoinedWakeRoutes is the wake check on a machine whose board is served
// elsewhere. The HUB's wake configuration is on the hub, and this used to
// say only that; but this machine's own agents are woken by this machine's
// [wake.exec], run by `dibs host-bridge` (docs/NETWORK.md §5), and that is
// configured here and can be checked here: the entries exist, and a bridge
// is attached for this host.
func checkJoinedWakeRoutes(dir string, b *boardView, hosts hubHosts, ok reportFn, warn fixFn) {
	checkJoinedWakeRoutesWithDesktop(dir, b, hosts, antigravity.Installed(), ok, warn)
}

func checkJoinedWakeRoutesWithDesktop(
	dir string, b *boardView, hosts hubHosts, installed bool, ok reportFn, warn fixFn,
) {
	checkJoinedCoverage(dir, b, hosts, installed, nil, ok, warn)
}

// joinedWake is what doctor knows about this machine's wake route on a
// board served elsewhere: the harnesses its dibs.toml has commands for, the
// harnesses the bridge attached for this machine ADVERTISED when it
// started, and the agents here that need one, per harness.
type joinedWake struct {
	configured []string
	advertised []string
	attached   bool
	agents     map[string]int
	// threadless counts the agents here that no route can wake whatever
	// this machine configures: they have never supplied a harness thread
	// for a resume command to name.
	threadless int
}

// joinedWakeAdvice is the decision checkJoinedWakeRoutes reports: what is
// true of this machine's routes, and what would make the hub able to wake
// its agents. The hub's own coverage is still the hub's to report, and the
// advice says where. Split from the fetches so it can be tested without a
// daemon: the fetches are the caller's, because a check that called the
// network from inside was once measured against the developer's live board.
//
// THE BRIDGE'S WORD, NOT THE FILE'S. This counted commands in the file and
// asked whether a bridge was attached, and said "2 wake command(s) reach
// this machine's agents" for a bridge that had advertised only one of them:
// the bridge loads its routes when it starts, so an entry added afterwards
// reaches nobody until it is restarted; and an agent here on a harness with
// no entry at all was not mentioned, because nothing looked at the agents.
// Round twenty-five of the pre-release review.
func joinedWakeAdvice(j joinedWake, node, dir string) (okMsg, warnMsg, fix string) {
	toml := filepath.Join(dir, "dibs.toml")
	restart := "run `dibs host-bridge` with the same DIBS_ADDR and DIBS_DIR, and keep it running; the " +
		"hub's own coverage is reported by `dibs doctor` on the machine that runs the daemon"
	switch {
	case len(j.configured) == 0:
		return "", fmt.Sprintf("this board is served by another daemon (node %s), and %s has no [wake.exec] "+
				"entry, so agents on this machine cannot be woken: the hub's own commands run on the hub", node, toml),
			"add a [wake.exec.<harness>] block to " + toml + " (docs/CONFIGURATION.md) and run `dibs host-bridge`; " +
				"the hub's own coverage is reported by `dibs doctor` on the machine that runs the daemon"
	case !j.attached:
		return "", fmt.Sprintf("this board is served by another daemon (node %s), and no host bridge is "+
			"attached for this machine, so the %d wake command(s) in %s never run: the hub cannot "+
			"wake an agent here", node, len(j.configured), toml), restart
	}
	advertised := map[string]bool{}
	for _, h := range j.advertised {
		advertised[h] = true
	}
	var stale, uncovered []string
	for _, h := range j.configured {
		if !advertised[h] {
			stale = append(stale, h)
		}
	}
	for h, n := range j.agents {
		if !advertised[h] {
			uncovered = append(uncovered, fmt.Sprintf("%s (%d)", h, n))
		}
	}
	sort.Strings(stale)
	sort.Strings(uncovered)
	switch {
	case len(stale) > 0:
		return "", fmt.Sprintf("this board is served by another daemon (node %s); the host bridge attached "+
				"for this machine started before %s gained [wake.exec.%s], so the hub cannot use those "+
				"routes until it is restarted", node, toml, strings.Join(stale, "], [wake.exec.")),
			"restart `dibs host-bridge` on this machine; it reads its routes when it starts"
	case len(uncovered) > 0:
		return "", fmt.Sprintf("this board is served by another daemon (node %s); agents on this machine "+
				"run harnesses the host bridge attached for it cannot start: %s", node, strings.Join(uncovered, ", ")),
			"add a [wake.exec.<harness>] block for each to " + toml + " and restart `dibs host-bridge`"
	case j.threadless > 0:
		return "", fmt.Sprintf("this board is served by another daemon (node %s); the host bridge attached "+
				"for this machine can start %s, and %d agent(s) here have never supplied a harness thread "+
				"for a command to resume, so no route can wake them",
				node, strings.Join(j.advertised, ", "), j.threadless),
			"those agents reattach with their nonce inside a session their harness can resume (`resume`), " +
				"which is what records the thread; until then their mail waits for their next check_in"
	}
	return fmt.Sprintf("this board is served by another daemon (node %s); the host bridge attached for "+
		"this machine can start %s, which covers every wakeable agent using command routes here",
		node, strings.Join(j.advertised, ", ")), "", ""
}

// hubHosts is what the hub reports through GET /api/hosts: the bridges
// attached now with the harnesses each can start, AND the host ids the hub
// reads as itself.
//
// The second is not decoration. A bridge is a route for another machine's
// agents and never for a local one, and the hub's own [wake.exec] is the
// reverse, so every coverage answer here turns on "is this agent on the
// hub". Doctor used to decide that by comparing with the board's host id,
// which is the hub's CURRENT id and not the whole answer: rows written
// before the machine adopted a Supgang identity carry the ledger's node
// id, and rows older still carry an id kept as an alias. Both read as
// remote, so a local agent was reported covered by a bridge the engine
// refuses to use for it. The hub knows the set; it states it.
type hubHosts struct {
	bridges      []engine.HostBridgeInfo
	capabilities map[string]joinedBridgeCapabilities
	readError    string
	// self is empty against a daemon too old to say, and every caller
	// falls back to the board's host id then rather than calling
	// everything remote.
	self map[string]bool
}

// attachedHosts asks the hub. Zero value when it cannot say. Fetched by
// doctor itself and passed down, never from inside a check.
func attachedHosts() hubHosts {
	var out struct {
		Hosts []struct {
			engine.HostBridgeInfo
			// Explicit outer fields shadow future fields in HostBridgeInfo,
			// preserving omission even after the engine adds these booleans.
			NativeApp         *bool `json:"native_app"`
			NativeOnly        *bool `json:"native_only"`
			ClaudeObservation *bool `json:"claude_observation"`
		} `json:"hosts"`
		Self []string `json:"self"`
	}
	if err := get("/api/hosts", &out); err != nil {
		return hubHosts{readError: err.Error()}
	}
	h := hubHosts{capabilities: map[string]joinedBridgeCapabilities{}}
	for _, bridge := range out.Hosts {
		h.bridges = append(h.bridges, bridge.HostBridgeInfo)
		h.capabilities[bridge.Host] = joinedBridgeCapabilities{
			NativeApp: bridge.NativeApp, NativeOnly: bridge.NativeOnly, ClaudeObservation: bridge.ClaudeObservation,
		}
	}
	for _, id := range out.Self {
		if id == "" {
			continue
		}
		if h.self == nil {
			h.self = map[string]bool{}
		}
		h.self[id] = true
	}
	return h
}

// isSelf reports an agent's host as one the hub reads as its own. With no
// answer from the hub it compares with the board's id, which is what this
// did before the hub stated the set.
func (h hubHosts) isSelf(hostID, boardHostID string) bool {
	if hostID == "" {
		return false
	}
	if len(h.self) > 0 {
		return h.self[hostID]
	}
	return boardHostID != "" && hostID == boardHostID
}
