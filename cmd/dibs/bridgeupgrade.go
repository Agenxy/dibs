// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
)

// The bridge replaces itself when its binary changes, without the harness
// noticing.
//
// A stdio bridge is spawned once per session and held for the session's
// lifetime, so installing a new `dibs` does nothing to the one already running:
// an agent keeps talking to the build it started with, for as long as the
// session lasts, which for the agents this product exists for is days. Every
// fix to the bridge was therefore gated on the operator restarting every
// harness on the machine, which is exactly the ceremony R12 refuses to charge
// for a daemon upgrade and has no better claim to here.
//
// It was not theoretical. The repair that attaches an agent to its harness
// session rides in the bridge, so the agent whose mail was going undelivered
// would have kept not receiving it until its session ended.
//
// Re-exec is the whole mechanism, and it works because of what exec does NOT
// touch: the process keeps its pid and its file descriptors, so stdin and
// stdout stay the same pipes the harness is holding. From the harness's side
// nothing happened at all.
//
// Three things have to be true first, and each is a way to lose a request:
//
//   - No line may be part-read. Buffered stdin lives in this process's memory,
//     not in the pipe, so exec would discard it. Bytes still in the kernel's
//     pipe buffer are safe, which is why the check is on OUR buffer alone.
//   - No request may be in flight. The check runs after a reply is written and
//     before the next line is read, which is the only quiescent point there is.
//   - Nothing this process is holding may be silently dropped. The handshake
//     identity and any open subscription are carried across in the environment
//     and re-established, because a subscription that ends quietly is a harness
//     that simply stops hearing, with nothing to notice.

// bridgeStateEnv carries what the next image must not lose.
const bridgeStateEnv = "DIBS_BRIDGE_STATE"

// bridgeState is everything an exec would otherwise discard.
//
// Listens are the caller's OWN listen requests, verbatim. Re-issuing those is
// the same rule followStream already follows across a daemon restart (R12):
// whatever the harness subscribed to is what it gets again, decided by the
// harness rather than reconstructed here.
type bridgeState struct {
	// Only discovery, never a deferred tool call. An exec during an outage
	// must not discard the recovery worker or start forwarding offline writes.
	BootstrapOpening string         `json:"bootstrap_opening,omitempty"`
	ClientInfo       map[string]any `json:"client_info,omitempty"`
	WantsUI          bool           `json:"wants_ui,omitempty"`
	Listens          []string       `json:"listens,omitempty"`
	// Shipments is every tree the old image was shipping an index for, with
	// the credential it shipped under. Not carried, an upgraded bridge
	// shipped nothing until the agent happened to register, resume or move,
	// and a daemon restarted meanwhile held no index for its tree. Round
	// twenty-six of the pre-release review.
	Shipments []shipHandoff `json:"shipments,omitempty"`
	// WakeToken is the agent token the self-wake watcher subscribes with.
	// The handoff carried the caller's subscriptions and not this one, so an
	// upgraded bridge answered every call and never woke its session again
	// until the agent happened to register or resume. Found by the
	// pre-release review, round eleven.
	WakeToken string `json:"wake_token,omitempty"`
	// WakeSince is the serial the watcher last saw, so the replacement
	// subscribes with a cursor: an upgrade used to start it at the present
	// and mail that arrived in the gap woke nobody. Found by the pre-release
	// review, round fourteen.
	WakeSince uint64 `json:"wake_since,omitempty"`
	// WakePending carries a failed delivery awaiting its one retry, or a
	// legacy successful-delivery deferral from an older image. Historically,
	// a replacement lost that timer. The timer dies with the old process and the
	// cursor had already passed the event, so the next image put nothing
	// into the session and the reconnect replayed nothing: outstanding mail
	// unnoticed for as long as nothing else arrived. The next image delivers
	// the owed notice. Found by the pre-release review, round twenty-two.
	WakePending bool `json:"wake_pending,omitempty"`
	// WakeNotice is the compatibility copy for a daemon predating refresh.
	// New images refresh it using the streams' carried Refresh capability;
	// an acknowledged message must not reappear from an upgrade handoff.
	WakeNotice string `json:"wake_notice,omitempty"`
	// ToolsHash is the previous binary's catalog fingerprint. The next image
	// uses it to announce changes; that notification cannot prove host uptake.
	ToolsHash string `json:"tools_hash,omitempty"`
	// Separate from ToolsHash: legacy images carried their binary fingerprint,
	// which does not prove that the harness ever requested that image's tools.
	ServedToolsHash     string `json:"served_tools_hash,omitempty"`
	ServedToolsRevision uint64 `json:"served_tools_revision,omitempty"`
	// WakeStreams is every agent this bridge watches for, with its
	// credential and cursor: a bridge serves every agent that registers
	// through it, and the single WakeToken above carried one. Found by the
	// pre-release review, round fifty-four.
	WakeStreams []wakeHandoff `json:"wake_streams,omitempty"`
	// Thread is the harness thread this bridge serves, as the harness named
	// it on its tool calls; the restored self-wake streams say they serve
	// it before the next call names it again. Found by the pre-release
	// review, round sixty.
	Thread string `json:"thread,omitempty"`
}

