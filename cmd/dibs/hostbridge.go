// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/privatelog"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// hostBridge is `dibs host-bridge`: the other half of a wake on another
// machine (docs/NETWORK.md §5, WAKE-MECHANISMS.md §5a).
//
// The hub decides THAT an agent should be woken; the agent's own machine
// decides HOW. This is the machine's half. It reads the [wake.exec] table in
// ITS OWN data directory (the one `dibs mcp-config --board` made for this
// board), tells the hub which machine it is and which harnesses that table
// can start, and holds the dibs://wake stream open. Each wake the hub
// decides on for an agent here arrives with exactly what a [wake.exec]
// entry substitutes: the harness thread, the agent, the sender, the mail
// type, and the one fixed sentence. The command is the operator's, run here
// by the same runner the daemon uses for its own agents, and the exit
// status goes back as the report the hub treats as its own observation.
//
// The hub never learns this machine's argv and never chooses it. A hub that
// could would be remote code execution with a friendlier name, which rule 5
// refuses; and the sentence is checked on this side too, because a hub that
// holds the secret could send another one, and an argv that delivers text
// into a harness should never deliver text a hub composed.
func hostBridge(args []string) error {
	// Every argument is read before anything is decided: `--service --help`
	// must print help and write nothing, the rule for every command that
	// writes outside the data directory.
	service, help := false, false
	for _, a := range args {
		switch a {
		case "--service":
			service = true
		case "-h", "--help", "help":
			help = true
		default:
			return fmt.Errorf("`dibs host-bridge` takes --service or nothing, and %q is not either", a)
		}
	}
	if help {
		fmt.Println("usage: dibs host-bridge [--service]")
		fmt.Println()
		fmt.Println("  Delivers native wakes and runs this machine's [wake.exec] commands for agents")
		fmt.Println("  served elsewhere. Set DIBS_ADDR and DIBS_DIR as `dibs mcp-config --board`")
		fmt.Println("  printed; the [wake.exec] table is read from that DIBS_DIR's dibs.toml.")
		fmt.Println("  On a joined GUI host it also presents mail to you automatically, using")
		fmt.Println("  the existing host credential: no relay enrollment, password or Touch ID.")
		fmt.Println()
		fmt.Println("  --service writes a launchd/systemd unit that keeps the bridge running")
		fmt.Println("  across logins, and prints the command to load it, and says whether")
		fmt.Println("  this machine brings it back at boot or only when you log in.")
		return nil
	}
	if service {
		return hostBridgeUnit()
	}
	configureBridgeLog()
	if err := checkConfigReadable(); err != nil {
		return err
	}
	secret, err := coordinationCredential()
	if err != nil {
		return fmt.Errorf("no usable coordination credential in %s: follow `dibs mcp-config --board`: %w",
			paths.DataDir(), err)
	}
	app := hostAntigravityAvailable(paths.DataDir())
	joined, err := joinedHostProfile(paths.DataDir())
	if err != nil {
		return err
	}
	claude := joined && runtime.GOOS == "darwin"
	routes, err := localWakeRoutes(paths.DataDir(), app || claude || joined)
	if err != nil {
		return err
	}
	host := hostID()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b := newWakeBridge(boardOrigin(), secret, host, routes)
	b.antigravity, b.claudeObservation = app, claude
	b.observeCodexEpoch = joinedCodexEpochObserver(joined, routes["codex"])
	slog.Info("host bridge attaching", "board", b.origin, "host", host, "harnesses", b.harnesses(), "antigravity", app)
	return b.follow(ctx)
}

func configureBridgeLog() {
	dir := paths.DataDir()
	if os.Getenv("DIBS_SERVICE_LOG") == "1" || privatelog.Inherited(dir, privatelog.BridgeLogName) {
		privatelog.Configure(dir, privatelog.BridgeLogName)
		slog.SetDefault(slog.New(slog.NewTextHandler(privatelog.Writer(), cliLogOptions())))
	}
}

