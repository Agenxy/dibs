// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// Waking an agent on ANOTHER machine.
//
// The hub decides THAT an agent should be woken; the agent's own machine
// decides HOW (docs/NETWORK.md §5, WAKE-MECHANISMS.md §5a). Every decision in
// waker.go, the cooldown, the failure-only retry, the recency window, the attempt count
// and the exit re-check, was paid for by a defect, and none of it depends on
// where the command runs. So the split is at execution alone: a remote agent
// gets a wakePlan with no argv and a host, runWake hands that plan to the
// bridge attached for the host, and the bridge's report of the outcome is the
// exit status the hub would otherwise have observed itself.
//
// The bridge on the other machine is `dibs host-bridge`. It subscribes to
// dibs://wake, stating the host it is and the harnesses its own [wake.exec]
// table can start, runs the operator's command THERE with the same
// substitutions the hub applies locally, and posts the result back. The hub
// therefore never learns a remote argv and never runs one: a hub that could
// make another machine execute a command it chose would be remote code
// execution with a friendlier name, which rule 5 refuses.
//
// What the bridge states is as strong as the bearer secret that let it in and
// no stronger: a bridge can attach for a host it is not on, and what that buys
// it is receiving the sentence "Dibs: check the board." meant for that host's
// agents, plus the thread ids their harnesses resume. SECURITY.md carries the
// row; §6 of NETWORK.md is where that becomes proved rather than asserted.

// WakeRequest is one wake the hub decided on for an agent on another machine,
// handed to that machine's bridge to run: exactly the substitutions a
// [wake.exec] entry there may take, and nothing an agent wrote.
type WakeRequest struct {
	CodexCheck        *CodexHostCheck `json:"codex_check,omitempty"`
	ClaudeObservation string          `json:"claude_observation,omitempty"`
	// Attestation requests a read-only Antigravity check. Its nonce never
	// identifies mail and a bridge must not submit anything for this frame.
	Attestation string `json:"antigravity_attestation,omitempty"`
	// AntigravityBinding fences a native desktop wake to the verified
	// conversation on this host. Only an explicitly capable bridge sees it.
	AntigravityBinding uint64 `json:"antigravity_binding,omitempty"`
	// TrackQueueOpen asks for the queue receipt before the separate app-open result.
	TrackQueueOpen bool `json:"track_queue_open,omitempty"`
	// NoNavigation permits native app input only. The hub hands this to a
	// bridge only after it explicitly advertises that it understands it.
	NoNavigation bool                    `json:"no_navigation,omitempty"`
	ID           uint64                  `json:"id"`
	Host         string                  `json:"host"`
	Agent        string                  `json:"agent"`
	Harness      string                  `json:"harness"`
	Thread       string                  `json:"thread"`
	CWD          string                  `json:"cwd"`
	From         string                  `json:"from"`
	MsgType      string                  `json:"msg_type"`
	Notice       string                  `json:"notice"`
	Pending      *wakeexec.PendingStatus `json:"pending,omitempty"`
	// Surface is the app the agent runs in, derived on its own machine
	// (harnessenv). ADDITIVE: a bridge too old to know it ignores it, which
	// leaves that bridge exactly as it was, queueing and never opening an app.
	Surface string `json:"surface,omitempty"`
}

// ReadOnly identifies a negotiated observation frame that cannot run a wake.
func (r WakeRequest) ReadOnly() bool {
	return r.Attestation != "" || r.ClaudeObservation != "" || r.CodexCheck != nil
}

// WakeResult is the bridge's report on one request: the exit status the hub
// would have seen had the command run here.
type WakeResult struct {
	CodexObservation  *CodexHostObservation        `json:"codex_observation,omitempty"`
	CodexTurn         *harnessenv.CodexTurnReceipt `json:"codex_turn,omitempty"`
	ClaudeObservation string                       `json:"claude_observation,omitempty"`
	ClaudeHost        *ClaudeHostObservation       `json:"claude_host,omitempty"`
	Attestation       string                       `json:"antigravity_attestation,omitempty"`
	NativeDelivery    string                       `json:"native_delivery,omitempty"`
	CodexAppEpoch     string                       `json:"codex_app_epoch,omitempty"`
	NoRetry           bool                         `json:"no_retry,omitempty"`
	// QueuedInputAt dates the admitted input on the receiving computer.
	QueuedInputAt time.Time `json:"queued_input_at,omitzero"`
	// QueueOpenResult completes the separately tracked open attempt.
	QueueOpenResult string `json:"queue_open_result,omitempty"`
	ID              uint64 `json:"id"`
	Host            string `json:"host"`
	OK              bool   `json:"ok"`
	Detail          string `json:"detail,omitempty"`
}

