// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
)

// mcpStdio is a stdio↔HTTP bridge for the Dibs MCP server. A harness that
// only speaks stdio MCP (or a plugin that must not hardcode the local secret)
// launches `dibs mcp-stdio`; it reads the secret from disk locally and
// forwards each newline-delimited JSON-RPC request to the loopback daemon's
// /mcp, writing responses back.
//
// Most of MCP here is request/response, and for those a line proxy is exactly
// right. `subscriptions/listen` (SEP-2575) is not: it is one request whose
// response is a long-lived SSE stream of notifications. This comment used to
// say a line proxy sufficed "with no server-initiated messages", which was true
// when it was written and stopped being true when listen landed. Nothing
// failed loudly. The request went out, ReadAll sat on an endless body, the
// 75-second client timeout eventually killed it, and every harness on the
// plugin path silently had no push at all: it polled, while a client
// configured over direct HTTP got notifications. A capability that exists on
// one transport and quietly not the other is the worst of both.
//
// So listen is streamed instead, on its own goroutine, and stdout is
// serialised because notifications now interleave with ordinary replies.
func mcpStdio(args []string) error {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			fmt.Println("usage: dibs mcp-stdio")
			fmt.Print(bridgeHelp)
			return nil
		}
	}
	if file, guest, err := guestBridgeArg(args); guest || err != nil {
		if err != nil {
			return err
		}
		return runGuestBridge(file)
	}
	if err := parseBridgeArgs(args); err != nil {
		return err
	}
	if err := bridgePreflight(); err != nil {
		return err
	}
	if os.Getenv(bridgeStateEnv) != "" {
		// An upgraded image will compare its local catalog in restoreCarried.
		// Keep this temporary work ahead of the ancestry/start workers, as
		// package initialization did, rather than overlapping their heaps.
		_ = mcp.ToolsFingerprint()
	}
	return runBridge(args)
}

// bridgePreflight answers "is there a board to talk to" before anything is
// sent, because everything the bridge sends carries this board's local secret.
//
// Separated so mcpStdio stays inside the complexity budget, and because these
// are the two questions with the same answer: if either fails, no request
// should leave this process.
func bridgePreflight() error {
	// A dibs.toml the daemon will not start on is a reason to stop here rather
	// than guess an endpoint and send the credential to whatever answers.
	return checkConfigReadable()
}

