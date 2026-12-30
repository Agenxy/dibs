// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mcp"
)

// selfWakeLine is what this wake says: the digest the daemon computed, or
// NOTHING AT ALL.
//
// THERE IS NO SENTENCE OF THIS ROUTE'S OWN ANY MORE, and that is the point of
// the change rather than a side effect of it. This end used to compose its own
// line, because it was told an event had happened and not what was in it, and
// every version of that line was a placeholder: an imperative to go and look at
// the board, then a sentence saying mail was waiting, then one composed from the
// message type. Three rewordings in three releases, each of them landing in
// front of the daemon's own notice, which carried the whole digest. The
// sentences themselves are not quoted here, at the operator's instruction: they
// asked for them out of this codebase, and a comment reproducing one is still a
// grep hit in a tree that is supposed to be rid of them.
// The operator read the pair off their own screen four times and asked, with
// diminishing patience, what the first one was for. Nothing. It was for the
// fact that this process could not see the mail.
//
// So the daemon sends it: mcp.DigestMetaKey, computed by a read that consumes
// nothing (engine.WakeDigestFor), on a notification this bridge is already
// receiving. No extra call, no cursor moved, no second card.
//
// AN EMPTY ANSWER MEANS SEND NOTHING, and this is the branch to be careful
// about. A notification with no digest comes from a daemon older than the key,
// and that daemon has not stood down: it is writing its own notice to this
// session's socket, so a line from here would be the duplicate all over again
// with no information in it. Silence here is not a lost wake; it is the other
// writer still doing its job. Once that daemon is upgraded it takes over the
// digest and this route carries it.
func selfWakeLine(meta map[string]any) string {
	digest, _ := meta[mcp.DigestMetaKey].(string)
	return digest
}

// watchInboxAndWake keeps this session awake to its own mail.
//
// The daemon decides WHETHER an agent should be woken; it cannot decide how to
// reach a Claude Code session that is idle, because its only route from outside
// is the peer socket the receiver holds in bypassPermissions mode. This closes
// that from the inside: the bridge subscribes to its own agent's inbox over the
// connection it already has, and when the daemon pushes an update it puts the
// notice into the session it is running in, where a self-sent message is
// accepted rather than held.
//
// SEP-2575 is the push channel, which Dibs already serves. Nothing new is on
// the wire and no operator configures anything.
//
// Started once per agent token, and only when this harness published a socket
// to write to.
type inboxWatcher struct {
	mu sync.Mutex
	// streams is one subscription per AGENT this bridge registered, keyed by
	// the agent id the register reply named (or "" when it named none). A
	// bridge serves every agent that registers through it, and the first
	// version held one token: registering a second agent retired the first
	// one's subscription, so only the last registered mailbox kept its
	// self-wake. Found by the pre-release review, round fifty-four.
	streams          map[string]*inboxStream
	native           map[string]*nativeMailboxProof
	connection       string            // advisory identity shared by this bridge's inbox watches
	refreshSupported bool              // once advertised, never fall back to captured text
	offerSupported   bool              // additive; old dormant bridges cannot assert receipt support
	failedOffers     map[string]string // one failed offer per source, consumed by retry
	batchSupported   bool              // atomic reservation of this session's owned mailboxes
	// reconnect is the pause between a stream ending and the next attempt;
	// zero means reconnectAfter. A field, set before start, so a test can
	// shorten it without writing a global under a running goroutine.
	reconnect time.Duration
	// waker is the ONE route to this session's socket, shared by every
	// stream. New mail shares a fixed 200 ms arrival batch; only an actual
	// failed write can arm the shared writer's bounded retry.
	waker      *selfWaker
	burst      *time.Timer
	burstRetry bool // a backoff callback may be brought forward by genuinely new mail
	early      bool // new arrival while a batch is being evaluated
	arrivals   []bridgeWakeArrival
	sending    bool // serialize batch callbacks into the one shared writer
	// cooldown overrides the shared waker's failure retry delay before the
	// first start; a test knob, like reconnect.
	cooldown time.Duration
}