// HostBridgeInfo describes one attached bridge, for doctor.
type HostBridgeInfo struct {
	NativeApp         bool      `json:"native_app"`
	NativeOnly        bool      `json:"native_only"`
	CodexObservation  bool      `json:"codex_observation"`
	ClaudeObservation bool      `json:"claude_observation"`
	Antigravity       bool      `json:"antigravity_app,omitempty"`
	BackgroundOnly    bool      `json:"background_only_wake"`
	Host              string    `json:"host"`
	Harnesses         []string  `json:"harnesses"`
	Since             time.Time `json:"since"`
	AwayOpen          int       `json:"away_open"`
	OpenPolicy        string    `json:"open_policy"`
}

type hostBridge struct {
	codexObservation  bool
	codexStartup      bool
	codexEpoch        bool
	codexContact      bool
	codexQueueOpen    bool
	queueOpens        map[uint64]joinedQueueOpen
	claudeObservation bool
	claudeProbe       claudeHostProbe
	antigravityActive *joinedAntigravityCheck
	antigravityExpiry *time.Timer
	antigravityQueue  []joinedAntigravityCheck
	antigravity       bool
	nativeOnly        bool
	backgroundOnly    bool
	nativeApp         bool // additive delivery support, never inferred for a dormant old bridge
	harnesses         map[string]bool
	// cooldowns is what the bridge's own [wake.exec] table says per harness,
	// zero for the default: the hub spends the joined machine's cooldown for
	// its agents, not its own. Round nine of the pre-release review found
	// every remote route on the fixed default.
	cooldowns map[string]time.Duration
	awayOpen  int
	since     time.Time
	ch        chan WakeRequest
}

// hostWakes is the hub's side of the split: which hosts have a bridge attached
// and what each can start, plus the requests in flight awaiting a report.
type hostWakes struct {
	mu      sync.Mutex
	bridges map[string]*hostBridge
	pending map[uint64]pendingWake
	// next is the last wake id handed out. Seeded from the clock on first
	// use rather than from zero: a bridge that outlives a hub restart still
	// holds the ids of commands it is running, and a restarted counter
	// handed the same small numbers to new requests, which the bridge then
	// dropped as duplicates and the old commands' reports satisfied. Found
	// by the pre-release review.
	next uint64
}

// pendingWake is a request the hub is waiting on, and the host it went to:
// only that host's bridge may report it, and only that host's detaching
// fails it.
type pendingWake struct {
	codexCheck   string
	sentAt       time.Time
	codexStartup bool
	codexContact bool
	codexEpoch   bool
	bridge       *hostBridge
	native       bool
	plan         wakePlan
	host         string
	ch           chan WakeResult
}

// wakeRequestBuffer bounds what a bridge that has stopped reading can hold
// up: past it a request fails at once, which the waker treats like a command
// that failed to start (one deferral, no spent attempt).
const wakeRequestBuffer = 16

// ErrNoHost is AttachHostBridge's answer to a bridge that did not say which
// machine it is.
var ErrNoHost = errors.New("a host bridge must state the host it is on")

// AttachHostBridge registers the bridge for host and returns the channel its
// wake requests arrive on and the function that detaches it.
//
// One bridge per host: a second attach REPLACES the first, closing its
// channel, because the first is most often a stale stream from a bridge that
// reconnected, and refusing the live one for the dead one's sake would leave
// the host unreachable until a timeout nobody configured. Detaching fails
// every request in flight for the host, so a wake waiting on a report is
// released as a failure rather than held for the wake timeout.
func (e *Engine) AttachHostBridge(host string, harnesses []string) (<-chan WakeRequest, func(), error) {
	return e.AttachHostBridgeWith(host, harnesses, nil)
}

// AttachHostBridgeWith is AttachHostBridge with the cooldown each harness
// carries in the bridge's own [wake.exec] table (zero or absent: the default).
func (e *Engine) AttachHostBridgeWith(
	host string, harnesses []string, cooldowns map[string]time.Duration,
) (<-chan WakeRequest, func(), error) {
	return e.AttachHostBridgeCapabilities(host, harnesses, cooldowns, 0)
}