// localWakeRoutes is this machine's [wake.exec] table, keyed by lowercased
// harness. Empty is refused: a bridge that can start nobody would attach,
// be handed nothing, and read as coverage in the hub's doctor.
func localWakeRoutes(dir string, nativeOnly ...bool) (map[string]boardconfig.WakeExec, error) {
	cfg, err := boardconfig.Load(dir)
	if err != nil {
		return nil, err
	}
	for _, retired := range cfg.RetiredWakeSettings {
		slog.Warn(retired.Warning(filepath.Join(dir, "dibs.toml")))
	}
	// THE SAME FILTER AS THE DAEMON'S. A wake command that would run an agent
	// rather than deliver to one is dropped here too, so a joined machine cannot
	// host an agent the hub would refuse to. See boardconfig.DeliveringWakeRoutes.
	delivering, changed := boardconfig.DeliveringWakeRoutes(cfg.Wake.Exec)
	for h, why := range changed {
		slog.Warn("a [wake.exec] entry was changed so Dibs does not host an agent",
			"harness", h, "change", why)
	}
	routes := map[string]boardconfig.WakeExec{}
	for h, x := range delivering {
		routes[strings.ToLower(strings.TrimSpace(h))] = x
	}
	if len(routes) == 0 && (len(nativeOnly) == 0 || !nativeOnly[0]) {
		return nil, fmt.Errorf("nothing to deliver with: %s has no [wake.exec] entry that delivers into a "+
			"running harness, so this bridge could reach no agent here. Add one (docs/CONFIGURATION.md) and "+
			"run this again", filepath.Join(dir, "dibs.toml"))
	}
	return routes, nil
}

// wakeBridge is one attachment: where the hub is, who we are, what we can
// start, and how a command is run (replaceable by a test).
type wakeBridge struct {
	outageInputs       *bridgeOutageInputs
	humanUI            *bridgeHumanUI
	claudeObservation  bool
	observeClaude      func(string) engine.ClaudeHostObservation
	observeCodexEpoch  func() (string, bool)
	codexAppLifetime   func() harnessenv.WakeAppLifetime
	antigravity        bool
	verifyAntigravity  func(context.Context, string, string) error
	prepareAntigravity func(context.Context, string, string) (func(context.Context, string) error, error)
	origin             string
	secret             string
	host               string
	routes             map[string]boardconfig.WakeExec
	client             *http.Client // reports
	streams            *http.Client // the listen, with no deadline
	run                func([]string, []string, string, string, time.Duration, time.Duration) wakeexec.CommandOutcome
	show               harnessenv.Shower // opens a thread in its app (replaceable by a test)
	// EVERYTHING A HUB CAN MAKE THIS MACHINE DO IS BOUNDED HERE. slots
	// bounds how many wake commands run at once; reports bounds the
	// refusals waiting to be posted, drained by one goroutine; running and
	// seen are the ids in flight and already handled, so a replay starts
	// nothing. The operator's command is the operator's, but the number of
	// them, and the memory a flood can occupy, is this machine's to bound. A
	// request past the bound is reported as a failure at once, which the hub
	// treats like a command that failed to start (one deferral, no spent
	// attempt); a refusal that cannot even be queued is logged and dropped,
	// and the hub's own timeout reads that as the same failure.
	slots   chan struct{}
	reports chan engine.WakeResult
	mu      sync.Mutex
	running map[uint64]struct{}
	seen    map[uint64]struct{}
	order   []uint64
	// busy is the agent each running command is for, by agent id. One
	// command per agent at a time, whatever the request id: the hub fails a
	// pending request when its stream reconnects and retries under a new id
	// while this machine's first command is still running, and a second
	// resume against a thread that is mid-turn is the overlap the whole wake
	// path promises not to produce. Round nine of the pre-release review.
	busy map[string]uint64
}