func runBridge(_ []string) error {
	managed := os.Getenv(managedBridgeEnv) == "1"
	// A PREFLIGHT AND A PLACEHOLDER, not the credential this bridge sends.
	//
	// Reading it here answers "is there a board at all" while there is still a
	// terminal to say it to. The value then only ever marks a request as one
	// that authenticates: `refreshLocalSecret` in trust.go replaces it with
	// what is on disk on every round trip, which is what stops a board reset
	// from 401ing a session for the rest of its life. Do not read it into
	// anything that outlives a request; the daemon is the only thing that
	// knows whether a secret is still current, and it finds out per call.
	secret, err := coordinationCredential()
	if err != nil {
		return fmt.Errorf("no usable coordination credential: %w", err)
	}
	route, err := newBridgeRoute()
	if err != nil {
		return err
	}
	url := route.origin + "/mcp"
	client := bridgeDaemonClient(route, 75*time.Second)
	// No timeout: this one is meant to stay open. A deadline here is a stream
	// that dies on the hour with nothing to say about why.
	//
	// Built through daemonClient so it carries the same trusted certificates as
	// every other request. A bare client here verified against the system roots
	// alone, so against a remote daemon with a self-signed certificate the
	// ordinary calls succeeded and the push stream silently did not: the agent
	// would poll forever and nothing would say why.
	streamClient := bridgeDaemonClient(route, 0)
	out := &syncWriter{w: bufio.NewWriter(os.Stdout)}
	defer out.flush()
	primeBridgeStart() // off the first request; see bridgeStartBudget
	decideClaudeChannel()
	bindChannelOut(out)
	var streams sync.WaitGroup
	// Streams outlive individual requests, and must not outlive the SESSION.
	//
	// followStream re-issues the caller's listen every time the stream ends,
	// which is what keeps a subscription alive across a daemon restart and,
	// without a way to stop it, also keeps it alive across the harness going
	// away: `defer streams.Wait()` then waits on a goroutine that reconnects
	// forever, so a bridge with an open subscription never exits on EOF. Found
	// by closing stdin on a bridge that had one, which hung.
	// One shutdown path, with three ways in, so no single one has to be
	// airtight: stdin reaching EOF, the harness process exiting, or a signal.
	ctx, endSession := context.WithCancel(context.Background())
	defer endSession()
	primeBridgeAncestry(ctx)
	stampMissing := make(chan struct{}, 1)
	streams.Add(1)
	go func() {
		defer streams.Done()
		deliverBridgeStart(ctx, client, url, secret, stampMissing)
	}()
	// Bounded, deliberately. `streams.Wait()` alone made the guarantee "this
	// process exits IF its goroutines cooperate", and a bridge that fails to
	// exit is one orphan per session holding a stream open against the daemon
	// forever. The guarantee has to be that it exits.
	defer func() {
		endSession()
		waitBounded(&streams, 3*time.Second)
	}()

	// A harness that dies while a sibling still holds the pipe's write end
	// leaves stdin open forever, so EOF cannot be the only signal. The kernel
	// is the one party that always knows.
	//
	// These paths EXIT rather than unwind, and that is the correction that
	// makes the guarantee real. Cancelling a context does not interrupt a
	// blocking read on stdin: the loop below is parked in that read and will
	// never look at ctx again, so a polite shutdown is one the process never
	// performs. Measured, with a sibling holding the write end: the bridge
	// outlived a SIGKILLed harness indefinitely with its context already
	// cancelled.
	//
	// Exiting is also simply correct here. Both paths mean the session is over:
	// the harness is gone, or something is stopping this process on purpose.
	// Nothing in flight is worth finishing for a client that is not there, so
	// the only thing owed is the flush.
	// A CHANNEL, not signal.NotifyContext.
	//
	// NotifyContext's stop function CANCELS the context it returned, and a
	// deferred stop runs before the deferred endSession above it, so every
	// ordinary shutdown cancelled the signal context first. The watcher below
	// woke on that, could not tell it from a real SIGTERM, and took the
	// os.Exit(0) path: not occasionally, but as the normal exit, skipping the
	// bounded wait that is the only guarantee no stream goroutine outlives this
	// process. It also makes the read loop untestable, because a test binary
	// does not survive os.Exit. A channel only ever carries a signal that
	// actually arrived.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go endSessionWhenTheHarnessGoes(ctx, sigs, endSession, out)

	// A Reader rather than a Scanner, for one reason: Buffered().
	//
	// The bridge replaces itself in place when its binary changes, and anything
	// this process has read out of the pipe but not yet handled would be
	// discarded by that exec. Bytes still in the kernel's pipe buffer survive,
	// because the fd does; bytes in a userspace buffer do not. Scanner cannot
	// answer how much it is holding, so it cannot be made safe here.
	var watcher inboxWatcher
	bootstrap := &bridgeBootstrap{
		ctx: ctx, client: client, endpoint: url, secret: secret, out: out,
		streams: &streams, managed: managed, route: route, watcher: &watcher,
	}
	workerContext := bootstrap.workerContext()
	sockets := socketWakesOn()
	onRegistered := func([]byte, []byte) {} // [wake] sockets = false: no self-wake
	if sockets {
		bootstrap.wakeClient = streamClient
		onRegistered = watchOnRegister(workerContext, &watcher, streamClient, url, secret)
	}
	// And, for a tree the daemon cannot read, the index it would have mined.
	timing := defaultShipTiming()
	onRegistered = shipIndexOnRegister(workerContext, streamClient, url, secret, timing, onRegistered)
	onRegistered = surfaceOnRegister(workerContext, client, url, secret, &streams, onRegistered)
	onRegistered = catalogOnReply(stampMissing, onRegistered)
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	self, haveSelf := currentSelf()
	// Anything a previous image was holding, re-established before the first
	// line is read, so the handshake identity and any subscription are in place
	// by the time they matter.
	restoreCarried(workerContext, streamClient, url, secret, out, &streams, &watcher, sockets, timing, bootstrap)
	bootstrap.restoreOpening()

	for {
		if ctx.Err() != nil {
			return nil // the harness went away
		}
		// Between a reply and the next request is the only quiescent point
		// there is, so it is where an upgrade can happen without losing one.
		if haveSelf {
			self = upgradeIfReplaced(in, self, bootstrap)
		}
		line, err := readLine(in)
		if err != nil {
			return err
		}
		if line == nil {
			return nil // EOF: the harness closed stdin
		}
		if len(line) == 0 {
			continue
		}
		line, req, err := bootstrap.prepareRequest(line, stampMissing)
		if err != nil {
			return err
		}
		if req == nil {
			continue
		}

		// A listen call answers with a stream, not a reply, so it cannot be
		// awaited on the loop that reads stdin: the harness would be unable to
		// send anything else for as long as it is subscribed.
		if methodOf(line) == "subscriptions/listen" {
			req.Header.Set("Accept", "text/event-stream")
			listen := bytes.Clone(line)
			noteListen(listen)
			streams.Add(1)
			go func() {
				defer streams.Done()
				followStream(ctx, streamClient, url, secret, listen, out)
			}()
			continue
		}

		bootstrap.forward(req, line, onRegistered)
	}
}

func bridgePostRequest(url, credential string, line []byte, statedNonce bool) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(line))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", credential)
	setPinnedIdentity(req)
	if statedNonce {
		req = req.WithContext(context.WithValue(req.Context(), statedRegisterNonce{}, true))
	}
	return req, nil
}