// wakeHandoff is one watched agent in the handoff.
type wakeHandoff struct {
	Key     string                `json:"key"`
	Token   string                `json:"token,omitempty"`
	Custody string                `json:"custody,omitempty"`
	Since   uint64                `json:"since,omitempty"`
	Refresh bool                  `json:"refresh,omitempty"`
	Native  *nativeMailboxHandoff `json:"native_mailbox,omitempty"`
}

// liveWake is the token the self-wake watcher currently holds, for the
// handoff; the watcher itself is local to the serving loop.
var liveWake struct {
	mu      sync.Mutex
	streams map[string]*wakeHandoff // by key: see inboxWatcher.streams
	pending bool
	// notice is the text of the deferred notice, kept because it is the only
	// copy: it came from the daemon on a notification whose serial the cursor
	// has passed. See bridgeState.WakeNotice.
	notice string
}

func recordWakePending(pending bool, notice string) {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	liveWake.pending = pending
	if pending {
		liveWake.notice = notice
		return
	}
	liveWake.notice = ""
}

func currentWakePending() (bool, string) {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	return liveWake.pending, liveWake.notice
}

// recordWakeStream records the credential and cursor the watcher holds for
// one agent, replacing what it held for that key.
func recordWakeStream(key, token string, since uint64) {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	if liveWake.streams == nil {
		liveWake.streams = map[string]*wakeHandoff{}
	}
	refresh := false
	if previous := liveWake.streams[key]; previous != nil {
		refresh = previous.Refresh
	}
	liveWake.streams[key] = &wakeHandoff{Key: key, Token: token, Since: since, Refresh: refresh}
}

func recordWakeCursor(key string, since uint64) {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	if st := liveWake.streams[key]; st != nil && since > st.Since {
		st.Since = since
	}
}