// maxConcurrentWakes is how many wake commands one bridge runs at once.
// Each is a harness turn; four is more than a machine's agents receive
// blocking mail at the same instant, and far fewer than a flood.
const maxConcurrentWakes = 4

// reportQueue is how many refusals may wait to be posted: past it, a hub
// that floods faster than it takes reports is told nothing and holds
// nothing here either.
const reportQueue = 64

// rememberedWakes is how many handled request ids the bridge keeps to
// refuse a replay: within one stream the hub's ids only grow, so anything
// older is not coming back. An id still running is kept regardless.
const rememberedWakes = 256

func newWakeBridge(origin, secret, host string, routes map[string]boardconfig.WakeExec) *wakeBridge {
	return &wakeBridge{
		humanUI:            defaultBridgeHumanUI(),
		observeClaude:      observeHostClaude,
		codexAppLifetime:   harnessenv.ObserveWakeAppLifetime,
		verifyAntigravity:  antigravity.VerifyConversation,
		prepareAntigravity: antigravity.Prepare,
		origin:             origin,
		secret:             secret,
		host:               host,
		routes:             routes,
		client:             daemonClient(30 * time.Second),
		streams:            daemonClient(0),
		show:               harnessenv.RealShower,
		slots:              make(chan struct{}, maxConcurrentWakes),
		reports:            make(chan engine.WakeResult, reportQueue),
		running:            map[uint64]struct{}{},
		seen:               map[uint64]struct{}{},
		busy:               map[string]uint64{},
	}
}

// admit says whether a request id is new: not running now, not handled
// within memory. A new id is recorded as running when it takes a slot
// (started) and as handled otherwise.
func (b *wakeBridge) admit(id uint64, started bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, dup := b.running[id]; dup {
		return false
	}
	if _, dup := b.seen[id]; dup {
		return false
	}
	if started {
		b.running[id] = struct{}{}
		return true
	}
	b.remember(id)
	return true
}

// engaged reports whether a command for this agent is still running here,
// and claims the agent for id when not. Caller has taken a slot.
func (b *wakeBridge) engaged(id uint64, agent string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, running := b.busy[agent]; running {
		return true
	}
	b.busy[agent] = id
	return false
}

// finish moves a running id to the handled set and frees its agent.
func (b *wakeBridge) finish(id uint64, agent string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.running, id)
	if b.busy[agent] == id {
		delete(b.busy, agent)
	}
	b.remember(id)
}

func (b *wakeBridge) remember(id uint64) {
	b.seen[id] = struct{}{}
	b.order = append(b.order, id)
	if len(b.order) > rememberedWakes {
		delete(b.seen, b.order[0])
		b.order = b.order[1:]
	}
}

// newStream forgets handled ids: a stream is one hub instance, whose ids
// only grow, and the next instance after a restart starts counting again.
// Running ids are kept, so a request the old hub handed out cannot be
// started twice by the new one either.
func (b *wakeBridge) newStream() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = map[uint64]struct{}{}
	b.order = nil
}

// reporter posts queued refusals, one at a time, for the life of the
// bridge: the bound on what a flood can hold open.
func (b *wakeBridge) reporter(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case res := <-b.reports:
			if err := b.report(ctx, res); err != nil {
				slog.Warn("the hub did not take the report", "request", res.ID, "err", err)
			}
		}
	}
}

func (b *wakeBridge) harnesses() []string {
	out := make([]string, 0, len(b.routes))
	for h := range b.routes {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// listenBody is the one request this bridge makes of the MCP endpoint: a
// listen on dibs://wake stating the host and the harnesses.
func (b *wakeBridge) listenBody() []byte {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "subscriptions/listen",
		"params": map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{mcp.WakeURI}},
			"_meta": map[string]any{
				mcp.HostMetaKey:                    b.host,
				mcp.WakeHarnessesMetaKey:           b.harnesses(),
				mcp.AwayOpenMetaKey:                3,
				mcp.NativeAppMetaKey:               true,
				mcp.NativeOnlyMetaKey:              true,
				mcp.BackgroundOnlyMetaKey:          true,
				mcp.AntigravityWakeMetaKey:         b.antigravity,
				mcp.ClaudeObservationMetaKey:       b.claudeObservation,
				mcp.CodexObservationMetaKey:        true,
				mcp.CodexStartupObservationMetaKey: true,
				mcp.CodexAppEpochMetaKey:           b.observeCodexEpoch != nil,
				mcp.CodexContactMetaKey:            true,
				mcp.CodexQueueOpenMetaKey:          true,
			},
		},
	})
	return body
}