// answeredLocally writes the reply to a request the bridge answers itself,
// with no HTTP request: a refused nonce-cache registration, and in channel
// mode the 2026 probe (see channel.go: the 2025 handshake is load-bearing).
func answeredLocally(line []byte, out *syncWriter) bool {
	switch {
	case isNonceCacheRefusal(line):
		out.line(line) // no registration has happened
	case claudeChannel && methodOf(line) == "server/discover":
		out.line(discoverDeclined(line))
	default:
		return false
	}
	return true
}

// forward sends one request and writes whatever the daemon answers.
//
// It ALWAYS returns, and that is the point of it being separate. This was
// inline and returned the error, which ends the process, and no harness
// restarts a stdio MCP server: the agent lost Dibs for the rest of its session
// and was told only that a server had disconnected. Not which one, not that its
// board was gone, not that the mail it was waiting on would never arrive. The
// ordinary grace window covers brief outages; anything slower,
// including an operator rebuilding the daemon they are working on, fell off
// that cliff. Verified by doing exactly that: one restart left six live
// sessions with no bridge process at all, and no way back short of restarting
// the harness.
//
// Answering and staying up means the next call dials again, so a session
// reattaches by itself the moment the daemon is back.
func forward(client *http.Client, req *http.Request, line []byte, out *syncWriter, saw func(req, reply []byte)) {
	forwardWith(client, req, line, out, saw, doWithRestartGrace)
}

func forwardWith(client *http.Client, req *http.Request, line []byte, out *syncWriter, saw func([]byte, []byte),
	exchange func(*http.Client, *http.Request, []byte) (*http.Response, error),
) {
	if startupRequest(line) {
		// Bound the whole response, not just refused dials: a listener that
		// accepts and never answers must not outlive the harness's startup.
		ctx, cancel := context.WithTimeout(req.Context(), startupGrace)
		defer cancel()
		req = req.WithContext(ctx)
	}
	var gotConn atomic.Bool
	var handshakeTimeout atomic.Pointer[error]
	if req.URL.Scheme == "https" {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) },
			TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
				var timeout net.Error
				if errors.As(err, &timeout) && timeout.Timeout() {
					handshakeTimeout.Store(&err)
				}
			},
		}))
	}
	resp, err := exchange(client, req, line)
	if err != nil {
		// A timeout on this handshake proves nothing was sent only if
		// no attempt obtained a connection ready for the HTTP request.
		handshake := handshakeTimeout.Load()
		timedOutBeforeSend := handshake != nil && errors.Is(err, *handshake) && !gotConn.Load()
		writeFailedExchange(req, line, err, timedOutBeforeSend, out, saw)
		return
	}
	body, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	body = bytes.TrimSpace(body)
	if rerr != nil {
		if reply := responseReadFailure(line, resp.StatusCode, body, rerr); reply != nil {
			out.line(reply)
		}
		return
	}
	if reply, refused := notAReply(line, resp.StatusCode, body); refused {
		if reply != nil {
			out.line(reply)
		}
		return
	}
	if len(body) > 0 {
		writeBridgeReply(req, line, body, resp.Header.Get(mcp.DaemonBuildHeader), out, saw)
	}
}

func writeBridgeReply(
	req *http.Request, line, body []byte, daemonBuild string, out *syncWriter, saw func([]byte, []byte),
) {
	written, observe := body, true
	custody := credentialCallFrom(req)
	if custody != nil {
		written, observe = custody.finish(line, body)
	}
	var maintain func()
	if observe && (custody == nil || custody.secondary) {
		stated, _ := req.Context().Value(statedRegisterNonce{}).(bool)
		var advice recoveryCacheAdvice
		advice, maintain = rememberRegistrationNonce(line, body, req.Header.Get("X-Dibs-Agent-Nonce"), stated)
		written = withRecoveryCacheAdvice(written, advice)
	}
	if view, _ := req.Context().Value(managedCatalogContext{}).(bool); view {
		body = managedOpeningReply(methodOf(line), body)
		written = body
	}
	written = withClientVersionNotice(line, written, daemonBuild)
	if claudeChannel {
		written = withChannelCapability(line, written)
	}
	writeErr := out.writeLine(written)
	if saw != nil && writeErr == nil && observe {
		// Observers record daemon evidence. Advice belongs only in the harness reply.
		saw(custody.observerRequest(line), body)
	}
	if writeErr == nil && maintain != nil {
		maintain()
	}
}

func writeFailedExchange(
	req *http.Request, line []byte, err error, timedOutBeforeSend bool, out *syncWriter, saw func([]byte, []byte),
) {
	reply := unreachableReply(line, err, timedOutBeforeSend)
	if reply == nil {
		return
	}
	var bootstrap *bootstrapFallback
	provisional := errors.As(err, &bootstrap)
	if view, _ := req.Context().Value(managedCatalogContext{}).(bool); provisional && view {
		reply = managedOpeningReply(methodOf(line), reply)
	}
	if out.writeLine(reply) == nil && provisional && saw != nil {
		// Successful stdout is catalog evidence, even though this was not
		// a board connection. Never infer it from a failed stdout write.
		saw(line, reply)
	}
}