// inboxStream is one agent's subscription: its credential and its cursor.
type inboxStream struct {
	key   string
	token string
	// session is the harness session this stream told the daemon it serves,
	// captured when it opened. The daemon withholds the inbox from a stream
	// whose agent has moved elsewhere, so a stream outliving its session is
	// an open connection that can never wake anybody. See startFor.
	session       string
	cancel        context.CancelFunc
	claim         string // identifies this bridge route across reconnects
	attempted     uint64 // original event already spent its first attempt
	since         uint64 // the serial of the last notification seen: a reconnect resumes from it
	refresh       bool   // daemon advertised non-consuming refresh; carried on upgrade
	source        wakeDigestSource
	connection    string
	released      bool // prevents enqueue after release or surrender
	nativeRefused bool // log a persistent native confirmation refusal once per stream
}

// sharedWaker is the one route to this session's socket, made on first
// use; nil when this harness publishes none.
func (iw *inboxWatcher) sharedWaker() *selfWaker {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	if iw.waker == nil {
		iw.waker = newSelfWaker()
		if iw.waker != nil {
			iw.waker.currentFn = iw.nativeCurrent
			iw.waker.fenceFn = iw.nativeFence
			iw.waker.refreshFn = iw.freshNotice
			iw.waker.offerFn = iw.offerNotice
			iw.waker.retryOfferFn = iw.retryNotice
			iw.waker.surrenderFn = iw.releaseClaims
		}
		if iw.waker != nil && iw.cooldown > 0 {
			iw.waker.cooldown = iw.cooldown
		}
	}
	return iw.waker
}

// tokens lists the credentials the watcher currently subscribes with.
func (iw *inboxWatcher) tokens() []string {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	var out []string
	for _, st := range iw.streams {
		out = append(out, st.token)
	}
	sort.Strings(out)
	return out
}

// sinceOf is the cursor of the stream subscribing with token, or 0.
func (iw *inboxWatcher) sinceOf(token string) uint64 {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	for _, st := range iw.streams {
		if st.token == token {
			return st.since
		}
	}
	return 0
}

// streamOf is the stream subscribing with token, or nil.
func (iw *inboxWatcher) streamOf(token string) *inboxStream {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	for _, st := range iw.streams {
		if st.token == token {
			return st
		}
	}
	return nil
}

// reconnectAfter is the pause between a stream ending and the next attempt.
const reconnectAfter = 2 * time.Second

// listenBody is the subscription request, carrying the serial last seen so a
// reconnect is handed what arrived while the stream was down. The first
// version reconnected blind and every message in the gap woke nobody. Found
// by the pre-release review, round twelve.
func (iw *inboxWatcher) listenBody(st *inboxStream) []byte {
	meta := map[string]any{"com.dibs/token": st.token}
	// The session this stream serves, so the daemon withholds the inbox
	// while the agent is in another one: a bridge left behind by an
	// identity that moved to a second session kept waking the first.
	// Found by the pre-release review, round fifty-nine.
	// THE ONE CAPTURED WHEN THE STREAM OPENED, so a reconnect re-states what
	// this stream was created to serve. Re-reading it here would let a stream
	// quietly change which session it claims without the watcher deciding to
	// replace it.
	if st.session != "" {
		meta[mcp.SessionMetaKey] = st.session
	}
	// I WILL DELIVER THIS AGENT'S WAKES, so the daemon must not also write to
	// the socket I am about to write to.
	//
	// Stated only when the harness actually gave this process a socket, which
	// is the reason the declaration lives on this side: the bridge knows, and
	// the daemon can only guess from a sidecar file. On this claim the daemon
	// stands down for as long as this stream is open, and in exchange every
	// inbox notification on it carries the digest (mcp.DigestMetaKey) rather
	// than leaving this end to compose a sentence about a message it has not
	// been told the contents of.
	//
	// Re-stated on every reconnect, like the session and the cursor: the claim
	// lasts exactly as long as the stream, so a bridge that dies hands the
	// socket route back with nothing to clean up.
	// A surrendered bridge releases its named claims at the failure event and
	// closes every subscription; reconnect never reclaims the route. A later
	// completed verified native call may requalify an unknown-evidence surrender.
	if iw.sharedWaker().serves(st.session) {
		meta[mcp.SelfWakeMetaKey] = true
		meta[mcp.SelfWakeClaimMetaKey] = st.claim
		if st.source.native != nil {
			meta[mcp.NativeMailboxMetaKey] = st.source.native.logical
		}
		if st.connection != "" {
			meta[mcp.InboxWatchConnectionMetaKey] = st.connection
		}
	}
	iw.mu.Lock()
	// A recovered route may never have watched mail for this seat. An
	// explicit zero asks for the retained inbox even after the event ring
	// rolls over. Exact socket receipts still fence items already shown.
	if st.since > 0 || st.source.native != nil && st.source.native.saved != nil {
		meta[mcp.SinceMetaKey] = st.since
	}
	iw.mu.Unlock()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "dibs-selfwake", "method": "subscriptions/listen",
		"params": map[string]any{
			"_meta":         meta,
			"notifications": map[string]any{"resourceSubscriptions": []string{"dibs://inbox"}},
		},
	})
	return body
}