// follow holds the stream open for as long as the process lives,
// reconnecting when it ends. A hub that is restarting closes it; a hub that
// is gone refuses the dial; either way the bridge keeps asking, with a pause
// that grows to half a minute, because a machine's agents stay reachable
// only while this is attached and nobody restarts a bridge by hand at 3am.
// A REFUSAL is different: an answer rather than a stream means the hub read
// the listen and said no, and asking again does not change its mind.
func (b *wakeBridge) follow(ctx context.Context) error {
	outage := newBridgeOutage(ctx, paths.DataDir(), b.origin, b.host, b.outageInputs)
	defer outage.close()
	// Human windows can outlive an agent wake-stream reconnect. Keep one
	// human worker for the bridge lifetime, not one per wake attachment.
	stopHuman := b.startHuman(ctx)
	defer stopHuman()
	go b.reporter(ctx)
	pause := time.Second
	for {
		err := b.attachOnceObserved(ctx, outage)
		select {
		case <-ctx.Done():
			return nil // stopped on purpose, whatever the last attach said
		default:
		}
		var refused *listenRefused
		if errors.As(err, &refused) {
			return refused
		}
		outage.lost(err)
		if err != nil {
			slog.Warn("the wake stream ended; attaching again", "err", err, "in", pause)
		} else {
			slog.Info("the wake stream ended; attaching again", "in", pause)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		if pause *= 2; pause > 30*time.Second {
			pause = 30 * time.Second
		}
	}
}

// listenRefused is the hub's answer when it would not open the stream.
type listenRefused struct{ msg string }

func (r *listenRefused) Error() string { return "the hub refused the wake stream: " + r.msg }

// attachOnce opens the stream and serves requests until it ends.
func (b *wakeBridge) attachOnce(ctx context.Context) error {
	return b.attachOnceObserved(ctx, nil)
}

func (b *wakeBridge) attachOnceObserved(ctx context.Context, outage *bridgeOutage) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := outage.watch(cancel)
	defer watch.stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.origin+"/mcp", bytes.NewReader(b.listenBody()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", b.secret)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := b.streams.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if !isEventStream(resp) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		// A hub that is there and not ready (restarting behind a proxy, a 502
		// or 503) is asked again; a hub that read the listen and said no (a
		// JSON-RPC error, a 4xx) has answered, and asking again does not
		// change its mind.
		if resp.StatusCode >= 500 {
			return fmt.Errorf("the hub answered HTTP %d: %s", resp.StatusCode, excerptOf(body))
		}
		return &listenRefused{msg: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, excerptOf(body))}
	}
	probes, stopProbes := b.readOnlyHostChecks(ctx)
	defer stopProbes()
	attached := false
	readErr := eachSSEDataActivity(resp.Body, func(data []byte) {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				URI  string             `json:"uri"`
				Meta engine.WakeRequest `json:"_meta"`
			} `json:"params"`
		}
		if json.Unmarshal(data, &msg) != nil {
			return
		}
		switch msg.Method {
		case "notifications/subscriptions/acknowledged":
			if valid, promised := wakeAcknowledgement(data, b.host); valid {
				watch.acknowledged(promised)
			}
			attached = true
			b.newStream()
			slog.Info("attached: the hub will hand this machine its agents' wakes",
				"host", b.host, "harnesses", b.harnesses())
		case "notifications/resources/updated":
			if msg.Params.URI == mcp.WakeURI {
				watch.activity(false)
				b.dispatchStreamFrame(ctx, msg.Params.Meta, probes)
			}
		}
	}, func() { watch.activity(true) })
	if readErr != nil {
		engine.MarkRequestStage(context.WithoutCancel(ctx), "wake stream read failed")
		return fmt.Errorf("read the wake stream: %w", readErr)
	}
	engine.MarkRequestStage(context.WithoutCancel(ctx), "wake stream reached clean EOF")
	if !attached {
		return errors.New("the stream closed before the hub acknowledged the listen")
	}
	return nil
}