func responseReadFailure(line []byte, status int, body []byte, err error) []byte {
	if status >= 400 && status < 500 {
		// The gate already answered. A slow or lost body must not erase
		// its specific refusal or turn it into offline bootstrap success.
		return refusedReply(line, status, body)
	}
	return unreachableReply(line, err, false)
}

// notAReply recognises a body that is not the JSON-RPC response the harness
// is waiting for, and answers it with one that is: refused says the body
// must not be forwarded, reply is what to write instead (nil for a
// notification, which has no reply).
//
// A REFUSAL IS NOT A REPLY. The daemon's gate answers a request it will not
// read with a status and a line of text, and that line went to stdout as if
// it were JSON-RPC: the harness got `unauthorized`, no reply carrying its
// request id, and a call that never returned. Shipped in v0.0.6; found by
// the pre-release review, round twenty-nine.
//
// AND ITS OTHER SHAPES. A refusal with an EMPTY body (a proxy's 502, a
// daemon mid-restart's 503) produced no line at all, and a body cut short
// mid-JSON was forwarded as malformed JSON. Neither is a response the
// harness can match to its request, and both leave the call hanging. Found
// by the pre-release review, round fifty-nine.
// WHICH OF THE TWO IT IS DECIDES THE ADVICE. A refusal is answered "nothing
// was applied"; a reply the daemon started and could not finish is answered
// "this may or may not have been applied", because the op may already be
// ledgered. Routing a truncated body through the refusal wording told a caller
// its send had been rejected before it was read, and a retry without an op_id
// then duplicated the message. Found by the pre-release review, round
// sixty-seven.
func notAReply(line []byte, status int, body []byte) (reply []byte, refused bool) {
	switch {
	case len(body) == 0 && status >= 500:
		// The daemon (or something in front of it) broke off without a body:
		// it may have applied the op and lost the answer.
		return damagedReply(line, status, "the daemon sent no reply at all"), true
	case len(body) == 0 && status >= 400:
		// A gate refusal: decided before the request was read.
		return refusedReply(line, status, []byte("(empty body)")), true
	case len(body) > 0 && body[0] != '{' && status >= 500:
		// A 5xx CARRYING TEXT IS NOT A GATE REFUSAL. A proxy's 502 or 504 can
		// arrive after the daemon committed the op, and its body is HTML or
		// plain text rather than JSON, so this fell into the refusal branch and
		// promised the request had been rejected before it was read. Retrying a
		// send on that promise, without an op_id, duplicates it. Only a 4xx is
		// a decision taken before the request was read. Found by the
		// pre-release review, round sixty-nine.
		return damagedReply(line, status, "the reply was "+excerptOf(body)), true
	case len(body) > 0 && body[0] != '{':
		// A refusal written as a line of text, which the gate does.
		return refusedReply(line, status, body), true
	case len(body) > 0 && !json.Valid(body):
		return damagedReply(line, status, "the reply was cut short mid-JSON"), true
	}
	return nil, false
}

// damagedReply answers a reply the daemon began and did not finish. Unlike a
// refusal, the request was read, so the outcome is UNKNOWN and the hint says
// so in the same words unreachableReply uses for the same uncertainty.
func damagedReply(line []byte, status int, what string) []byte {
	id := idOf(line)
	if string(id) == "null" {
		return nil
	}
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code": -32000,
			"message": fmt.Sprintf(
				"the Dibs daemon's reply did not arrive intact: HTTP %d, %s", status, what),
			"data": map[string]any{
				"hint": "the call may or may not have been applied, because the daemon was " +
					"reached and the answer was not: check the board before repeating it, or " +
					"use op_id to make the retry idempotent",
				"status": status,
			},
		},
	})
	return msg
}

// excerptOf is a body trimmed to something a harness can show a person.
func excerptOf(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > 200 {
		text = text[:200]
	}
	return text
}

// refusedReply turns an HTTP refusal into the JSON-RPC error the harness can
// deliver to its caller, or nil for a notification, which has no reply.
func refusedReply(line []byte, status int, body []byte) []byte {
	id := idOf(line)
	if string(id) == "null" {
		return nil
	}
	text := string(body)
	if len(text) > 200 {
		text = text[:200]
	}
	hint := "the daemon refused the request before reading it: `dibs doctor` says whether this " +
		"machine's local secret and the daemon agree, and `dibs upgrade` reinstalls the bridge"
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32000,
			"message": fmt.Sprintf("the Dibs daemon refused the request: HTTP %d %s", status, text),
			"data":    map[string]any{"hint": hint, "status": status},
		},
	})
	return msg
}

// toolNameOf reports which tool a tools/call names, or "".
func toolNameOf(line []byte) string {
	method, tool := methodAndTool(line)
	if method == "tools/call" {
		return tool
	}
	return ""
}

func methodAndTool(line []byte) (string, string) {
	var m struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &m) != nil {
		return "", ""
	}
	return m.Method, m.Params.Name
}