// AttachHostBridgeCapabilities records additive opening and native-input support.
// The optional flags are native input, native-only refusal, background-only
// cold delivery, Antigravity input, Claude observation, exact Codex turn
// observation, Codex startup, process and contact observation, and separate queue-open reports.
func (e *Engine) AttachHostBridgeCapabilities(
	host string, harnesses []string, cooldowns map[string]time.Duration, awayOpen int,
	nativeApp ...bool,
) (<-chan WakeRequest, func(), error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, nil, ErrNoHost
	}
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if hw.bridges == nil {
		hw.bridges = map[string]*hostBridge{}
	}
	if old := hw.bridges[host]; old != nil {
		old.clearJoinedAntigravityCheck()
		close(old.ch)
		// Whatever the old connection was waiting on is failed now, the way a
		// detach fails it. A request the old bridge read and is still running
		// reports through the new connection under the same id and host, and
		// finds nothing waiting, which costs one extra wake later; a request
		// still sitting unread in the old channel would otherwise hold its
		// waiter for the whole wake timeout and suppress further wakes for
		// that agent meanwhile. Found by the pre-release review.
		hw.failPendingLocked(host, "the host's bridge reconnected before reporting")
	}
	b := newHostBridge(harnesses, cooldowns, awayOpen, nativeApp)
	hw.bridges[host] = b
	// The mail this machine's agents were owed while no bridge was here: a
	// wake refused for want of a bridge schedules no retry, so without this
	// the bridge reconnecting changed nothing for a question that arrived
	// while it was down, and every hub start has the same order, bridges
	// attaching after the boot retries ran. The same retry boot arms, for
	// every agent on this host holding blocking mail. Off the caller's
	// goroutine, since it needs the loop, and skipped on an engine with no
	// loop (the zero-value engine tests build). Pre-release review, round
	// five.
	if e.ops != nil {
		go e.rearmHostWakes(host, b)
	}
	release := func() {
		hw.mu.Lock()
		defer hw.mu.Unlock()
		if hw.bridges[host] != b {
			return // replaced already; the replacement owns the host now
		}
		delete(hw.bridges, host)
		b.clearJoinedAntigravityCheck()
		close(b.ch)
		hw.failPendingLocked(host, "the host's bridge detached before reporting")
	}
	return b.ch, release, nil
}

func newHostBridge(harnesses []string, cooldowns map[string]time.Duration, awayOpen int, nativeApp []bool) *hostBridge {
	b := &hostBridge{
		harnesses: map[string]bool{}, cooldowns: map[string]time.Duration{},
		since: time.Now(), ch: make(chan WakeRequest, wakeRequestBuffer), awayOpen: awayOpen,
	}
	var caps [10]bool
	copy(caps[:], nativeApp)
	b.nativeApp, b.nativeOnly = caps[0], caps[0] && caps[1]
	b.backgroundOnly, b.antigravity = caps[2], caps[3]
	b.claudeObservation, b.codexObservation = caps[4], caps[5]
	b.codexStartup = b.codexObservation && caps[6]
	b.codexEpoch = b.codexObservation && caps[7]
	b.codexContact = b.codexObservation && caps[8]
	b.codexQueueOpen = b.codexContact && caps[9]
	extra := 0
	for _, enabled := range []bool{
		b.antigravity, b.claudeObservation, b.codexObservation, b.codexStartup, b.codexEpoch, b.codexContact,
	} {
		if enabled {
			extra++
		}
	}
	if extra != 0 {
		b.ch = make(chan WakeRequest, wakeRequestBuffer+extra)
	}
	for _, h := range harnesses {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			b.harnesses[h] = true
		}
	}
	for h, d := range cooldowns {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" && d > 0 {
			b.cooldowns[h] = d
		}
	}
	return b
}

// rearmHostWakes arms one retry for every agent on host that holds blocking
// mail, the way rearmDeferredWakes does for the whole board at boot.
func (e *Engine) rearmHostWakes(host string, bridge *hostBridge) {
	_, _ = e.query(context.Background(), func() core.Result {
		if !e.currentHostBridge(host, bridge) {
			return nil
		}
		now := time.Now()
		e.scanJoinedClaude(now)
		for _, l := range e.state.Agents {
			if l.Retired() || e.remoteHostOf(l) != host {
				continue
			}
			e.rearmJoinedAntigravityCheck(host, l)
			if e.owedSince(l, bridge.since) {
				e.rearmBlockingWake(l, now)
			}
		}
		e.startJoinedCodexTurnRecovery(host, bridge)
		e.startJoinedCodexEpochCheck(host, bridge)
		return core.Result{}
	})
}