// dispatch admits one request: a replay is dropped (the hub refuses a
// second report on one id anyway), a request past the concurrency bound is
// reported as not run, and the rest each get a goroutine holding a slot.
func (b *wakeBridge) dispatch(ctx context.Context, wr engine.WakeRequest) {
	select {
	case b.slots <- struct{}{}:
		if !b.admit(wr.ID, true) {
			<-b.slots
			slog.Warn("a wake request arrived twice; the second is ignored", "request", wr.ID)
			return
		}
		if !b.nativeRoute(wr) && b.engaged(wr.ID, wr.Agent) {
			<-b.slots
			b.finish(wr.ID, "")
			slog.Warn("wake refused: a command for this agent is still running here",
				"request", wr.ID, "agent", wr.Agent)
			b.refuse(engine.WakeResult{
				ID: wr.ID, Host: b.host,
				Detail: "this machine's bridge is still running a wake command for " + wr.Agent,
			})
			return
		}
	default:
		if !b.admit(wr.ID, false) {
			slog.Warn("a wake request arrived twice; the second is ignored", "request", wr.ID)
			return
		}
		slog.Warn("wake refused: this bridge is already running its bound of wake commands",
			"request", wr.ID, "agent", wr.Agent, "bound", maxConcurrentWakes)
		b.refuse(engine.WakeResult{
			ID: wr.ID, Host: b.host,
			Detail: fmt.Sprintf("this machine's bridge is already running %d wake commands", maxConcurrentWakes),
		})
		return
	}
	go func() {
		defer func() { <-b.slots }()
		b.serve(ctx, wr)
	}()
}

// refuse queues a not-run report, or drops it when the queue is full.
func (b *wakeBridge) refuse(res engine.WakeResult) {
	select {
	case b.reports <- res:
	default:
		slog.Warn("wake refused and the refusal dropped: the hub is sending faster than it takes reports",
			"request", res.ID)
	}
}

// serve runs one wake the hub decided on and reports how it went.
func (b *wakeBridge) serve(ctx context.Context, wr engine.WakeRequest) {
	res, openPending := b.commandResult(ctx, wr)
	// The agent is free BEFORE the hub hears the outcome: a retry the hub
	// sends on reading the report must not find the agent still engaged.
	b.finish(wr.ID, wr.Agent)
	if res.OK {
		slog.Info("woke", "agent", wr.Agent, "harness", wr.Harness, "request", wr.ID)
	} else if res.NativeDelivery != wakeexec.QueueDeferred {
		slog.Warn("wake failed", "agent", wr.Agent, "harness", wr.Harness, "request", wr.ID, "detail", res.Detail)
	}
	if err := b.report(ctx, res); err != nil {
		slog.Warn("the hub did not take the report", "request", wr.ID, "err", err)
		if !res.QueuedInputAt.IsZero() {
			return // the separate open has no admitted receipt
		}
	}
	if !res.QueuedInputAt.IsZero() {
		b.reportQueuedOpen(ctx, wr)
	} else if openPending {
		b.showQueuedThread(wr)
	}
}