// agentTokenIn digs the token out of a register reply, or "".
//
// A tool result is JSON wrapped in text wrapped in JSON-RPC, so this unwraps
// twice. Returns "" for anything that is not a register that succeeded, which
// includes the error results register hands back as ordinary content.
func agentTokenIn(reply []byte) string {
	var env struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &env) != nil || env.Result.IsError || len(env.Result.Content) == 0 {
		return ""
	}
	var res struct {
		Token string `json:"token"`
	}
	if json.Unmarshal([]byte(env.Result.Content[0].Text), &res) != nil {
		return ""
	}
	return res.Token
}

// agentIDIn is the agent id a register or resume reply names, or "".
func agentIDIn(reply []byte) string {
	var env struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &env) != nil || len(env.Result.Content) == 0 {
		return ""
	}
	var res struct {
		AgentID string `json:"agent_id"`
	}
	if json.Unmarshal([]byte(env.Result.Content[0].Text), &res) != nil {
		return ""
	}
	return res.AgentID
}

// agentSerialIn is the serial a register or resume reply carries: the
// watcher's first cursor, so a question that arrives between registering and
// the first successful subscription is replayed rather than skipped. Found by
// the pre-release review, round nineteen.
func agentSerialIn(reply []byte) uint64 {
	var env struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &env) != nil || len(env.Result.Content) == 0 {
		return 0
	}
	var res struct {
		Serial uint64 `json:"serial"`
	}
	if json.Unmarshal([]byte(env.Result.Content[0].Text), &res) != nil {
		return 0
	}
	return res.Serial
}

const bridgeMaxLine = 1 << 24

// readLine reads one newline-delimited message, or nil at EOF.
//
// Bounded at the same 16 MiB the Scanner it replaced allowed. A local harness
// is trusted, but "trusted" is not "may hand this process an unbounded
// allocation", and the daemon caps a request body anyway.
func readLine(in *bufio.Reader) ([]byte, error) {
	var acc []byte
	for {
		chunk, err := in.ReadSlice('\n')
		acc = append(acc, chunk...)
		if len(acc) > bridgeMaxLine {
			return nil, fmt.Errorf("a single JSON-RPC line exceeded %d bytes", bridgeMaxLine)
		}
		switch {
		case err == nil:
			return bytes.TrimSpace(acc), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue // a long line: keep accumulating
		case errors.Is(err, io.EOF):
			if line := bytes.TrimSpace(acc); len(line) > 0 {
				return line, nil // a final line with no newline
			}
			return nil, nil
		default:
			return nil, err
		}
	}
}

// upgradeBridge hands this session to the binary now on disk.
//
// The stderr line is the only trace this leaves. It is not the protocol
// (stdout is), so it cannot disturb the harness, and it lands in the harness's
// debug log, where "why is this session on a different build than it started
// with" is otherwise unanswerable.
// handoffState is everything the next image needs that an exec would
// discard: the handshake, the caller's subscriptions, and the self-wake token.
func handoffState() bridgeState {
	served, revision := catalogServed()
	streams := currentWakeStreams()
	owed, owedNotice := currentWakePending()
	st := bridgeState{
		ClientInfo:          lastClientInfo,
		WantsUI:             lastWantsUI,
		Listens:             openListens(),
		WakeStreams:         streams,
		WakePending:         owed,
		WakeNotice:          owedNotice,
		Thread:              threadServed(),
		Shipments:           currentShipments(),
		ToolsHash:           mcp.ToolsFingerprint(),
		ServedToolsHash:     served,
		ServedToolsRevision: revision,
	}
	// The single fields too, for an image older than WakeStreams: it
	// restores one stream, which is what it could hold.
	if len(streams) > 0 {
		st.WakeToken, st.WakeSince = streams[0].Token, streams[0].Since
	}
	return st
}

func upgradeBridge(now selfIdentity, bootstrap ...*bridgeBootstrap) error {
	fmt.Fprintf(os.Stderr, "dibs: bridge upgrading in place to %s (pid %d keeps its pipes)\n",
		now.path, os.Getpid())
	state := handoffState()
	if len(bootstrap) > 0 {
		state.BootstrapOpening = bootstrap[0].handoffOpening()
		state.removeManagedTokens(bootstrap[0].managedHandoffs)
	}
	env, err := carryEnv(state)
	if err != nil {
		return err
	}
	return reexec(now.path, env)
}

// syncWriter serialises stdout across the request loop and any open streams.
//
// Without it the two interleave mid-line and the harness sees corrupt JSON,
// which is the kind of fault that looks like a protocol bug for a week.
type syncWriter struct {
	mu sync.Mutex
	w  *bufio.Writer
}

// line writes one newline-delimited JSON-RPC message.
func (s *syncWriter) line(b []byte) {
	_ = s.writeLine(b)
}

func (s *syncWriter) writeLine(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.w.Write(b); err != nil {
		return err
	}
	if err := s.w.WriteByte('\n'); err != nil {
		return err
	}
	return s.w.Flush()
}

func (s *syncWriter) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.w.Flush()
}

// methodOf reports a JSON-RPC request's method without disturbing the bytes.
// The line is forwarded verbatim either way: this only decides how to read the
// response.
func methodOf(line []byte) string {
	var req struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil {
		return ""
	}
	return req.Method
}