// alreadySeen reports whether a notification's serial is at or behind the
// stream's cursor: a notice for it has landed, or its event moved nothing
// worth one.
func (iw *inboxWatcher) alreadySeen(st *inboxStream, meta map[string]any) bool {
	v, ok := meta[mcp.SerialMetaKey].(float64)
	if !ok || v <= 0 {
		return false
	}
	iw.mu.Lock()
	defer iw.mu.Unlock()
	return uint64(v) <= st.since
}

func (iw *inboxWatcher) noteSerial(st *inboxStream, meta map[string]any) {
	v, ok := meta[mcp.SerialMetaKey].(float64)
	if !ok || v <= 0 {
		return
	}
	iw.mu.Lock()
	if uint64(v) > st.since {
		st.since = uint64(v)
	}
	iw.mu.Unlock()
	recordWakeCursor(st.key, uint64(v)) // for the in-place upgrade's handoff
}

// start subscribes for one credential under the unnamed key: the one-agent
// bridge, and the tests written for it. See startFor.
func (iw *inboxWatcher) start(ctx context.Context, client *http.Client, url, secret, token string) {
	iw.startFor(ctx, client, url, secret, "", token, 0)
}

// startFor subscribes for the agent under key with token, seeding a cursor
// when the stream is new and seed is not zero.
//
// ONE STREAM PER AGENT, ONE CREDENTIAL PER STREAM. A reattach ROTATES the
// token, so after the next reconnect a stream holding the old one failed
// authentication with a revoked credential, quietly, forever (round three):
// a new token for the same key retires that key's stream and keeps its
// cursor. A new KEY is another agent registering through this bridge, and
// its stream stands beside the others rather than replacing them (round
// fifty-four).
func (iw *inboxWatcher) startFor(
	ctx context.Context, client *http.Client, url, secret, key, token string, seed uint64,
) {
	if token == "" {
		return
	}
	waker := iw.sharedWaker()
	session := streamSession()
	if !waker.serves(session) {
		iw.dropUnserved(waker, key, session)
		return // no proof that this socket belongs to the session we serve
	}
	iw.mu.Lock()
	defer iw.mu.Unlock()
	source := wakeDigestSource{
		key: key, token: token, session: session, client: client, url: url, secret: secret,
		worker: ctx, native: iw.native[token],
	}
	iw.startForLocked(source, seed, waker)
}

func (iw *inboxWatcher) startForLocked(source wakeDigestSource, seed uint64, waker *selfWaker) {
	key, token, session := source.key, source.token, source.session
	if iw.streams == nil {
		iw.streams = map[string]*inboxStream{}
	}
	// AND THE SESSION IT SERVES, not the token alone. A same-nonce register
	// can move a live agent to another thread WITHOUT rotating its token, and
	// this kept the existing subscription on that match: the stream went on
	// naming the thread the agent had left, the daemon rightly withheld its
	// inbox from a stream whose agent is elsewhere, and the connection stayed
	// open forever waking nobody. The bridge's own answer to "which session do
	// I serve" is the thing that changed, so it is the thing to compare.
	// Found by the pre-release review, round sixty-eight.
	prev := iw.streams[key]
	if prev != nil && prev.token == token && prev.session == session && prev.source.native == source.native {
		return
	}
	if iw.connection == "" {
		iw.connection = rand.Text()
	}
	sub, cancel := context.WithCancel(source.worker)
	st := &inboxStream{
		key: key, token: token, session: session, cancel: cancel, since: seed, claim: rand.Text(),
		connection: iw.connection,
		source:     source,
	}
	if prev != nil {
		prev.cancel()
		st.inheritWakeCursor(prev)
	}
	iw.streams[key] = st
	recordWakeStream(key, token, st.since) // for the in-place upgrade's handoff
	if st.source.native != nil {
		recordNativeWakeStream(key, st.source.native)
	}
	go iw.run(sub, source.client, source.url, source.secret, st, waker)
}