func (b *wakeBridge) commandResult(ctx context.Context, wr engine.WakeRequest) (engine.WakeResult, bool) {
	res := engine.WakeResult{ID: wr.ID, Host: b.host}
	appEpoch := b.receivingCodexEpoch(wr)
	var queue wakeexec.QueueObservation
	var outcome wakeexec.NativeOutcome
	res.OK, res.Detail, outcome = b.executeWakeObserved(ctx, wr, func(o wakeexec.QueueObservation) {
		queue = o
	})
	res.NativeDelivery, res.NoRetry = outcome.Disposition, outcome.NoRetry
	if outcome.OK {
		res.CodexAppEpoch = appEpoch
	}
	if outcome.OK && outcome.TurnID != "" && !outcome.TurnOfferedAt.IsZero() {
		res.CodexTurn = &harnessenv.CodexTurnReceipt{ID: outcome.TurnID, OfferedAt: outcome.TurnOfferedAt}
	}
	openPending := res.OK && !outcome.OK
	if openPending && wr.TrackQueueOpen && !wr.NoNavigation &&
		(queue.Admission == "accepted" || queue.Admission == "retained") {
		res.QueuedInputAt = queue.IssuedAt
	}
	return res, openPending
}

func (b *wakeBridge) receivingCodexEpoch(wr engine.WakeRequest) string {
	if wr.Host != b.host || b.observeCodexEpoch == nil || !b.nativeRoute(wr) {
		return ""
	}
	epoch, known := b.observeCodexEpoch()
	if !known {
		return ""
	}
	return epoch
}

// execute is the decision of what to run for one request, and the running
// of it. Returns whether the wake ran, with the reason when it did not.
func (b *wakeBridge) execute(wr engine.WakeRequest) (bool, string) {
	ok, detail, _ := b.executeOutcome(wr)
	return ok, detail
}

func (b *wakeBridge) executeOutcome(wr engine.WakeRequest) (bool, string, wakeexec.NativeOutcome) {
	return b.executeWake(context.Background(), wr)
}

func (b *wakeBridge) executeWake(ctx context.Context, wr engine.WakeRequest) (bool, string, wakeexec.NativeOutcome) {
	return b.executeWakeObserved(ctx, wr, nil)
}

func (b *wakeBridge) executeWakeObserved(
	ctx context.Context, wr engine.WakeRequest, observe func(wakeexec.QueueObservation),
) (bool, string, wakeexec.NativeOutcome) {
	if wr.ReadOnly() {
		return false, "a host observation is read-only", wakeexec.NativeOutcome{NoRetry: true}
	}
	if wr.Host != b.host {
		return false, "the request names host " + wr.Host + " and this bridge is " + b.host, wakeexec.NativeOutcome{}
	}
	if wr.AntigravityBinding != 0 {
		outcome := b.executeAntigravity(ctx, wr)
		return outcome.OK, outcome.Detail, outcome
	}
	x, ok := b.routes[strings.ToLower(wr.Harness)]
	if !ok {
		return false, "this machine has no [wake.exec] entry for harness " + wr.Harness, wakeexec.NativeOutcome{}
	}
	if wr.Thread == "" {
		return false, "no harness thread to resume", wakeexec.NativeOutcome{}
	}
	// COMPOSED HERE, NOT BY THE HUB, which is the same guarantee the fixed
	// sentence used to give and does not need a fixed sentence to give it.
	// The hub sends facts (agent, from, type); this machine writes the words
	// its own command will carry. A hub composing text for a command that
	// delivers text into a harness is the line rule 5 draws, and it is still
	// drawn here: whatever `Notice` a hub sends is discarded.
	notice := wakeexec.Compose(wr.MsgType)
	if wr.Notice != "" && wr.Notice != notice {
		slog.Warn("the hub sent wake text of its own; composing the line locally instead",
			"request", wr.ID, "sent", wr.Notice)
	}
	f := wakeexec.Fields{
		Thread: wr.Thread, Agent: wr.Agent, From: wr.From, MsgType: wr.MsgType,
		Message: wr.Pending.AppendTo(notice), Pending: wr.Pending,
	}
	outcome, handled := b.tryNativeRequest(wr, f, f.Apply(x.Argv))
	if handled {
		return outcome.OK, outcome.Detail, outcome
	}
	if outcome.Disposition == "native_failed" || outcome.Disposition == "unloaded" {
		text, err := b.nativeNotice(wr, f)
		if err != nil {
			return false, "original wake freshness not confirmed; no cold input", wakeexec.NativeOutcome{Disposition: "not_sent"}
		}
		if text == "" {
			return true, "original wake already handled", wakeexec.NativeOutcome{OK: true, Settled: true, Disposition: "settled"}
		}
	}
	var fallback []string
	if len(x.Fallback) > 0 {
		fallback = f.Apply(x.Fallback)
	}
	argv := f.Apply(x.Argv)
	var command wakeexec.CommandOutcome
	if b.run != nil {
		command = b.run(argv, fallback, wr.Agent, wr.CWD, wakeexec.Timeout, wakeexec.Grace)
	} else {
		command = wakeexec.RunCommandsObservedContext(
			ctx, argv, fallback, wr.Agent, wr.CWD, wakeexec.Timeout, wakeexec.Grace, observe)
	}
	return commandWakeOutcome(command, outcome)
}