// owedSince reports work that was already waiting when a bridge attached.
//
// Mail sent after the attach found that bridge, so its own arrival handles it.
// This scan runs a moment later on the writer: counting such mail started a
// second wake beside the first, and an app thread could get two notices for
// one message. The attach takes its time under the lock every bridge lookup
// needs, so mail that found no bridge is never dated after it.
func (e *Engine) owedSince(l *core.Agent, attached time.Time) bool {
	for _, m := range e.state.Inbox(l.ID) {
		if e.restartUnseenMail(l.ID, m) && m.SentAt.Before(attached) {
			return true
		}
	}
	return e.blockingNotices(l.ID) > 0
}

// failPendingLocked releases every wake waiting on this host as a failure.
// Callers hold hw.mu.
func (hw *hostWakes) failPendingLocked(host, detail string) {
	for id, p := range hw.pending {
		if p.host != host {
			continue // another host's wake, still running there
		}
		select {
		case p.ch <- lostHostWakeResult(id, host, detail, p.native):
		default:
		}
	}
}

// HostBridges lists the attached bridges, oldest first.
func (e *Engine) HostBridges() []HostBridgeInfo {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	out := make([]HostBridgeInfo, 0, len(hw.bridges))
	for host, b := range hw.bridges {
		hs := make([]string, 0, len(b.harnesses))
		for h := range b.harnesses {
			hs = append(hs, h)
		}
		sort.Strings(hs)
		policy := "app wakes restricted to negotiated native input or held until this host bridge is upgraded"
		if b.backgroundOnly {
			policy = "background-only ChatGPT wake requests; ended Claude sessions wait for their next ordinary run"
		}
		out = append(out, HostBridgeInfo{
			Host: host, Harnesses: hs, Since: b.since, AwayOpen: b.awayOpen, OpenPolicy: policy,
			BackgroundOnly: b.backgroundOnly, Antigravity: b.antigravity,
			NativeApp: b.nativeApp, NativeOnly: b.nativeOnly,
			ClaudeObservation: b.claudeObservation, CodexObservation: b.codexObservation,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// SelfHostIDs are every host id this daemon reads as ITSELF: the one it
// stamps with, the ledger's node id for rows written before it had a
// Supgang identity, and every id it used to answer to (SetHostAliases).
//
// Stated rather than guessed because the guess was wrong. `doctor` has to
// answer "is this agent on the hub" the same way the waker does, since a
// bridge is a route for another machine's agents and never for a local
// one, and the hub's own [wake.exec] is the reverse. Not knowing the
// aliases or the node id, doctor approximated with "the board's host id",
// and the approximation is silently wrong on exactly the machines the
// aliases exist for: a row from before a Supgang identity was adopted
// reads as remote, so doctor reports a local agent as covered by a bridge
// the engine will refuse to use. One fact, stated by the side that has it.
func (e *Engine) SelfHostIDs() []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id == "" || seen[id] || !e.localBoardHost(id) {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(e.HostID())
	if e.state != nil {
		add(e.state.NodeID)
	}
	for id := range e.hostAliases {
		add(id)
	}
	sort.Strings(out)
	return out
}

func (hw *hostWakes) nextRequestIDLocked() uint64 {
	if hw.next == 0 {
		hw.next = uint64(time.Now().UnixNano())
	}
	hw.next++
	return hw.next
}

// ReportWakeResult delivers a bridge's report to the wake waiting on it.
// False when nothing is waiting: an unknown id, a report for a request the
// hub already gave up on, or a bridge reporting for a host it did not run.
func (e *Engine) ReportWakeResult(res WakeResult) bool {
	return e.reportHostWakeResult(res, false)
}

func (e *Engine) reportHostWakeResult(res WakeResult, joined bool) bool {
	now := time.Now()
	hw := &e.hostWakes
	hw.mu.Lock()
	accepted, queued := e.reportHostWakeResultLocked(res, joined, now)
	hw.mu.Unlock()
	if queued.queueOutcome != nil {
		// Only joined reports carry a queue receipt. The joined result
		// endpoint runs on the writer, so schedule before acknowledging it.
		e.noteQueuedOpen(queued, queued.agent, false, now)
	}
	return accepted
}

func (e *Engine) reportHostWakeResultLocked(res WakeResult, joined bool, now time.Time) (bool, wakePlan) {
	hw := &e.hostWakes
	p, ok := hw.pending[res.ID]
	current := hw.bridges[p.host] == p.bridge
	if !ok || !p.acceptsResult(res, joined, current, now) {
		return false, wakePlan{}
	}
	if !joined || !current {
		res.CodexAppEpoch = "" // trust process stamps only on the current joined bridge
	}
	if p.codexContact && res.CodexObservation.Contact != nil {
		res.CodexObservation.Contact.receivedAt = now
	}
	select {
	case p.ch <- res:
		if joined && current && p.plan.request.TrackQueueOpen && res.OK &&
			!nativeDeliveryAccepted(res.NativeDelivery) && !res.QueuedInputAt.IsZero() {
			return true, p.bridge.rememberQueueOpen(res.ID, p.plan, res.QueuedInputAt, now)
		}
		return true, wakePlan{}
	default:
		return false, wakePlan{}
	}
}

func (p pendingWake) acceptsResult(res WakeResult, joined, current bool, now time.Time) bool {
	if p.host != strings.TrimSpace(res.Host) || (p.plan.request.AntigravityBinding != 0 && !joined) {
		return false
	}
	return p.codexCheck == "" || (joined && current && res.CodexObservation != nil &&
		res.CodexObservation.Nonce == p.codexCheck && now.Sub(p.sentAt) < codexHostCheckTimeout)
}

// remoteHostOf is the machine this agent is on when that is NOT this one, or
// "" for a local agent and for one that never said (unknown behaves as it
// always did: local).
func (e *Engine) remoteHostOf(l *core.Agent) string {
	if l == nil || l.Agent == nil || l.Agent.HostID == "" || e.state == nil {
		return ""
	}
	// THE HOST ID, not the ledger's node id: on a Supgang member the hub's
	// own agents are stamped with the Supgang node id, and comparing with
	// the ledger's would make every one of them look remote.
	// AND the ledger's node id, which is what this daemon's own agents were
	// stamped with before a Supgang identity was configured: a row that old
	// is still local, and WorkingDirectories draws the line the same way.
	// AND an id this machine used to answer to, for a row registered before
	// it adopted its Supgang identity: see SetHostAliases.
	if e.localBoardHost(l.Agent.HostID) {
		return ""
	}
	return l.Agent.HostID
}

// hostRouteFor reports the host whose attached bridge can start this agent's
// harness, for an agent on another machine. ok false for a local agent, and
// for a remote one whose host has no bridge attached or no entry for the
// harness: the hub's own [wake.exec] is never a route to another machine.
func (e *Engine) hostRouteFor(l *core.Agent) (host string, ok bool) {
	host = e.remoteHostOf(l)
	if host == "" {
		return "", false
	}
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	return host, hw.bridges[host].canWake(wakeHarness(l), joinedAntigravityBinding(l))
}

func (b *hostBridge) canWake(harness string, binding uint64) bool {
	if b == nil {
		return false
	}
	if harness == antigravity.Harness || harness == antigravity.Client {
		return b.antigravity && binding != 0
	}
	return b.harnesses[harness]
}

// hostCooldownFor is the cooldown the agent's host bridge stated for its
// harness, or the default when it stated none. Only meaningful when
// hostRouteFor says there is a route.
func (e *Engine) hostCooldownFor(l *core.Agent) time.Duration {
	host := e.remoteHostOf(l)
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if b := hw.bridges[host]; b != nil {
		if d := b.cooldowns[wakeHarness(l)]; d > 0 {
			return d
		}
	}
	return wakeCooldown
}

// requestRemoteWake hands the plan to the host's bridge and waits for its
// report, which stands in for the exit status of a local command. The wait is
// bounded by the same timeout a local command gets; a bridge that detaches
// meanwhile fails the request at once.
func (e *Engine) requestRemoteWake(plan wakePlan, agent string) bool {
	return e.requestRemoteWakeWithin(plan, agent, wakeTimeout+wakeGrace)
}

func (e *Engine) requestRemoteWakeWithin(plan wakePlan, agent string, within time.Duration) bool {
	return e.requestRemoteWakePlan(&plan, agent, within)
}

func (e *Engine) requestRemoteWakePlan(plan *wakePlan, agent string, within time.Duration) bool {
	// A query caller can return on shutdown while its admitted closure is
	// still running. The writer owns this copy, including the mutable outcome;
	// it never mutates the worker's plan through a captured pointer.
	captured := *plan
	if plan.nativeOutcome != nil {
		outcome := *plan.nativeOutcome
		captured.nativeOutcome = &outcome
	}
	prepare := func() core.Result { return e.prepareRemoteWake(captured, agent) }
	var result core.Result
	if e.wakeContext == nil {
		result = prepare() // decision fixtures have no writer
	} else {
		var err error
		result, err = e.query(e.wakeContext, prepare)
		if err != nil {
			// Cancellation cannot prove whether the writer already handed off.
			// A late pending entry belongs only to this retiring daemon engine.
			if plan.nativeOutcome == nil {
				plan.nativeOutcome = new(wakeexec.NativeOutcome)
			}
			plan.nativeOutcome.NoRetry = true
			plan.nativeOutcome.Disposition = "unknown"
			return false
		}
	}
	prepared := result["plan"].(wakePlan)
	if plan.nativeOutcome != nil && prepared.nativeOutcome != nil {
		*plan.nativeOutcome = *prepared.nativeOutcome
		prepared.nativeOutcome = plan.nativeOutcome
	}
	*plan = prepared
	if result["ready"] != true {
		return plan.nativeOutcome != nil && plan.nativeOutcome.Settled
	}
	if plan.host == "" {
		return e.runWakePlan(plan, agent)
	}
	id, _ := result["id"].(uint64)
	if id == 0 {
		return false
	}
	pending := result["pending"].(pendingWake)
	hw := &e.hostWakes
	defer func() {
		hw.mu.Lock()
		delete(hw.pending, id)
		hw.mu.Unlock()
	}()
	ok := e.awaitRemoteWake(plan, pending, id, agent, within)
	if ok {
		e.noteJoinedCodexAcceptance(*plan, pending.sentAt)
	}
	return ok
}

// Waiting remains off the writer, after binding validation and handoff.
func (e *Engine) awaitRemoteWake(
	plan *wakePlan, pending pendingWake, id uint64, agent string, within time.Duration,
) bool {
	slog.Info("wake handed to the agent's host", "agent", agent, "host", plan.host,
		"harness", plan.request.Harness, "request", id)
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case res := <-pending.ch:
		plan.noteRemoteNativeOutcome(res)
		if res.NativeDelivery == wakeexec.QueueDeferred {
			plan.commandOutcome.Deferred = true
			return false
		}
		if res.OK {
			slog.Info("the agent's host reports the wake ran", "agent", agent, "host", plan.host, "request", id)
			return true
		}
		slog.Info("the agent's host reports the wake failed", "agent", agent, "host", plan.host,
			"request", id, "detail", res.Detail)
		return false
	case <-timer.C:
		if plan.request.AntigravityBinding != 0 && plan.nativeOutcome != nil {
			// The bridge may have submitted before the report deadline.
			plan.nativeOutcome.NoRetry = true
			plan.nativeOutcome.Disposition = "unknown"
		}
		slog.Info("the agent's host never reported on the wake", "agent", agent, "host", plan.host, "request", id)
		return false
	case <-e.deliveryContext().Done():
		if plan.nativeOutcome != nil {
			plan.nativeOutcome.NoRetry = true
			plan.nativeOutcome.Disposition = "unknown"
		}
		return false
	}
}

func (plan *wakePlan) noteRemoteNativeOutcome(res WakeResult) {
	if plan.nativeOutcome == nil {
		return
	}
	plan.nativeOutcome.NoRetry = res.NoRetry
	plan.nativeOutcome.Disposition = res.NativeDelivery
	plan.nativeOutcome.OK = nativeDeliveryAccepted(res.NativeDelivery)
	if plan.request.Surface == harnessenv.ChatGPTApp && plan.nativeOutcome.OK &&
		validJoinedCodexEpoch(res.CodexAppEpoch) {
		plan.receivingCodexEpoch = res.CodexAppEpoch
	}
	plan.nativeOutcome.Settled = res.NativeDelivery == "settled"
	if turn := res.CodexTurn; plan.nativeOutcome.OK && turn != nil && len(turn.ID) <= 128 {
		plan.nativeOutcome.TurnID, plan.nativeOutcome.TurnOfferedAt = turn.ID, turn.OfferedAt
	}
}

func hostCanReceivePlan(plan wakePlan, bridge *hostBridge) bool {
	if plan.request.AntigravityBinding != 0 {
		return bridge.antigravity
	}
	return !plan.request.NoNavigation || bridge.nativeOnly
}

func remoteAppWake(r WakeRequest) bool {
	return r.Surface == harnessenv.ChatGPTApp || r.Surface == harnessenv.ClaudeDesktop ||
		(r.Surface == "" && strings.Contains(strings.ToLower(r.Harness), "codex"))
}