// pumpSSE unwraps `data: ` frames into newline-delimited JSON-RPC messages
// until the stream ends.
//
// Keepalive comments (`: ...`) and blank separators carry no message and are
// dropped rather than forwarded: they are not JSON, and a harness that gets
// them on stdin has to decide what a non-JSON line means, which is a question
// no MCP client should be asked.
func pumpSSE(ctx context.Context, body io.Reader, out *syncWriter) {
	if err := eachSSEData(body, out.line); err != nil && ctx.Err() == nil {
		slog.Warn("could not read the subscription stream; reconnecting", "err", err)
	}
}

// upgradeGrace is how long a call waits for a daemon that is restarting.
//
// An upgrade is drain, swap, start: the old daemon finishes what it is holding
// and the new one replays the ledger before it binds. Replay is milliseconds on
// an ordinary board, so the window a client can see is short and, crucially,
// it is a window in which NOTHING WAS RECEIVED: the connection was refused.
//
// That distinction is what makes waiting safe rather than reckless. A refused
// dial means the request never reached the daemon, so re-sending it cannot
// duplicate an effect; anything that did reach it is not retried here at all.
// Without this an upgrade turns every in-flight agent call into a hard error,
// and an operator who has watched that happen once will stay on an old build
// rather than risk it, which is the real cost of a disruptive update.
//
// A var, not a const, for one reason: the test that proves a bridge survives a
// daemon outage longer than this window has to outlast the window, and a
// ten-second wait per call is not a thing to put in a unit suite. Nothing but a
// test writes it.
var upgradeGrace = 10 * time.Second

// Claude Code 2.1.284 and Codex 0.159.2 both allow thirty seconds for
// startup by default. Leave five seconds for tool discovery and delivery.
// Only discovery has this allowance: a tools/call can mutate, even when its
// name sounds read-only. Forward the actual daemon's contract because an old
// bridge image (or a remote board) need not advertise the same capabilities.
const startupGrace = 25 * time.Second

func startupRequest(body []byte) bool {
	switch methodOf(body) {
	case "server/discover", "initialize", "tools/list", "resources/list",
		"resources/templates/list", "prompts/list", "ping":
		return true
	default:
		return false
	}
}

// dialFailed reports a request that PROVABLY never reached the daemon.
//
// Connection refused, or a verified private profile with no IPC socket.
// Either proves no listener accepted the
// connection, so the request was never read and re-sending it cannot duplicate
// an effect. That is the entire safety argument for retrying at all.
//
// ECONNRESET was in here and does not qualify. A reset says the peer tore the
// connection down; it says nothing about how much it had already done. The
// daemon can read a request, apply it, ledger it, and be killed before the
// response leaves, and the reset that reaches us is indistinguishable from one
// that arrived before the daemon looked at it. Retrying a send in that state
// delivers the message twice, and a retried claim or role change is worse.
//
// This mattered because upgrades are exactly when resets happen, which is also
// exactly when a duplicate is least likely to be noticed. Found by a
// pre-release review; an agent that wants a retry it can trust has op_id, which
// is what op_id is for.
// AND ECONNRESET IS CLASSIFIED THE OTHER WAY IN socketGone (selfwake.go),
// deliberately. Here a reset cannot prove the request was not already applied,
// and a retried claim is worse than a failed call, so it is excluded. On the
// surrender path nothing is applied: a wrong answer there costs a duplicate
// card or a notice held in a bypass session, so the same ambiguity resolves
// towards treating the peer as gone. Same errno, opposite reading, both
// correct. Noted at both ends because a sweep that finds them disagreeing has
// even odds of reconciling them the wrong way, and "a rule applied at one call
// site and not its siblings" is the recurring class here.
func dialFailed(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED) || localtransport.NotListening(err)
}

// doWithRestartGrace sends one request, waiting out a daemon that is restarting
// and following it if it comes back somewhere else.
func doWithRestartGrace(client *http.Client, req *http.Request, body []byte) (*http.Response, error) {
	grace := upgradeGrace
	if startupRequest(body) {
		grace = startupGrace
	}
	deadline := time.Now().Add(grace)
	for {
		resp, err := client.Do(req)
		if err == nil || !dialFailed(err) || time.Now().After(deadline) {
			return resp, err
		}
		time.Sleep(150 * time.Millisecond)
		// A request body is read once, so it has to be rebuilt for the retry.
		where, currentClient, discoveryErr := rediscoverBoard(client, req.URL)
		if discoveryErr != nil {
			return nil, discoveryErr
		}
		next, buildErr := http.NewRequestWithContext(req.Context(), http.MethodPost, where, bytes.NewReader(body))
		if buildErr != nil {
			return nil, err
		}
		next.Header = req.Header.Clone()
		client = currentClient
		req = next
	}
}

