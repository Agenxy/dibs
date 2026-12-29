// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// rpcErrFrom maps a core error to a JSON-RPC error, preserving the code/hint.
func rpcErrFrom(err error) *rpcError {
	var ce *core.Error
	if errors.As(err, &ce) {
		return &rpcError{Code: -32000, Message: ce.Msg, Data: map[string]any{"code": ce.Code, "hint": ce.Hint}}
	}
	return &rpcError{Code: -32603, Message: err.Error()}
}

// metaTokenKey names the _meta field that carries an agent token in a
// subscriptions/listen (or resources/read) request, so an inbox subscription can
// be scoped to the caller's agent. The daemon connection is already gated by the
// local secret; this token identifies WHICH agent's mailbox to watch. It is a
// field NAME, not a secret value.
const metaTokenKey = "com.dibs/token" //nolint:gosec // G101: metadata key name, not a credential

// subscriptionParams is the SEP-2575 subscriptions/listen params shape.
type subscriptionParams struct {
	Meta          map[string]any `json:"_meta"`
	Notifications struct {
		ToolsListChanged      bool     `json:"toolsListChanged"`
		PromptsListChanged    bool     `json:"promptsListChanged"`
		ResourcesListChanged  bool     `json:"resourcesListChanged"`
		ResourceSubscriptions []string `json:"resourceSubscriptions"`
		// TaskIDs subscribes to notifications/tasks (the tasks extension).
		TaskIDs []string `json:"taskIds"`
	} `json:"notifications"`
}

// sseStream writes JSON-RPC messages as SSE `data:` events on a flushed writer.
type sseStream struct {
	w  http.ResponseWriter
	fl http.Flusher
}

func (s sseStream) send(v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", b); err != nil {
		return false
	}
	s.fl.Flush()
	return true
}

func (s sseStream) comment() bool {
	if _, err := fmt.Fprint(s.w, ": keepalive\n\n"); err != nil {
		return false
	}
	s.fl.Flush()
	return true
}

// serveSubscription implements SEP-2575 `subscriptions/listen` over HTTP: the
// POST response is a long-lived SSE stream whose first message is
// notifications/subscriptions/acknowledged, followed by
// notifications/resources/updated whenever a subscribed resource changes. This
// is the spec-native push path (the future-proof successor to await_events);
// whether a host surfaces the notification to the model is the host's call, but
// the server half is standards-correct and harmless when unused.
//
// Dibs honors two resource URIs:
//   - dibs://board : any board change (agents/slots/claims). No token needed.
//   - dibs://inbox : mail to the caller's agent. Requires an agent token in
//     _meta[com.dibs/token] so it can be scoped and access-checked.
func (s *Server) serveSubscription(w http.ResponseWriter, r *http.Request, req *rpcRequest) {
	var p subscriptionParams
	_ = json.Unmarshal(req.Params, &p)
	if s.serveSpecialSubscription(w, r, req, p) {
		return
	}
	s.serveResourceSubscription(w, r, req, p)
}

// Check task capabilities even when a combined subscription also names
// resources: requesting task notifications requires them on this call.
func (s *Server) serveSpecialSubscription(
	w http.ResponseWriter, r *http.Request, req *rpcRequest, p subscriptionParams,
) bool {
	if len(p.Notifications.TaskIDs) > 0 {
		if err := requireTasks(r.Context(), req.Params); err != nil {
			writeRPC(w, http.StatusOK, req.ID, nil, err)
			return true
		}
	}
	if containsStr(p.Notifications.ResourceSubscriptions, WakeURI) {
		s.serveWakeSubscription(w, r, req, p)
		return true
	}
	if len(p.Notifications.TaskIDs) > 0 && len(p.Notifications.ResourceSubscriptions) == 0 {
		s.serveTaskSubscription(w, r, req, p.Notifications.TaskIDs)
		return true
	}
	return false
}