func commandWakeOutcome(
	command wakeexec.CommandOutcome, outcome wakeexec.NativeOutcome,
) (bool, string, wakeexec.NativeOutcome) {
	if command.Deferred {
		outcome.Disposition = wakeexec.QueueDeferred
		return false, "app queue observation unavailable; recent receipt deferred this attempt", outcome
	}
	if command.NoRetry {
		outcome.NoRetry, outcome.Disposition = true, "command_unknown"
		return false, "wake command acceptance unknown after incomplete output; no automatic retry or fallback", outcome
	}
	if command.OK {
		if outcome.DirectInputUnavailable() {
			outcome.Disposition = wakeexec.QueueOnly
			return true, "queued in the ChatGPT app. Direct input was unavailable. " +
				"Queue admission does not confirm a started turn or read mail.", outcome
		}
		if outcome.Disposition == "unloaded" {
			return true, "thread not loaded in the app; queued until opened", outcome
		}
		if outcome.Disposition == "native_failed" {
			outcome.Disposition = "queued_native_failed"
			return true, "native input not sent; cold queue admitted, not native delivery", outcome
		}
		return true, "", outcome
	}
	return false, "the wake command exited non-zero (the fallback too, when one is configured)", outcome
}

func (b *wakeBridge) tryNativeRequest(
	wr engine.WakeRequest, f wakeexec.Fields, argv []string,
) (wakeexec.NativeOutcome, bool) {
	var offered time.Time
	fresh := func() (string, error) {
		notice, err := b.nativeNotice(wr, f)
		if notice != "" && err == nil {
			offered = time.Now().UTC()
		}
		return notice, err
	}
	out, handled := wakeexec.TryNative(nativeRequestSurface(wr), f, argv, fresh)
	out.TurnOfferedAt = offered
	if !handled && wr.NoNavigation {
		out.NoRetry = true
		out.Detail = "native delivery unconfirmed; archived binding cannot navigate, mail remains stored"
		return out, true
	}
	return out, handled
}

func (b *wakeBridge) nativeRoute(wr engine.WakeRequest) bool {
	x := b.routes[strings.ToLower(wr.Harness)]
	f := wakeexec.Fields{Thread: wr.Thread, Message: wr.Pending.AppendTo(wakeexec.Compose(wr.MsgType))}
	return wakeexec.NativeEligible(nativeRequestSurface(wr), f, f.Apply(x.Argv))
}

// Legacy registrations did not state a surface. Resolve their app origin on
// this host, just as the cold opener does, so a navigation fence preserves
// input to a thread the app already owns. Never infer over an explicit surface.
func nativeRequestSurface(wr engine.WakeRequest) string {
	if wr.NoNavigation && wr.Surface == "" {
		return harnessenv.AppFor(wr.Surface, wr.Harness, wr.Thread)
	}
	return wr.Surface
}