// boardNow is where the board is at this moment, keeping the path of the
// request that was aimed at it.
//
// Resolved HERE, on the retry, rather than per request. A bridge that read the
// address on every call would parse dibs.toml on the happy path and, when the
// hub is named as a Supgang peer, run a process; and a stale address has
// exactly one symptom, which is the request that did not arrive. So the
// re-resolution costs nothing while it is working and happens precisely when
// it is needed. The endpoint used to be resolved once at spawn and retried
// against forever, so a daemon that came back at a different address was
// unreachable for the life of every session already running, even though the
// address it moved to was written down in the config the bridge reads. That
// is the same defect as a credential read once at spawn, and the companion to
// refreshLocalSecret in trust.go: between them, the bridge remembers nothing
// about this machine that this machine can change.
func boardNow(previous *url.URL) string {
	return originWithPath(boardOrigin(), previous)
}

// followStream keeps a subscriptions/listen stream open across a daemon
// restart, re-issuing the caller's own listen request each time it ends.
//
// A stream is the one thing a restart cannot hand back on its own: the harness
// asked to be told about changes once, and if that ends silently it simply
// stops hearing, with nothing to notice. Re-issuing the ORIGINAL request is
// what keeps this honest: whatever the harness subscribed to is what it gets
// again, decided by the harness rather than reconstructed here.
func followStream(ctx context.Context, client *http.Client, endpoint, secret string, listen []byte, out *syncWriter) {
	delay := 150 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return // the session ended; stop reconnecting
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(listen))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dibs-Local", secret)
		req.Header.Set("Accept", "text/event-stream")

		resp, err := client.Do(req)
		switch {
		case err == nil:
			if !isEventStream(resp) {
				// Not a stream: an ANSWER. The daemon refuses a listen with an
				// ordinary JSON-RPC error (no token for dibs://inbox, a token
				// it does not know, a writer it cannot flush), and a refusal is
				// not a condition that improves by asking again. Hand it to the
				// harness as the reply to its own call and stop. Retrying it
				// discarded the error, hammered the daemon, and left a harness
				// waiting forever for events that were never coming.
				relayRefusal(resp, listen, out)
				_ = resp.Body.Close()
				return
			}
			pumpSSE(ctx, resp.Body, out)
			_ = resp.Body.Close()
			// The caller's subscription lasts for the session, not for a
			// ten-second outage. Only this read-only listen is retained.
			delay = 150 * time.Millisecond
		case dialFailed(err):
			// Not up yet, and possibly not here any more.
			//
			// Re-resolved on FAILURE and never before the first attempt. A
			// subscription outlives more of a session than anything else the
			// bridge does, so it is the path most likely to be holding an
			// address the board has left; but resolving up front overrides the
			// endpoint this was CALLED with, which is a decision belonging to
			// the caller and not to the reconnect loop. Doing it here is free
			// while the stream works, and a stale address has exactly one
			// symptom, which is the attempt that did not arrive.
			if at, perr := url.Parse(endpoint); perr == nil {
				moved, currentClient, discoveryErr := rediscoverBoard(client, at)
				if discoveryErr != nil {
					return
				}
				endpoint, client = moved, currentClient
			}
			delay = min(delay*2, 5*time.Second)
		default:
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// isEventStream reports whether a listen response is the stream that was asked
// for, rather than a reply refusing it.
//
// The status code is not the test: one of the daemon's three refusal paths
// answers 200 with a JSON-RPC error in the body, because that is what JSON-RPC
// over HTTP looks like. The content type is what distinguishes a stream.
func isEventStream(resp *http.Response) bool {
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && mt == "text/event-stream"
}

// relayRefusal hands a refused subscription back as the reply to the harness's
// own call, so it can pair the two by id and stop waiting.
//
// stdout is a JSON-RPC channel, which is why pumpSSE drops keepalive comments
// rather than forwarding them: a harness that gets a non-JSON line has to
// decide what it means, and that is a question no MCP client should be asked.
// So a body that is not a JSON-RPC message (a proxy's HTML error page, an empty
// 502) becomes one here rather than being passed through.
func relayRefusal(resp *http.Response, listen []byte, out *syncWriter) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if body = bytes.TrimSpace(body); json.Valid(body) && bytes.HasPrefix(body, []byte("{")) {
		out.line(body)
		return
	}
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      idOf(listen),
		"error": map[string]any{
			"code": -32603,
			"message": fmt.Sprintf(
				"subscriptions/listen was refused with HTTP %d and no JSON-RPC reply", resp.StatusCode),
			"data": map[string]any{
				"hint": "the daemon did not accept this subscription; call await_events to wait for " +
					"the same changes, or check `dibs doctor` if this daemon is behind a proxy",
			},
		},
	})
	out.line(msg)
}