func (s *Server) serveResourceSubscription(
	w http.ResponseWriter, r *http.Request, req *rpcRequest, p subscriptionParams,
) {
	wantBoard := containsStr(p.Notifications.ResourceSubscriptions, "dibs://board")
	wantInbox := containsStr(p.Notifications.ResourceSubscriptions, "dibs://inbox")

	// Resolve the agent (for inbox scoping) and the current serial in one call.
	token := ""
	if wantInbox {
		token, _ = p.Meta[metaTokenKey].(string)
		if token == "" {
			writeRPC(w, http.StatusBadRequest, req.ID, nil, &rpcError{
				Code: -32602, Message: "dibs://inbox subscription requires an agent token in _meta['" + metaTokenKey + "']",
			})
			return
		}
	}
	connection := inboxWatchConnection(p.Meta)
	agentID, since, releaseCredential, err := s.eng.BeginInboxSubscription(r.Context(), token, connection)
	if err != nil {
		writeRPC(w, http.StatusOK, req.ID, nil, rpcErrFrom(err))
		return
	}
	defer releaseCredential()
	// BEFORE THE ACKNOWLEDGMENT, so there is no window in which this stream is
	// live and the daemon still believes it owns the session socket. See
	// selfWakeRoute.
	digest, releaseClaim := s.selfWakeRoute(r, p, token, wantInbox)
	defer releaseClaim()
	// A reconnecting subscriber says where it left off, and the gap is
	// replayed from the ring rather than lost.
	cursor, resuming := since, false
	if v, ok := p.Meta[SinceMetaKey].(float64); ok && v >= 0 && uint64(v) < since {
		cursor, resuming = uint64(v), true
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeRPC(w, http.StatusInternalServerError, req.ID, nil,
			&rpcError{Code: -32603, Message: "streaming not supported by this server"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	stream := sseStream{w: w, fl: flusher}

	// SEP-2575: acknowledge first, echoing only the notification types honored.
	honored := map[string]any{}
	if subs := honoredURIs(wantBoard, wantInbox); len(subs) > 0 {
		honored["resourceSubscriptions"] = subs
	}
	// The acknowledgment names the serial the subscription starts from, so a
	// subscriber that drops before its first notification reconnects with a
	// cursor rather than blind. Found by the pre-release review, round
	// thirteen.
	// THE CURSOR, NOT THE PRESENT. A resuming subscriber's acknowledgment
	// carried the current serial before the gap was replayed; a drop between
	// the two made the next reconnect skip the gap for good. Found by the
	// pre-release review, round sixteen.
	stream.send(notification("notifications/subscriptions/acknowledged", map[string]any{
		"notifications": honored, "_meta": map[string]any{SerialMetaKey: cursor},
	}, req.ID))

	// THE GAP, FILTERED FIRST. Subscribe replays the gap through a bounded
	// channel and drops what does not fit, before anything is filtered, so a
	// backlog of unrelated board events crowded out the one notification
	// that would have woken the agent. The events addressed to this agent
	// are replayed here from the ring, filtered, in full; the channel replay
	// below may repeat some, and a repeat coalesces where a loss does not.
	// Found by the pre-release review, round fifteen.
	// SUBSCRIBED FIRST, FROM THE PRESENT. The live channel used to be opened
	// after the gap was replayed, and from the cursor: its catch-up pushed
	// the whole gap into a 256-event buffer that drops when full, so a long
	// gap filled it with history already replayed above and a question sent
	// while the replay was being written landed past the buffer, in neither
	// the replay nor the stream. The channel opens before the replay and
	// starts where SubscribeInfo read the serial, so anything after that
	// point is buffered while the replay runs; the replay covers the gap up
	// to it, and a repeat coalesces where a loss does not. Found by the
	// pre-release review, round thirty-one.
	sub, cancel := s.eng.SubscribeTracked(since)
	defer cancel()
	// Fixed for the lifetime of the stream: 2026-07-28 carries the whole
	// subscription in the listen call, so there is nothing to re-read.
	// THE STANDING IS NOT. The session the stream serves is the one the
	// bridge attaches to every call; whether the agent is still there, and
	// whether the token still names it, is asked as each notification is
	// about to go out. See core.StreamStanding.
	session, _ := p.Meta[SessionMetaKey].(string)
	claim, _ := p.Meta[SelfWakeClaimMetaKey].(string)
	logical, _ := p.Meta[NativeMailboxMetaKey].(string)
	selfWakes, _ := p.Meta[SelfWakeMetaKey].(bool)
	standing := func() (bool, bool) {
		if token == "" {
			// A stream following the board alone answers to no credential.
			// The check applied to it looked the empty token up, found no
			// agent, and closed the stream on its first notification. Found
			// by the pre-release review, round sixty.
			return true, true
		}
		return s.eng.SelfWakeStanding(selfWakePeerContext(r.Context()), token, session, claim, logical, selfWakes)
	}
	// The gap too: a left-behind bridge that reconnected after a daemon
	// restart was handed the mail it had missed, and woke on it. The standing
	// is re-read as the replay writes, because the agent can move mid-replay.
	if _, held := standing(); resuming && wantInbox && held &&
		!s.replayGap(r.Context(), stream, req.ID, agentID, cursor, standing, digest) {
		return
	}
	s.pump(r, stream, sub, since, req.ID, func() (string, bool, bool) {
		return agentID, wantInbox, wantBoard
	}, standing, digest)
}

// WakeURI is the resource a host bridge subscribes to: the wakes the hub has
// decided on for agents on the bridge's machine. Not an agent's resource and
// never listed for one: it carries no mail, only the sentence every wake
// carries and what a [wake.exec] entry substitutes. See engine/hostwake.go.
const WakeURI = "dibs://wake"

// WakeKeepaliveMetaKey explicitly describes this stream's activity contract.
// A new bridge must not infer a timeout from a release number: older hubs may
// carry no promise, and a quiet legacy stream must remain attached.
const WakeKeepaliveMetaKey = "com.dibs/wake_keepalive_ms"

const wakeKeepalive = 25 * time.Second

// WakeHarnessesMetaKey is, on a dibs://wake listen, the harnesses the bridge's
// own [wake.exec] table can start, lowercased. A remote agent whose harness is
// not in its host's list has no route, and doctor says so there.
const WakeHarnessesMetaKey = "com.dibs/wake_harnesses"

// WakeCooldownsMetaKey is, on the same listen, the cooldown each of those
// harnesses carries in the bridge's own [wake.exec] table, as Go duration
// strings keyed by harness: the hub spends the joined machine's cooldown for
// its agents. Absent or zero means the default.
const WakeCooldownsMetaKey = "com.dibs/wake_cooldowns"

// AwayOpenMetaKey is retained on the wire. Version 1 is away-only opening;
// version 2 opens ChatGPT promptly with -g and a shared per-thread memo while
// retaining away-only Claude recovery. Version 3 also opens closed Claude
// sessions immediately, with no presence/idle gate. Older readers ignore
// unknown versions.
// This is historical metadata, not permission to navigate. BackgroundOnlyMetaKey
// now determines whether a bridge can receive a cold app plan.
const AwayOpenMetaKey = "com.dibs/away_open"

// NativeAppMetaKey explicitly opts a bridge into immediate native app input.
// Omission leaves a dormant older bridge's queue behaviour unchanged.
const NativeAppMetaKey = "com.dibs/native_app_delivery"

// NativeOnlyMetaKey makes an archived native-only plan safe for this reader.
// A dormant old bridge cannot advertise it, so the hub never gives it one.
const NativeOnlyMetaKey = "com.dibs/native_only_wake"

// BackgroundOnlyMetaKey advertises non-navigating cold delivery. Without it,
// an app plan is restricted to negotiated native input or retained at the hub.
const BackgroundOnlyMetaKey = "com.dibs/background_only_wake"

// AntigravityWakeMetaKey opts a joined bridge into native Antigravity input.
const AntigravityWakeMetaKey = "com.dibs/antigravity_app_wake"

// ClaudeObservationMetaKey opts a joined bridge into read-only Desktop checks.
const ClaudeObservationMetaKey = "com.dibs/claude_desktop_observation"

// CodexObservationMetaKey opts a joined bridge into exact-turn observations.
const CodexObservationMetaKey = "com.dibs/codex_turn_observation"

// CodexStartupObservationMetaKey opts a joined bridge into recent rollout snapshots.
const CodexStartupObservationMetaKey = "com.dibs/codex_startup_observation"

// CodexAppEpochMetaKey opts a joined bridge into read-only process observations.
const CodexAppEpochMetaKey = "com.dibs/codex_app_epoch"

// CodexContactMetaKey authorizes read-only joined ChatGPT contact checks.
const CodexContactMetaKey = "com.dibs/codex_contact_observation"

// CodexQueueOpenMetaKey opts into separate queue admission and app-open reports.
const CodexQueueOpenMetaKey = "com.dibs/codex_queue_open_receipt"

// serveWakeSubscription holds one stream open for one host's bridge and
// pushes each wake request the hub decides on for that host as a
// resources/updated notification whose _meta is the request. The bridge runs
// its operator's command and reports through POST /api/wake-result; the hub
// treats that report as the exit status it would otherwise have observed.
//
// A wake stream serves nothing else: it is a different kind of client from an
// agent's bridge, and one stream doing two jobs is how the inbox and board
// streams once got each other's cursors.
func (s *Server) serveWakeSubscription(w http.ResponseWriter, r *http.Request, req *rpcRequest, p subscriptionParams) {
	host, _ := p.Meta[HostMetaKey].(string)
	principal, scoped := engine.HostPrincipalFrom(r.Context())
	if scoped {
		host = principal.HostID
	}
	harnesses := wakeHarnessesIn(p.Meta)
	native, _ := p.Meta[NativeAppMetaKey].(bool)
	nativeOnly, _ := p.Meta[NativeOnlyMetaKey].(bool)
	backgroundOnly, _ := p.Meta[BackgroundOnlyMetaKey].(bool)
	antigravity, _ := p.Meta[AntigravityWakeMetaKey].(bool)
	claude, _ := p.Meta[ClaudeObservationMetaKey].(bool)
	codex, _ := p.Meta[CodexObservationMetaKey].(bool)
	codexStartup, _ := p.Meta[CodexStartupObservationMetaKey].(bool)
	codexEpoch, _ := p.Meta[CodexAppEpochMetaKey].(bool)
	codexContact, _ := p.Meta[CodexContactMetaKey].(bool)
	codexQueueOpen, _ := p.Meta[CodexQueueOpenMetaKey].(bool)
	reqs, release, err := s.eng.AttachHostBridgeCapabilities(
		host, harnesses, wakeCooldownsIn(p.Meta), awayOpenIn(p.Meta),
		native, nativeOnly, backgroundOnly, scoped && antigravity, scoped && claude,
		scoped && codex, scoped && codexStartup, scoped && codexEpoch, scoped && codexContact, scoped && codexQueueOpen)
	if err != nil {
		writeRPC(w, http.StatusBadRequest, req.ID, nil, &rpcError{
			Code: -32602, Message: WakeURI + " subscription requires the bridge's host in _meta['" + HostMetaKey + "']",
		})
		return
	}
	defer release()
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeRPC(w, http.StatusInternalServerError, req.ID, nil,
			&rpcError{Code: -32603, Message: "streaming not supported by this server"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	stream := sseStream{w: w, fl: flusher}
	if !stream.send(notification("notifications/subscriptions/acknowledged", map[string]any{
		"notifications": map[string]any{"resourceSubscriptions": []string{WakeURI}},
		"_meta": map[string]any{
			HostMetaKey: host, WakeHarnessesMetaKey: harnesses,
			WakeKeepaliveMetaKey: wakeKeepalive.Milliseconds(),
		},
	}, req.ID)) {
		return
	}
	pumpWake(r.Context(), stream, reqs, req.ID)
}

// wakeHarnessesIn reads the harness list a bridge stated on its listen.
func wakeHarnessesIn(meta map[string]any) []string {
	var out []string
	raw, _ := meta[WakeHarnessesMetaKey].([]any)
	for _, h := range raw {
		if str, ok := h.(string); ok {
			out = append(out, str)
		}
	}
	return out
}

// wakeCooldownsIn reads the per-harness cooldowns a bridge states on attach;
// a value that does not parse is left to the default rather than refused.
func wakeCooldownsIn(meta map[string]any) map[string]time.Duration {
	raw, _ := meta[WakeCooldownsMetaKey].(map[string]any)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]time.Duration, len(raw))
	for h, v := range raw {
		if str, ok := v.(string); ok {
			if d, err := time.ParseDuration(str); err == nil && d > 0 {
				out[h] = d
			}
		}
	}
	return out
}

// pumpWake pushes each request as a resources/updated notification until the
// client goes, the stream fails, or a newer bridge for the host replaces this
// one (which closes reqs).
func pumpWake(ctx context.Context, stream sseStream, reqs <-chan engine.WakeRequest, subID json.RawMessage) {
	reason := "context canceled"
	defer func() {
		// Unlike an in-flight stage, an exit must remain visible after cancellation.
		engine.MarkRequestStage(context.WithoutCancel(ctx), "wake stream ended: "+reason)
		principal, _ := engine.HostPrincipalFrom(ctx)
		slog.Debug("wake stream ended", "host", principal.HostID, "reason", reason)
	}()
	keepalive := time.NewTicker(wakeKeepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if !stream.comment() {
				reason = "send failed"
				return
			}
		case wr, open := <-reqs:
			if ctx.Err() != nil {
				return
			}
			if !open {
				reason = "request channel closed"
				return
			}
			if wr.ClaudeObservation != "" {
				slog.Debug("joined Claude observation forwarding", "host", wr.Host, "request", wr.ID)
			}
			params := map[string]any{"uri": WakeURI, "_meta": wakeResourceMeta(wr)}
			if !stream.send(notification("notifications/resources/updated", params, subID)) {
				reason = "send failed"
				return
			}
		}
	}
}

// selfWakeRoute takes the bridge's claim on its own session socket and returns
// the digest its notifications should carry, plus the release for when the
// stream ends.
func wakeResourceMeta(wr engine.WakeRequest) map[string]any {
	meta := map[string]any{
		"id": wr.ID, "host": wr.Host, "agent": wr.Agent, "harness": wr.Harness,
		"thread": wr.Thread, "cwd": wr.CWD, "from": wr.From, "msg_type": wr.MsgType, "notice": wr.Notice,
		"surface": wr.Surface, "no_navigation": wr.NoNavigation,
	}
	if wr.Attestation != "" || wr.AntigravityBinding != 0 {
		meta["antigravity_attestation"] = wr.Attestation
		meta["antigravity_binding"] = wr.AntigravityBinding
	}
	if wr.TrackQueueOpen {
		meta["track_queue_open"] = true
	}

	if wr.CodexCheck != nil {
		meta["codex_check"] = wr.CodexCheck
	}
	if wr.ClaudeObservation != "" {
		meta["claude_observation"] = wr.ClaudeObservation
	}
	return meta
}

// ONE WRITER TO THE SESSION SOCKET, chosen by the side that can prove it will
// deliver.
//
// A bridge running inside a Claude Code session declares SelfWakeMetaKey when
// the harness gave it a message socket. For as long as its stream is open the
// daemon stops writing to that socket itself, because it was writing to the
// same one: the operator got two notifications per message, the bridge's
// content-free line arriving first because it needs no sidecar lookup. In
// exchange the stream's inbox notifications carry the digest the daemon would
// have sent, so the surviving card is the informative one.
//
// Released with the stream. A bridge that goes away hands the socket route
// straight back, which is the behaviour of every harness that declares nothing.
func (s *Server) selfWakeRoute(
	r *http.Request, p subscriptionParams, token string, wantInbox bool,
) (digestFunc, func()) {
	selfWakes, _ := p.Meta[SelfWakeMetaKey].(bool)
	if !selfWakes || !wantInbox || token == "" {
		return nil, func() {}
	}
	session, _ := p.Meta[SessionMetaKey].(string)
	claim, _ := p.Meta[SelfWakeClaimMetaKey].(string)
	logical, _ := p.Meta[NativeMailboxMetaKey].(string)
	release, _ := s.eng.AttachSelfWakerFor(selfWakePeerContext(r.Context()), token, session, claim, logical)
	// The ordinary claim may be pending a recorded session rebind. Standing
	// gates every replay/live notification; keeping the closure does not read
	// mail before that gate, and lets the same open stream deliver afterwards.
	return func(ev core.Event) string {
		from, _ := ev.Data["from"].(string)
		kind, _ := ev.Data["msg_type"].(string)
		text, err := s.eng.WakeDigestFor(r.Context(), token, from, kind)
		if err != nil {
			// The stream survives a digest this daemon could not build: the
			// notification still names the event and the message type, and
			// dropping it instead would turn a formatting failure into a lost
			// wake. The bridge sends nothing for a notification with no digest,
			// which is the same position an older daemon leaves it in.
			return ""
		}
		return text
	}, release
}

// standingFunc reports, as a notification is about to go out, whether the
// stream's credential is still live and whether its agent still holds the
// session it serves. A stream whose token is gone ends; one whose agent has
// moved to another session keeps its board notifications and withholds the
// inbox, which is the daemon's own rule for where a wake may go.
type standingFunc func() (live, held bool)

// pump forwards resource-change notifications until the client disconnects.
// wantsFunc reports what a stream should deliver RIGHT NOW: the agent whose
// inbox it follows, and whether it follows the inbox and the board at all.
//
// A function rather than three values captured when the stream opened, because
// the legacy transport lets a client subscribe and unsubscribe while its stream
// is already open. Captured values meant a subscribe AFTER the GET was never
// noticed and an unsubscribe never took effect: the stream kept delivering what
// the client had asked to stop hearing, and stayed silent about what it had
// just asked for.
type wantsFunc func() (agentID string, inbox, board bool)

// last is the serial the stream is complete up to when the pump starts: the
// point the subscription's channel began at. The channel drops when its
// buffer is full rather than stall the writer loop, and says so (Lost); the
// pump then refills from the ring everything after the last serial it
// delivered, so a burst during a slow replay costs repeats, which coalesce,
// and not a question, which did not. Found by the pre-release review, round
// thirty-three.
func (s *Server) pump(r *http.Request, stream sseStream, sub *engine.Subscription, last uint64,
	subID json.RawMessage, wants wantsFunc, standing standingFunc, digest digestFunc,
) {
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	ctx := r.Context()
	// The position starts at the end of `last`: everything at that serial
	// was covered by the caller, so a refill must not repeat it.
	p := &pumpState{
		s: s, ctx: ctx, stream: stream, sub: sub, last: last, lastSub: math.MaxInt, subID: subID,
		wants: wants, standing: standing, digest: digest,
	}
	if !p.refill() { // the replay may have run long enough to overflow already
		return
	}
	for {
		select {
		case <-ctx.Done(): // client closed the stream = cancellation (SEP-2575)
			return
		case <-keepalive.C:
			if !stream.comment() || !p.refill() {
				return
			}
		case ev, open := <-sub.C:
			if !open {
				return
			}
			if !p.refill() || !p.deliver(ev) {
				return
			}
		}
	}
}

// pumpState is one stream's position: the event it is complete up to.
//
// A POSITION, NOT A SERIAL. One op emits several events at one serial,
// numbered by Sub, and the channel drops one event at a time: the first
// event of a prune was delivered, the position moved to its serial, the
// three after it at the same serial were dropped, and the refill asked for
// strictly later serials and recovered none of them. The position is
// (serial, sub), and a refill re-reads the position's serial and skips what
// it already delivered. Found by the pre-release review, round thirty-eight.
type pumpState struct {
	s       *Server
	ctx     context.Context
	stream  sseStream
	sub     *engine.Subscription
	last    uint64
	lastSub int
	subID   json.RawMessage
	wants   wantsFunc
	// standing is asked before each notification goes out; nil for a
	// stream that answers to no credential.
	standing standingFunc
	// digest says what an inbox notification should tell a self-waking
	// bridge; nil for every stream that did not declare one.
	digest digestFunc
}

// seen reports whether ev is at or before the position.
func (p *pumpState) seen(ev core.Event) bool {
	// A RESYNCED EVENT IS NOT A POSITION. Events rebuilt from the inbox carry
	// no Sub, so every one of them lands on zero, and a stream whose position
	// was already (serial, 0) skipped one as though it had been delivered: an
	// adoption emits agent.updated at sub 0 and the mail event after it, so
	// delivering the first and losing the second left the rebuilt notice
	// looking seen. The mail then sat in the inbox with nothing to announce
	// it, which is the exact loss the resync exists to repair.
	//
	// These describe what is STILL OWED, read from the mail rather than from
	// the ring, so a position cannot prove one was delivered. A repeat
	// coalesces at the subscriber where a loss does not, which is the trade
	// this whole path is built on. Found by the pre-release review, round
	// sixty-nine.
	if resynced, _ := ev.Data["resynced"].(bool); resynced {
		return false
	}
	return ev.Serial < p.last || (ev.Serial == p.last && ev.Sub <= p.lastSub)
}

// deliver forwards one event the stream follows and advances the position.
func (p *pumpState) deliver(ev core.Event) bool {
	agentID, wantInbox, wantBoard := p.wants()
	if uri := matchedURI(ev, agentID, wantInbox, wantBoard); uri != "" || ev.Type == core.AgentCredentialsRotated {
		if p.standing != nil {
			live, held := p.standing()
			if !live {
				return false // rotated away or retired: whoever holds the new token subscribes afresh
			}
			if !held && uri == "dibs://inbox" {
				uri = "" // the agent is in another session; its mail wakes that one
			}
		}
		if uri != "" && !p.stream.send(resourceUpdated(uri, p.subID, ev, p.digest)) {
			return false
		}
	}
	if ev.Type != engine.SocketReadyEvent && (ev.Serial > p.last || (ev.Serial == p.last && ev.Sub > p.lastSub)) {
		p.last, p.lastSub = ev.Serial, ev.Sub
	}
	return true
}

// refill replays from the ring everything after the position when the
// channel reports it dropped something; otherwise it does nothing.
func (p *pumpState) refill() bool {
	if !p.sub.Lost() {
		return true
	}
	// From the position's own serial, because the rest of it may be what
	// was dropped; what was delivered is skipped by position. The position
	// is passed as-is: eventsAfter reads inclusively and detects a position
	// the ring has passed, where the old decrement-then-EventsSince turned a
	// position of one into the "whole ring" sentinel. Found by the
	// pre-release review, round sixty-one.
	for _, ev := range p.s.eventsAfter(p.ctx, p.last, p.wants) {
		if p.seen(ev) {
			continue
		}
		if !p.deliver(ev) {
			return false
		}
	}
	return true
}

// eventsAfter is every event after last, from the ring; past the ring, what
// the inbox still owes (ResyncFor), for a stream that follows one.
func (s *Server) eventsAfter(ctx context.Context, pos uint64, wants wantsFunc) []core.Event {
	res, err := s.eng.EventsFrom(ctx, pos)
	var ce *core.Error
	if errors.As(err, &ce) && ce.Code == "E_CURSOR_TOO_OLD" {
		agentID, wantInbox, wantBoard := wants()
		var evs []core.Event
		if wantInbox && agentID != "" {
			// ResyncFor is exclusive (mail after the cursor), and the position
			// itself may hold dropped mail, so it reads from one before.
			cursor := pos
			if cursor > 0 {
				cursor--
			}
			evs, _ = s.eng.ResyncFor(ctx, agentID, cursor)
		}
		// THE BOARD HAS CHANGED, WHATEVER IT CHANGED TO. A board-only
		// subscriber past the ring got nothing here, with its loss mark
		// already cleared, and stayed on a stale board until the next change
		// happened to reach it. One board notice says "look again"; the
		// board resource is a snapshot, so that is all a board subscriber
		// ever needs. Found by the pre-release review, round fifty-three.
		if wantBoard {
			if _, now, ierr := s.eng.SubscribeInfo(ctx, ""); ierr == nil {
				evs = append(evs, core.Event{Serial: now, Type: "board.resynced", Data: map[string]any{"resynced": true}})
			}
		}
		return evs
	}
	if err != nil || res["error"] != nil {
		return nil
	}
	evs, _ := res["events"].([]core.Event)
	return evs
}

// matchedURI returns the subscribed resource URI an event changed, or "".
func matchedURI(ev core.Event, agentID string, wantInbox, wantBoard bool) string {
	if wantInbox && ev.To == agentID && (strings.HasPrefix(ev.Type, "message.") || ev.Type == engine.SocketReadyEvent) {
		return "dibs://inbox"
	}
	if wantBoard && isBoardEvent(ev) {
		return "dibs://board"
	}
	return ""
}

func honoredURIs(wantBoard, wantInbox bool) []string {
	subs := make([]string, 0, 2)
	if wantBoard {
		subs = append(subs, "dibs://board")
	}
	if wantInbox {
		subs = append(subs, "dibs://inbox")
	}
	return subs
}

func isBoardEvent(ev core.Event) bool {
	for _, pfx := range []string{"agent.", "slot.", "claim.", "board."} {
		if strings.HasPrefix(ev.Type, pfx) {
			return true
		}
	}
	return false
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// notification builds a JSON-RPC notification, tagging it with the subscription
// id in _meta so STDIO clients can demultiplex (SEP-2575).
func notification(method string, params map[string]any, subID json.RawMessage) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	meta, _ := params["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	if len(subID) > 0 {
		meta["io.modelcontextprotocol/subscriptionId"] = subID
	}
	params["_meta"] = meta
	return map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
}

// EventMetaKey and MsgTypeMetaKey name, in an inbox notification's _meta, the
// event that changed the inbox and the type of mail it carried. A subscriber
// can then apply core.ClassifyWake without a round trip. The bridge's self-wake
// had no way to tell a notify from a question and interrupted a session for
// either, which the daemon's own waker never does. Found by the pre-release
// review, round four.
const (
	EventMetaKey   = "com.dibs/event"
	MsgTypeMetaKey = "com.dibs/msg_type"
	// PriorityMetaKey lets a legacy inbox watcher distinguish a low-priority FYI.
	PriorityMetaKey = "com.dibs/priority"
	// SerialMetaKey is the serial of the event that changed the inbox, so a
	// subscriber that reconnects can say where it left off (SinceMetaKey on
	// the listen request) and have the gap replayed from the ring. A
	// reconnect used to start at the current serial, and every message that
	// arrived in the gap produced no notification. Found by the pre-release
	// review, round twelve.
	SerialMetaKey = "com.dibs/serial"
	SinceMetaKey  = "com.dibs/since"
	// DigestMetaKey is, on an inbox notification, WHAT ARRIVED: the same digest
	// the daemon's socket route would have written to the session itself.
	//
	// The best channel was carrying the least. This notification goes to a
	// bridge running inside the session it serves, which is the one route that
	// needs no operator configuration, has no argv to leak through, and is
	// accepted rather than held in bypassPermissions mode. It carried a fixed
	// content-free sentence, so the agent was told that something had arrived
	// and had to spend three calls finding out what, while the less reliable
	// route two feet away sent the whole thing.
	//
	// Sent only to a subscriber that said it will deliver wakes itself
	// (SelfWakeMetaKey), because computing it costs a read and nobody else has
	// anywhere to put it. It quotes message bodies, so it goes only to the
	// stream holding that agent's own token.
	DigestMetaKey = "com.dibs/digest"
	// SelfWakeMetaKey is, on a listen request, the bridge saying it can reach
	// the session it runs in and will deliver this agent's wake notices there.
	//
	// A DECLARATION, because the daemon stands down on it. Dibs had two writers
	// on one Claude Code message socket and the operator got two notifications
	// for every message; the fix is one writer, and choosing which one cannot
	// be a guess. This is the side that knows: the bridge either has
	// CLAUDE_CODE_MESSAGING_SOCKET or it does not, and it is the side whose
	// message is accepted rather than held. A bridge that says nothing here
	// gets the old behaviour, which is the daemon writing to the socket itself.
	SelfWakeMetaKey = "com.dibs/self_wake"
	// SessionMetaKey is the harness session the caller is running inside,
	// attached by the stdio bridge to every call. On a listen request it
	// names the session the stream serves: see standingFunc.
	SessionMetaKey = "com.dibs/session"
	// HostMetaKey is WHICH COMPUTER the caller is on, attached by a bridge that
	// joined a daemon on another machine.
	//
	// Read on every transport: a bridge states it, exactly as it states the
	// bearer secret that got it in, and the documented ssh forward delivers a
	// remote bridge's calls over loopback. A loopback caller that states
	// nothing is stamped with the daemon's own id. See core.AgentInfo.HostID
	// and docs/NETWORK.md §2 for why that is a correctness boundary and not
	// yet a security one.
	HostMetaKey = "com.dibs/host"

	// SurfaceMetaKey is WHICH APP the caller runs in, derived by the stdio
	// bridge from its own process ancestry (harnessenv.Detect): "chatgpt-app",
	// "claude-desktop", "codex" for a Codex that is not under the app, or
	// absent when the bridge can name none.
	//
	// Derived and never asserted, for the reason HostMetaKey is: it decides
	// where a wake may go. An agent belongs to the environment it started in and
	// is woken there and nowhere else, so a wake opens the ChatGPT app only for
	// an agent that runs in it, and an agent that could name its own app could
	// talk Dibs into opening one it never ran in. It wins over the `surface` an
	// agent states.
	SurfaceMetaKey = "com.dibs/surface"

	// HostlessMetaKey says the caller is on NO computer, which is a different
	// statement from saying nothing.
	//
	// resolveHostID stamps a loopback caller with this daemon's own identity,
	// and the reason it gives is sound: nothing off this machine reaches
	// loopback, so that much is evidence. A relayed conversation is the thing
	// that makes the premise false. OpenAI's Secure MCP Tunnel runs
	// `dibs mcp-stdio` on somebody's Mac and pipes a ChatGPT conversation into
	// it, so calls from a browser tab arrive on loopback and were stamped as
	// being on the tunnel's machine. Measured: a conversation took an
	// exclusive claim on a checkout it cannot see, on a machine it is not on,
	// and the board reported no overlap.
	//
	// So the bridge says so, when its operator told it to (`dibs mcp-stdio
	// --remote-session`), and this is the word for it. An agent with no host
	// may do everything that is about coordination and nothing that is a
	// statement about somebody's files.
	HostlessMetaKey = "com.dibs/hostless"
	// RepoMetaKey is the caller's checkout as ITS machine sees it: the same
	// four fields resolveLocation derives here (common dir, primary remote,
	// root commits, worktree root), attached by the stdio bridge on every
	// call. Read only for a caller on another machine, where the path names
	// nothing on this filesystem and Git here cannot answer; a local caller's
	// word is not taken because the daemon can derive the truth itself.
	RepoMetaKey = "com.dibs/repo"
)

func resourceUpdated(uri string, subID json.RawMessage, ev core.Event, digest digestFunc) map[string]any {
	params := map[string]any{"uri": uri}
	if uri == "dibs://inbox" {
		msgType, _ := ev.Data["msg_type"].(string)
		meta := map[string]any{EventMetaKey: ev.Type, MsgTypeMetaKey: msgType, SerialMetaKey: ev.Serial}
		if priority, ok := ev.Data["priority"].(string); ok {
			meta[PriorityMetaKey] = priority
		}
		if ev.Type == engine.SocketReadyEvent {
			// Derived readiness has no ledger cursor or durable event kind.
			// Old claiming bridges treat an absent event as a refresh hint.
			meta = map[string]any{"com.dibs/socket_ready": true}
		}
		// WHAT ARRIVED, for the subscriber that is going to announce it.
		//
		// Computed here, on the way out, rather than fetched by the bridge:
		// the two calls that would tell it (inbox, hook_poll) both MARK MAIL
		// DELIVERED, so a bridge that asks and then fails to write to its
		// session has consumed a delivery nobody saw. See
		// engine.WakeDigestFor, which reads and moves nothing.
		if digest != nil {
			meta[DigestRefreshMetaKey] = true
			meta[SocketOfferMetaKey] = true
			meta[SocketBatchMetaKey] = true
			if text := digest(ev); text != "" {
				meta[DigestMetaKey] = text
			}
		}
		params["_meta"] = meta
	}
	return notification("notifications/resources/updated", params, subID)
}

// digestFunc is what a wake notice for this inbox event should say, or "" when
// nothing is owed or the subscriber has nowhere to put it. Nil for every stream
// that did not declare SelfWakeMetaKey, so the read behind it happens only for
// a subscriber that will use the answer.
type digestFunc func(ev core.Event) string

// replayGap hands a resuming subscriber the inbox events it missed, from the
// ring or, past the ring, from the inbox itself. Reports whether the stream
// is still writable.
func (s *Server) replayGap(ctx context.Context, stream sseStream, subID json.RawMessage,
	agentID string, cursor uint64, standing standingFunc, digest digestFunc,
) bool {
	missed, tooOld := s.missedFor(ctx, cursor)
	if tooOld {
		// THE RING IS NOT THE ONLY RECORD. A cursor older than the ring got
		// an empty replay after the acknowledgment, so a question that
		// arrived while the subscriber was away and whose event had since
		// left the ring sat in the inbox with no notice and no signal that
		// one was missed. The inbox says what is still owed; each waiting
		// message after the cursor is replayed as the notice the ring would
		// have carried. Found by the pre-release review, round thirty.
		missed, _ = s.eng.ResyncFor(ctx, agentID, cursor)
	}
	if s.duringReplay != nil {
		s.duringReplay()
	}
	for _, ev := range missed {
		uri := matchedURI(ev, agentID, true, false)
		if uri == "" {
			continue
		}
		// RE-READ BEFORE EACH SEND. The pre-replay check is one instant, and
		// the replay is a loop with I/O in it; an agent that moves to another
		// session, or whose token rotates, part way through catch-up must not
		// be handed the rest as inbox wakes for the session it left. The live
		// pump makes the same check per notification. Found by the pre-release
		// review, round sixty-three.
		if standing != nil {
			live, held := standing()
			if !live {
				return false
			}
			if !held {
				return true // moved away: the rest of the gap is the new session's to hear
			}
		}
		if !stream.send(resourceUpdated(uri, subID, ev, digest)) {
			return false
		}
	}
	return true
}

// missedFor is every event the ring holds after the cursor, for the caller
// to filter. tooOld reports a cursor older than the ring, which the ring
// cannot answer and the inbox can (ResyncFor).
//
// UNCHARGED. This read the ring as the agent, and a read as the agent spends
// its rate budget: the listen that opened the stream had spent the last
// token, the replay got E_RATE_LIMITED, and an error here was an empty gap,
// so the stream proceeded from the present past a pending question. The
// replay is the daemon's own work for a subscriber it already authenticated,
// so it reads the ring the way the daemon does. Found by the pre-release
// review, round thirty-four.
// THROUGH EventsFrom, WHICH DOES NOT CLAMP. EventsSince treats a cursor of
// zero as "from wherever the ring starts", a convenience for a caller that has
// never seen the board. A RESUMING subscriber stating zero means the opposite:
// it has a position, at the beginning, and a ring floor above it means the
// beginning is gone. Read through the clamp, that read succeeded, returned
// whatever the ring still held, and reported no gap, so a question whose event
// had already left the ring was never resynced and the stream carried on from
// the present with nothing to announce it. Asking from cursor+1 gives the same
// exclusive window this always had, and the too-old answer the clamp was
// swallowing. Round sixty-one fixed this in the refill path and reasoned that
// the resume path's zero was the blind caller's; it is not. Found by the
// pre-release review, round seventy-seven.
func (s *Server) missedFor(ctx context.Context, cursor uint64) (evs []core.Event, tooOld bool) {
	res, err := s.eng.EventsFrom(ctx, cursor+1)
	var ce *core.Error
	if errors.As(err, &ce) && ce.Code == "E_CURSOR_TOO_OLD" {
		return nil, true
	}
	if err != nil || res["error"] != nil {
		return nil, false
	}
	evs, _ = res["events"].([]core.Event)
	return evs, false
}

// awayOpenIn accepts only the version whose meaning this daemon knows.
func awayOpenIn(meta map[string]any) int {
	if version, ok := meta[AwayOpenMetaKey].(float64); ok && (version == 1 || version == 2 || version == 3) {
		return int(version)
	}
	return 0
}