// currentWakeStreams is every watched agent, in key order.
func currentWakeStreams() []wakeHandoff {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	out := make([]wakeHandoff, 0, len(liveWake.streams))
	for _, st := range liveWake.streams {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// resetWakeStreams forgets every watched agent (tests).
func resetWakeStreams() {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	liveWake.streams = nil
}

// selfIdentity is how this process recognises that its own binary changed.
//
// Size and modification time, not a hash: the file is read by the OS on exec
// and hashing it on every request would be real work for a question that only
// needs to be approximately right. A wrong answer costs one unnecessary re-exec,
// which is invisible.
type selfIdentity struct {
	path string
	size int64
	mod  time.Time
}

func currentSelf() (selfIdentity, bool) {
	path, err := os.Executable()
	if err != nil {
		return selfIdentity{}, false
	}
	st, err := os.Stat(path)
	if err != nil {
		// `task install` removes before it copies, so a stat can legitimately
		// land in the gap. Not an error: the next request looks again.
		return selfIdentity{}, false
	}
	return selfIdentity{path: path, size: st.Size(), mod: st.ModTime()}, true
}

func (a selfIdentity) differs(b selfIdentity) bool {
	return a.path != b.path || a.size != b.size || !a.mod.Equal(b.mod)
}

// deliverOwedNotice puts into the session the notice the old image owed
// before replacement. This includes an older image's cooldown deferral;
// successful writes no longer arm timers. The cursor may have passed the
// event. THROUGH THE WATCHER'S WAKER: a waker of its own here stood beside
// the one the restored streams write through, and a notification arriving
// during the restore put two interruptions into the session at once. Found
// by the pre-release review, round fifty-nine.
func deliverOwedNotice(w *inboxWatcher, notice string) {
	if notice == "" {
		// NOTHING TO SAY, so nothing is said, and this is the branch a
		// downgrade lands on: a state written by an image that carried only
		// the bool. The mail is still in the inbox and the next arrival
		// describes it; a placeholder here would be the thing four releases
		// were spent removing.
		return
	}
	var wk *selfWaker
	if w != nil {
		wk = w.sharedWaker()
	} else {
		wk = newSelfWaker()
	}
	if wk == nil {
		return
	}
	if err := wk.wake(notice); err != nil {
		slog.Debug("could not deliver the notice the old image owed", "err", err)
	}
}

// carriedState is what a previous image handed us, if this process is a re-exec.
func carriedState() (bridgeState, bool) {
	raw := os.Getenv(bridgeStateEnv)
	if raw == "" {
		return bridgeState{}, false
	}
	var s bridgeState
	if json.Unmarshal([]byte(raw), &s) != nil {
		return bridgeState{}, false
	}
	return s, true
}

// carryEnv returns this process's environment with the state to hand forward.
func carryEnv(s bridgeState) ([]string, error) {
	blob, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	out := []string{fmt.Sprintf("%s=%s", bridgeStateEnv, blob)}
	for _, kv := range os.Environ() {
		if len(kv) > len(bridgeStateEnv) && kv[:len(bridgeStateEnv)+1] == bridgeStateEnv+"=" {
			continue // replaced above
		}
		out = append(out, kv)
	}
	return out, nil
}

// liveListens records every subscription this process is holding, so an exec
// can hand them on. Guarded because streams are started from the read loop and
// read here at the moment of the exec.
var liveListens struct {
	mu sync.Mutex
	by map[string]string // keyed by the request itself: re-issuing one twice is not a second subscription
}

// noteListen remembers a subscription the harness asked for.
func noteListen(line []byte) {
	liveListens.mu.Lock()
	defer liveListens.mu.Unlock()
	if liveListens.by == nil {
		liveListens.by = map[string]string{}
	}
	liveListens.by[string(line)] = string(line)
}

// openListens is what the next image must re-issue.
func openListens() []string {
	liveListens.mu.Lock()
	defer liveListens.mu.Unlock()
	out := make([]string, 0, len(liveListens.by))
	for _, v := range liveListens.by {
		out = append(out, v)
	}
	// Deterministic, so an exec loop cannot depend on map order for anything.
	sort.Strings(out)
	return out
}

// restoreCarried re-establishes whatever a previous image was holding.
//
// The handshake is restored rather than re-negotiated: MCP introduces the
// client once, on a connection this process inherited mid-flight, so there is
// no second handshake coming and without this the agent would land on the board
// anonymous after an upgrade.
//
// Subscriptions are re-issued as the caller's own request, never reconstructed
// (R12), which is the same thing followStream does across a daemon restart.
//
// sockets is [wake] sockets as THIS image read it. The self-wake watcher and
// the notice the old image owed are the bridge's half of that switch, and the
// restore used to re-arm both with no look at it: an operator who turned the
// route off and then upgraded a running bridge got a replacement that kept
// waking its session. The setting is read at start, and an in-place upgrade
// is a start. Found by the pre-release review, round twenty-eight.
func restoreCarried(ctx context.Context, client *http.Client, url, secret string,
	out *syncWriter, streams *sync.WaitGroup, w *inboxWatcher, sockets bool, timing shipTiming,
	bootstrap ...*bridgeBootstrap,
) {
	s, ok := carriedState()
	if !ok {
		return
	}
	lastClientInfo, lastWantsUI = s.ClientInfo, s.WantsUI
	restoreCatalog(s.ServedToolsHash, s.ServedToolsRevision)
	announceToolsChanged(out, s.ToolsHash)
	saved := s.restoreManagedHandoffs(bootstrap)
	restoreShipments(ctx, client, url, secret, s.Shipments, timing)
	if s.Thread != "" {
		noteThread(s.Thread)
	}
	if !sockets {
		if s.WakeToken != "" || len(s.WakeStreams) > 0 || s.WakePending {
			slog.Debug("[wake] sockets = false: the self-wake the old image held is not restored",
				"owed", s.WakePending)
		}
		s.WakeToken, s.WakeStreams, s.WakePending, s.WakeNotice = "", nil, false, ""
	}
	if w != nil {
		s.restoreWakeStreams(ctx, client, url, secret, w, saved, bootstrap)
	}
	if sockets && len(bootstrap) != 0 && bootstrap[0] != nil {
		bootstrap[0].recoverSavedWake = true
		bootstrap[0].recoverSavedNativeWake(nil)
	}
	if s.WakePending {
		deliverOwedNotice(w, s.WakeNotice)
	}
	for _, listen := range s.Listens {
		line := []byte(listen)
		noteListen(line)
		streams.Add(1)
		go func() {
			defer streams.Done()
			followStream(ctx, client, url, secret, line, out)
		}()
	}
}

func (s bridgeState) restoreWakeStreams(ctx context.Context, client *http.Client, url, secret string,
	w *inboxWatcher, saved bridgeCredential, bootstrap []*bridgeBootstrap,
) {
	watched := s.WakeStreams
	if len(watched) == 0 && s.WakeToken != "" {
		watched = []wakeHandoff{{Token: s.WakeToken, Since: s.WakeSince}}
	}
	for _, st := range watched {
		if st.Token == "" {
			continue
		}
		if st.Native == nil && st.Key == saved.Agent && sameBridgeCredential(st.Token, saved.Token) {
			continue // saved custody needs a freshly confirmed native route
		}
		if !w.restoreNativeMailbox(bootstrap, client, st) && st.Native != nil && st.Native.Saved {
			continue
		}
		w.startFor(ctx, client, url, secret, st.Key, st.Token, st.Since)
		if st.Refresh {
			w.markRefresh(st.Key)
		}
	}
}

// toolsChangedNote is the JSON-RPC notification MCP defines for a server whose
// tool list changed under a connected client.
var toolsChangedNote = []byte(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)

// announceToolsChanged tells the harness its cached tool list is stale, after
// an in-place upgrade whose tools differ from the image it replaced. An image
// too old to carry a fingerprint counts as different: one refresh is cheap,
// and a session that never learns a new argument is not.
func announceToolsChanged(out *syncWriter, previous string) {
	if previous == mcp.ToolsFingerprint() {
		return
	}
	out.line(toolsChangedNote)
	slog.Info("told the harness the tool list changed with this upgrade",
		"was", previous, "now", mcp.ToolsFingerprint())
}

func (s *bridgeState) removeManagedTokens(refs map[string]string) {
	if len(refs) == 0 {
		return
	}
	if refs[fmtNonceDigest(s.WakeToken)] != "" {
		s.WakeToken = ""
	}
	for i := range s.WakeStreams {
		if ref := refs[fmtNonceDigest(s.WakeStreams[i].Token)]; ref != "" {
			s.WakeStreams[i].Custody, s.WakeStreams[i].Token = ref, ""
		}
	}
	for i := range s.Shipments {
		if ref := refs[fmtNonceDigest(s.Shipments[i].Token)]; ref != "" {
			s.Shipments[i].Custody, s.Shipments[i].Token = ref, ""
		}
	}
}

func (s *bridgeState) restoreManagedTokens(ref, token string) {
	if ref == "" || token == "" {
		return
	}
	for i := range s.WakeStreams {
		if s.WakeStreams[i].Custody == ref {
			s.WakeStreams[i].Token = token
		}
	}
	for i := range s.Shipments {
		if s.Shipments[i].Custody == ref {
			s.Shipments[i].Token = token
		}
	}
}

func (s *bridgeState) restoreManagedHandoffs(bootstrap []*bridgeBootstrap) bridgeCredential {
	if len(bootstrap) == 0 || bootstrap[0] == nil {
		return bridgeCredential{}
	}
	ref, record, route := bootstrap[0].savedManagedCredential(nativeClaudeCredentialScope())
	s.restoreManagedTokens(ref, record.Token)
	bootstrap[0].rememberManagedHandoff(ref, record.Token, route)
	if route.profile.joined || route.profile.kind != localtransport.Local {
		return bridgeCredential{}
	}
	return record
}