// idOf reports a JSON-RPC request's id so a synthesized reply can be paired
// with the call it answers. A request with no id gets JSON null, which is what
// the spec says to use when the id cannot be determined.
// unreachableReply answers one request that never got a response, so the agent
// hears "the daemon is down" instead of waiting on a call that will not return.
//
// It is careful about what it promises. doWithRestartGrace only ever retries a
// REFUSED dial, because refused proves the request was never read; every other
// failure reaches here with the question of whether the daemon acted on it
// still open. Saying "retrying is safe" in that case is the same mistake the
// ECONNRESET retry was, one layer up, so it says which case this is.
func unreachableReply(line []byte, err error, timedOutBeforeSend bool) []byte {
	var bootstrap *bootstrapFallback
	if errors.As(err, &bootstrap) {
		reply, _ := mcp.BootstrapReply(line)
		if claudeChannel {
			reply = withChannelCapability(line, reply)
		}
		return reply
	}
	id := idOf(line)
	if string(id) == "null" {
		return nil // a notification: JSON-RPC has nothing to reply to
	}
	hint := "the call may or may not have been applied, because the daemon was reached " +
		"and the answer was not: check the board before repeating it, or use op_id to " +
		"make the retry idempotent"
	switch {
	case timedOutBeforeSend:
		hint = "the call was not sent because the TLS handshake timed out. Wait for the connection to return " +
			"and repeat the call. If the timeout persists, run `dibs doctor` and tell your human."
	case dialFailed(err):
		hint = "nothing was applied, because the connection was refused before the " +
			"request was read: if the daemon was just upgraded or restarted, wait a few seconds " +
			"and call again; if it persists, run `dibs doctor`, which says why the board is down, " +
			"and tell your human"
	}
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32000,
			"message": "the Dibs daemon did not answer: " + reachErr(err).Error(),
			"data":    map[string]any{"hint": hint},
		},
	})
	return msg
}

func idOf(line []byte) json.RawMessage {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 {
		return json.RawMessage("null")
	}
	return req.ID
}

// upgradeIfReplaced hands this session to a newly installed binary, and returns
// the identity to compare against next time.
//
// Returns only when it did NOT upgrade: a successful exec never comes back.
func upgradeIfReplaced(in *bufio.Reader, self selfIdentity, bootstrap ...*bridgeBootstrap) selfIdentity {
	// A part-read request lives in this process's memory and would be discarded
	// by the exec. Bytes still in the kernel's pipe buffer are safe.
	if in.Buffered() != 0 {
		return self
	}
	now, ok := currentSelf()
	if !ok || !now.differs(self) {
		return self
	}
	// Never fail the session over an upgrade. The build already running is the
	// one the agent has been talking to and it still works, so a failed exec
	// means carrying on and not trying this same binary again.
	_ = upgradeBridge(now, bootstrap...)
	return now
}

// waitBounded waits for the stream goroutines, then gives up.
//
// Giving up is the point. Every goroutine here is cancelled through ctx and
// should stop at once, and "should" is exactly the word that produced an
// orphaned bridge in the first place: this process exiting must not depend on
// any of them behaving. Whatever is still running goes with the process.
func waitBounded(wg *sync.WaitGroup, limit time.Duration) {
	done := make(chan struct{})
	go func() { defer close(done); wg.Wait() }()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// endSessionWhenTheHarnessGoes ends this process when its harness does.
//
// It EXITS rather than unwinding, and that is what makes the guarantee real:
// cancelling a context does not interrupt a blocking read on stdin, so the read
// loop is parked in that read and will never look at ctx again. Measured, with
// a sibling holding the pipe's write end, the bridge outlived a SIGKILLed
// harness indefinitely with its context already cancelled.
//
// Exiting is also simply correct. Both triggers mean the session is over: the
// harness is gone, or something is stopping this process deliberately. Nothing
// in flight is worth finishing for a client that is not there, so the only
// thing owed is the flush.
func endSessionWhenTheHarnessGoes(ctx context.Context, sigs <-chan os.Signal, endSession func(), out *syncWriter) {
	gone := parentGone(ctx)
	select {
	case <-ctx.Done(): // ordinary EOF: the loop is returning on its own
		return
	case <-gone:
		// parentGone's watcher ALSO returns when ctx is cancelled, and it
		// closes this channel on the way out either way, so the ordinary exit
		// arrives here too. Only an orphaned process is a reason to exit.
		if ctx.Err() != nil {
			return
		}
	case <-sigs:
	}
	endSession() // stop the streams before the process goes
	out.flush()
	os.Exit(0)
}

// setPinnedIdentity forwards an identity the operator pinned in the harness's
// own config, to where every transport can carry it.
//
// stdio configs set env and HTTP configs set headers; the daemon reads one
// thing either way, so reattaching stops depending on which transport a harness
// happens to speak. The bridge's own nonce store stays as the automatic path
// for a harness that pins nothing: ergonomics, no longer the mechanism.
func setPinnedIdentity(req *http.Request) {
	if n := pinnedNonce(); n != "" && !antigravityStdio() {
		req.Header.Set("X-Dibs-Agent-Nonce", n)
	}
}

// pinnedNonce is the identity the OPERATOR configured, if any.
//
// One reader, because two places now need it: the header this sets, and
// enrichNonce, which must not overrule it with something the bridge remembered.
func pinnedNonce() string { return strings.TrimSpace(os.Getenv("DIBS_AGENT_NONCE")) }