// App visibility is independent of the command outcome already reported to the hub.
func (b *wakeBridge) showQueuedThread(wr engine.WakeRequest) {
	b.showQueuedThreadObserved(wr, b.show, nil)
}

// A queue receipt and a failed open are independent facts about the same
// attempt. Report admission before the bounded app-open attempt.
func (b *wakeBridge) reportQueuedOpen(ctx context.Context, wr engine.WakeRequest) {
	result := "finished"
	if b.openQueuedChatGPT(ctx, wr) {
		result = "failed"
	}
	if err := b.report(ctx, engine.WakeResult{ID: wr.ID, Host: b.host, QueueOpenResult: result}); err != nil {
		slog.Debug("the hub did not take the app-open report", "request", wr.ID, "err", err)
	}
}

func (b *wakeBridge) openQueuedChatGPT(ctx context.Context, wr engine.WakeRequest) bool {
	type openResult struct{ deferred, failed bool }
	results := make(chan openResult, 2)
	shower := b.show
	allow := shower.AllowOpen
	shower.AllowOpen = func(thread string) bool {
		if thread != wr.Thread || allow != nil && !allow(thread) {
			return false
		}
		owed, _ := b.wakeOwed(ctx, wr)
		return owed
	}
	b.showQueuedThreadObserved(wr, shower, func(deferred bool, err error) {
		results <- openResult{deferred, err != nil && !errors.Is(err, harnessenv.ErrAppOpenPairBusy)}
	})
	select {
	case r := <-results:
		if !r.deferred {
			return r.failed
		}
	default:
		return false // another attempt already holds the per-thread open
	}
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	select {
	case r := <-results:
		return r.failed
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

func (b *wakeBridge) showQueuedThreadObserved(
	wr engine.WakeRequest, shower harnessenv.Shower, observe func(bool, error),
) {
	if wr.NoNavigation {
		return
	}
	// Queued. The same step the hub takes for an agent on its own machine,
	// taken here because the app is on this machine: open the thread in
	// the app the agent runs in when the app is not holding it.
	app := harnessenv.AppFor(wr.Surface, wr.Harness, wr.Thread)
	shower.ShowWhenIdle(harnessenv.OpenArgv(app, wr.Thread), wr.Thread, func(opened, deferred bool, err error) {
		if observe != nil {
			observe(deferred, err)
		}
		switch {
		case err != nil:
			slog.Warn("could not open the agent's thread in its app; the message waits there",
				"request", wr.ID, "err", err)
		case deferred:
			slog.Info("waiting briefly for the background app wake lock", "request", wr.ID)
		case opened:
			slog.Info("opened the agent's thread in the app it runs in", "request", wr.ID)
		}
	})
}

// report posts the outcome; the hub accepts a report once, for a request it
// handed out and is still waiting on.
func (b *wakeBridge) report(ctx context.Context, res engine.WakeResult) error {
	body, _ := json.Marshal(res)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.origin+"/api/wake-result", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", b.secret)
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, excerptOf(msg))
	}
	return nil
}

// eachSSEData hands every `data:` line of an event stream to fn, ignoring
// keepalive comments and blank lines, until the stream ends.
func eachSSEData(body io.Reader, fn func(data []byte)) error {
	return eachSSEDataActivity(body, fn, nil)
}

func eachSSEDataActivity(body io.Reader, fn func(data []byte), keepalive func()) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		line := bytes.TrimRight(sc.Bytes(), "\r")
		if keepalive != nil && bytes.Equal(line, []byte(": keepalive")) {
			keepalive()
		}
		data, found := bytes.CutPrefix(line, []byte("data: "))
		if !found {
			continue
		}
		if data = bytes.TrimSpace(data); len(data) > 0 {
			fn(data)
		}
	}
	return sc.Err()
}