func (st *inboxStream) inheritWakeCursor(prev *inboxStream) {
	st.refresh = prev.refresh
	if st.source.native != nil && st.source.native.saved != nil && prev.source.native == nil {
		return // the old route could not see this mailbox's mail
	}
	// Registration seeds a stream, but says nothing about notifications
	// the stream already had a chance to present.
	if prev.since > 0 {
		st.since = prev.since
	}
	if prev.session == st.session {
		st.attempted = prev.attempted
	}
}

// dropUnserved ends the stream of a session this bridge can't prove it serves.
// A surrender for unknown identity keeps the qualified cursor, for a later
// completed native call.
func (iw *inboxWatcher) dropUnserved(waker *selfWaker, key, session string) {
	if waker.unknownSuspended(session) {
		return
	}
	iw.mu.Lock()
	defer iw.mu.Unlock()
	if prev := iw.streams[key]; prev != nil {
		prev.cancel()
		delete(iw.streams, key)
	}
}

func (iw *inboxWatcher) run(
	ctx context.Context, client *http.Client, url, secret string, st *inboxStream, waker *selfWaker,
) {
	pause := iw.reconnect
	if pause == 0 {
		pause = reconnectAfter
	}
	for {
		if ctx.Err() != nil || !waker.canReach() {
			return
		}
		iw.stream(ctx, client, url, secret, st, waker)
		// The daemon closes this stream when it goes away. Reconnecting is the
		// whole point of a wake path: an agent whose subscription died quietly
		// is an agent that stops being reachable and never learns it did.
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

func (iw *inboxWatcher) stream(
	ctx context.Context, client *http.Client, url, secret string, st *inboxStream, waker *selfWaker,
) {
	if !st.confirmNativeRoute() {
		return
	}
	ctx = fenceBackgroundCredential(ctx, st.token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(iw.listenBody(st)))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", secret)
	if st.source.native != nil {
		req.Header.Set(mcp.NativeMailboxHeader, st.source.native.physical)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if !isEventStream(resp) {
		return // refused: see relayRefusal, and there is nobody here to relay to
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
	for sc.Scan() {
		data, found := bytes.CutPrefix(bytes.TrimRight(sc.Bytes(), "\r"), []byte("data: "))
		if !found {
			continue
		}
		var msg streamFrame
		if json.Unmarshal(bytes.TrimSpace(data), &msg) != nil {
			continue
		}
		if !iw.onFrame(st, msg, waker) {
			return
		}
	}
}

// streamFrame is one notification off the inbox stream: what happened, and the
// _meta that says what it was.
type streamFrame struct {
	Method string `json:"method"`
	Params struct {
		Meta map[string]any `json:"_meta"`
	} `json:"params"`
}

// onFrame decides what one notification means, and reports whether the stream
// should stay open.
//
// Split out of the read loop for the reason the loop's own comment already
// gives about watchOnRegister: that loop sits at the complexity the linter
// allows, and a wake path is not the thing to spend the last of it on. Keeping
// the DECISION in a function of its own also makes it testable without a
// server, which the loop around it is not.
func (iw *inboxWatcher) onFrame(st *inboxStream, msg streamFrame, waker *selfWaker) bool {
	_ = iw.nativeCurrent() // prune positive revocations; unknown still queues the original arrival
	iw.mu.Lock()
	current := !st.released && iw.streams[st.key] == st
	iw.mu.Unlock()
	if !current {
		return false
	}
	// The acknowledgement is not mail. Only an actual resource update means
	// something arrived for this agent, and only some of that is worth a
	// notice.
	if msg.Method == "notifications/subscriptions/acknowledged" {
		// The cursor to reconnect with, before any mail has moved: a stream
		// that dropped on an empty inbox used to reconnect blind and the
		// question that arrived in between woke nobody.
		iw.noteSerial(st, msg.Params.Meta)
		return true
	}
	if msg.Method != "notifications/resources/updated" {
		return true
	}
	// ONCE PER SERIAL. A resumed subscription is handed the gap twice, by the
	// daemon's filtered replay and by the channel it subscribes on from the
	// same cursor, and the second copy of a notice already delivered queued
	// another wake at the cooldown, whether or not the agent had read the mail
	// by then. Found by the pre-release review, round twenty-seven.
	if iw.alreadySeen(st, msg.Params.Meta) {
		return true
	}
	if !worthAWake(msg.Params.Meta) {
		iw.noteSerial(st, msg.Params.Meta)
		return true
	}
	// Surrender already released the named claim. Close any other stream
	// racing with that event instead of letting it write through this bridge.
	if !waker.serves(st.session) {
		slog.Debug("dropping the inbox stream so the daemon learns this bridge " +
			"no longer delivers its own wakes")
		return false
	}
	line := selfWakeLine(msg.Params.Meta)
	if offers, _ := msg.Params.Meta[mcp.SocketOfferMetaKey].(bool); offers {
		iw.mu.Lock()
		iw.offerSupported = true
		iw.mu.Unlock()
	}
	if batch, _ := msg.Params.Meta[mcp.SocketBatchMetaKey].(bool); batch {
		iw.mu.Lock()
		iw.batchSupported = true
		iw.mu.Unlock()
	}
	refresh, _ := msg.Params.Meta[mcp.DigestRefreshMetaKey].(bool)
	if refresh {
		iw.markRefresh(st.key)
	}
	if line == "" && !refresh {
		// NOTHING TO SAY, so nothing is said. A daemon that sent no digest is a
		// daemon still writing to this session's socket itself; see
		// selfWakeLine. The cursor moves, because this notification has been
		// dealt with and re-reading it on a reconnect would not produce a
		// digest either.
		iw.noteSerial(st, msg.Params.Meta)
		return true
	}
	// THE CURSOR MOVES WHEN THE NOTICE LANDS. Advancing it first consumed the
	// notification of a wake that failed: the reconnect excluded the event and
	// nothing retried, so a socket that came back found an agent asleep on
	// stored mail. Found by the pre-release review, round eighteen.
	if !iw.firstAttempt(st, msg.Params.Meta) {
		return true
	}
	iw.queueWake(st, msg.Params.Meta, line, waker)
	return waker.canReach()
}

// watchOnRegister returns the reply hook that starts the local wake watcher.
//
// A REGISTER REPLY IS THE ONLY THING THAT CARRIES A TOKEN, and the token is what
// lets this bridge subscribe to its own agent's mail. Split out of the read loop
// rather than written inline there: that loop is already at the complexity the
// linter allows, and a wake path is not the thing to spend the last of it on.
// worthAWake applies the daemon's own rule to the event the notification
// names. Every inbox change used to put a notice into the session, a notify
// included, which the daemon's waker never does for its own routes. A
// notification that names no event comes from a daemon older than the field,
// and wakes as before. Found by the pre-release review, round four.
func worthAWake(meta map[string]any) bool {
	if offers, _ := meta[mcp.SocketOfferMetaKey].(bool); offers {
		// The engine's write-time decision includes answers, flagged reviews
		// and announcements. Reclassifying those from event metadata here would
		// silently undo it. Empty offers cost no socket or model turn.
		return true
	}
	evType, ok := meta[mcp.EventMetaKey].(string)
	if !ok {
		return true
	}
	msgType, _ := meta[mcp.MsgTypeMetaKey].(string)
	priority, _ := meta[mcp.PriorityMetaKey].(string)
	return core.ClassifyWake(evType, &core.Message{Type: msgType, RequestPriority: priority}, false) != core.WakePassive
}

func watchOnRegister(
	ctx context.Context, w *inboxWatcher, client *http.Client, url, secret string,
) func(sent, reply []byte) {
	return func(sent, reply []byte) {
		// register AND resume: both mint the credential the watcher subscribes
		// with. Handling only the first left a bridge that began with resume
		// never watching, and one that resumed later subscribing with a token
		// the resume had just revoked. Found by the pre-release review, round
		// four.
		if n := toolNameOf(sent); n != "register" && n != "resume" {
			return
		}
		if tok := agentTokenIn(reply); tok != "" {
			// KEYED BY THE AGENT the reply names, so a second agent
			// registering through this bridge gets a stream beside the first
			// one's rather than in its place, and a rotation replaces only its
			// own. The reply's serial seeds a NEW stream's cursor; an
			// established one keeps its own (round twenty-one).
			w.startFor(ctx, client, url, secret, agentIDIn(reply), tok, agentSerialIn(reply))
		}
	}
}
