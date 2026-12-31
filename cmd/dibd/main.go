// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Command dibd is the Dibs daemon: one process owning the board state,
// the ledger, the MCP endpoint, and the web UI. Loopback by default; TLS is
// automatic on any reachable address.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/boardconfig"

	"github.com/agenxy/dibs/internal/appfirewall"
	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/clocktrust"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/hostname"
	"github.com/agenxy/dibs/internal/invites"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/liveness"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/logs"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/privatelog"
	"github.com/agenxy/dibs/internal/supgang"
	"github.com/agenxy/dibs/internal/transfer"
	xport "github.com/agenxy/dibs/internal/transport"
	"github.com/agenxy/dibs/internal/web"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--notification-profile" {
		selected, err := paths.SelectDir(false)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"dir": selected.Dir})
		return
	}
	if err := enterAppDaemon(); err != nil {
		fmt.Fprintln(os.Stderr, "dibd:", err)
		os.Exit(1)
	}
	if err := paths.CatchServiceConfig(daemonMain); err != nil {
		fmt.Fprintln(os.Stderr, "dibd:", err)
		os.Exit(1)
	}
}

func daemonMain() {
	if err := run(); err != nil {
		// Multi-line failures go to stderr as themselves.
		//
		// slog escapes newlines into \n, so an explanation written to be read,
		// what went wrong, why it matters, and the one command that resolves
		// it: arrives as a single unreadable blob at exactly the moment
		// somebody needs to read it. Structured logging is right for the running
		// daemon's stream and wrong for its dying words.
		if msg := err.Error(); strings.Contains(msg, "\n") {
			fmt.Fprintf(os.Stderr, "dibd: %s\n", msg)
		} else {
			slog.Error("dibd", "err", err)
		}
		os.Exit(1)
	}
}

// registerDaemonFlags declares every flag in one place, so the manual can walk
// them rather than repeat them. A flag added here appears in `dibd -man`
// without anybody remembering to document it, which is the only arrangement
// that stays true.
// daemonOpts are the daemon's own flags, declared once so the manual walks the
// same declarations run() parses. A second copy for documentation is a second
// copy that loses.
type daemonOpts struct {
	dir                   *string
	allowParallel         *bool
	addr                  *string
	check                 *bool
	appService            *bool
	publicHost            *string
	publicIP              *string
	ackGuest              *bool
	publicURL             *string
	publicForward         *string
	publicAddr            *string
	acceptACME            *bool
	relocate              *bool
	unfence               *bool
	rekeyData             *string
	rekeyIncident         *string
	requireIncidentFloor  *bool
	incidentCut           *bool
	convertIncidentFloor  *string
	enrollIncCustody      *string
	incidentEnrollmentCut *bool
	prepareIncRestore     *string
	sameComputerRebuild   *bool
	restoreIncFloor       *string
	restoreSource         *string
	custodyEnrollment     *string
	custodianPin          *string
	successorReady        *bool
	enrollSuccessor       *string
	backupSignerCert      *string
	previewHumanBinding   *string
	bindHuman             *string
	humanBindingCut       *string
}

func registerDaemonFlags(fs *flag.FlagSet) (*daemonOpts, *scorerFlags) {
	o := &daemonOpts{
		dir: fs.String("dir", defaultDir(), "data directory"),
		// Two daemons on one machine means two boards, and agents split across
		// them cannot see each other while everything still appears to work.
		// Off by default for that reason; SECURITY.md's isolation advice is the
		// case where you genuinely want it.
		allowParallel: fs.Bool("allow-parallel", false,
			"permit a second dibd on this machine (splits the fleet across two boards; "+
				"intended for isolating agents you do not trust: see SECURITY.md)"),
		addr: fs.String("addr", "",
			"listen address (override; default 127.0.0.1:4777: set a tailnet/LAN IP to serve "+
				"remote agents. TLS is handled automatically; see <dir>/dibs.toml to tune anything)"),
		// The one question an upgrade has to answer BEFORE it stops anything.
		check: fs.Bool("check", false,
			"replay the board at -dir and exit, without serving: answers whether THIS build "+
				"could take over from the daemon now running. `dibs upgrade` runs it first"),
		appService: fs.Bool("app-service", false,
			"macOS bundled service: require its private directory pin; never create a default board when it is missing"),
	}
	fs.Bool("man", false, "write this daemon's manual page (mdoc) to stdout and exit")
	o.publicHost = fs.String("public-host", "",
		"public invitation-only HTTPS hostname (ACME; public port 443 must reach this listener)")
	o.publicIP = fs.String("public-ip", "",
		"explicit assigned global IPv6 for invitation-only TLS; stability is operator-asserted, not measured")
	o.ackGuest = fs.Bool("ack-unverified-guest-client", false,
		"explicitly acknowledge no native guest client is verified yet for the constrained guest CA; required with public-ip")
	o.publicURL = fs.String("public-url", "",
		"public HTTPS origin behind a TLS proxy; invitation-only listener stays on loopback")
	o.publicForward = fs.String("public-forward", "",
		"advertised HTTP loopback origin carried by an operator forward; MCP-only, no HTTP byte transfers")
	o.publicAddr = fs.String("public-addr", "",
		"second listener address (default :443 with public-host, 127.0.0.1:4778 with public-url, "+
			"[public-ip]:4778 with public-ip)")
	o.relocate = fs.Bool("relocate", false,
		"this data directory was copied here from another computer, which is fenced: serve it "+
			"here, and keep the agents of the computer it left as that computer's (docs/STANDBY.md)")
	o.incidentCut = fs.Bool("incident-cut", false, "print a verified cut from an explicitly selected stopped legacy board")
	o.convertIncidentFloor = fs.String("convert-incident-floor", "",
		"convert a stopped legacy board with a receipt measured on the independently verified source")
	registerIncidentRestoreFlags(fs, o)
	registerHumanBindingFlags(fs, o)
	o.requireIncidentFloor = fs.Bool("require-incident-floor", false,
		"require matching outside incident authority before serving this board")
	o.rekeyData = fs.String("rekey-data", "",
		"re-encrypt a stopped board into a new cold directory; requires -dir and -incident")
	o.rekeyIncident = fs.String("incident", "", "incident for -rekey-data: compromised-client or compromised-server")
	o.unfence = fs.Bool("unfence", false,
		"clear the stopped directory's hub fence and exit; first fence the promoted hub (docs/STANDBY.md)")
	o.acceptACME = fs.Bool("acme-accept-terms", false,
		"operator accepts the ACME CA terms for public-host; no automatic acceptance")
	return o, registerScorerFlagsOn(fs)
}

// prepareServingFiles sets up writable profile state for a serving daemon.
// A replay check leaves the directory, certificates and log descriptors alone.
func prepareServingFiles(dir string, appService bool) error {
	var tightening *localtransport.DirectoryTightening
	if localtransport.Supported() {
		prepared, err := localtransport.PrepareDirectory(dir, time.Now())
		if err != nil {
			return err
		}
		tightening = prepared
	}
	if appService || os.Getenv("DIBS_SERVICE_LOG") == "1" || privatelog.Inherited(dir, "dibd.log") {
		appServiceLogs(dir)
	}
	tightenStoredCertificates(dir)
	if tightening != nil {
		slog.Warn("tightened private data directory", "path", dir,
			"old_mode", tightening.FromMode, "new_mode", "0700", "at", tightening.At,
			"notice_error", tightening.NoticeError)
	}
	return nil
}

func replayStartupLedger(led *ledger.Ledger, st *core.State, cfg Config) (int, error) {
	history := cfg.LedgerHistory()
	switch {
	case history <= 0:
	case configuredClockTrust(cfg.Clock):
		led.KeepHistory(history)
	default:
		if err := prepareConservativeHistory(led, st, history); err != nil {
			return 0, err
		}
	}
	return led.Replay(st)
}

func prepareConservativeHistory(led *ledger.Ledger, st *core.State, history time.Duration) error {
	// Read an authenticated ledger before using its date to drop a prefix.
	// The temporary fold emits no startup history and is never served.
	start, timed := clocktrust.Uptime()
	onEvents, onGap := led.OnEvents, led.OnSerialGap
	led.OnEvents, led.OnSerialGap = nil, nil
	_, err := led.Replay(core.NewState(st.NodeID, st.Limits))
	led.OnEvents, led.OnSerialGap = onEvents, onGap
	if err != nil {
		return err
	}
	if latest := led.LatestOperationTime(); !latest.IsZero() {
		if up, ok := clocktrust.Uptime(); ok && timed && up >= start {
			latest = latest.Add(up - start)
		}
		led.KeepHistoryAt(history, latest)
	}
	return nil
}

func logStartupReplay(led *ledger.Ledger, st *core.State, n int, start time.Time, history time.Duration) {
	head := led.HeadHash()
	if len(head) > 12 {
		head = head[:12] + "…"
	} else if head == "" {
		head = "(genesis)"
	}
	slog.Info(
		"ledger replayed", "ops", n, "serial", st.Serial, "took", time.Since(start).Round(time.Millisecond), "head",
		head,
	)
	if snap, ok := led.Anchor(); ok {
		slog.Info("ledger continues from a snapshot; older history is folded into it",
			"snapshot_serial", snap.Serial, "kept", history)
	}
}

func configuredClockTrust(cfg boardconfig.ClockConfig) bool {
	return cfg.TrustsSystem() || clocktrust.Trusted()
}

func setPlatformClockTrust(eng *engine.Engine, cfg boardconfig.ClockConfig) {
	if runtime.GOOS == "linux" {
		eng.SetClockTrust(func() bool { return configuredClockTrust(cfg) })
	}
}

func run() error {
	startedAt := time.Now()
	// `-man` before anything else: it must work with no data directory, no
	// configuration and no daemon, which is how somebody reads a manual.
	if wantsMan() {
		return manCmd(manArgs())
	}
	if _, err := paths.SelectDir(false); err != nil {
		return err
	}
	opts, scorer := registerDaemonFlags(flag.CommandLine)
	dir, allowParallel, addr, check := opts.dir, opts.allowParallel, opts.addr, opts.check
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		return err
	}
	if handled, err := runOfflineDaemonCommand(flag.CommandLine, opts); handled {
		return err
	}
	if *opts.appService {
		if runtime.GOOS != "darwin" {
			return errors.New("-app-service is the macOS bundled service mode")
		}
		selected, err := paths.SelectDir(true)
		if err != nil {
			return err
		}
		explicitDir := false
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "dir" {
				explicitDir = true
			}
		})
		if explicitDir {
			return errors.New("-app-service reads its directory pin; use DIBS_DIR and dibs configure " +
				"--service to repair the pin instead of -dir")
		}
		*dir = selected.Dir
		if pinned, found, err := paths.PinnedService(); err == nil &&
			found && filepath.Clean(pinned.Dir) == filepath.Clean(selected.Dir) {
			selected = pinned
		}
		servicePath, _ := selected.EffectiveServicePath()
		if err := os.Setenv("PATH", servicePath); err != nil {
			return fmt.Errorf("app service PATH: %w", err)
		}
	}

	if *opts.unfence {
		return unfenceBoard(opts)
	}
	if err := prepareDaemonDirectory(opts); err != nil {
		return err
	}
	cfg, err := loadConfigWithPublicFlags(*dir, opts, flag.CommandLine)
	if err != nil {
		return fmt.Errorf("reading %s/dibs.toml: %w", *dir, err)
	}
	if err := checkPrivateTLSKey(cfg.TLSKey); err != nil {
		return err
	}
	if !*check {
		if err := prepareServingFiles(*dir, *opts.appService); err != nil {
			return err
		}
	}

	// Bounded in-memory log tail: the daemon can answer "what just happened?"
	// without an unbounded file, and the board can show it. Sensitive attrs are
	// redacted at capture, so no copy ever holds a token or a message body.
	logRing := logs.NewRing(2048)
	// DIBS_LOG_DEBUG=1 shows the decisions the daemon makes and does not act
	// on: why a wake was not attempted, which hook resolved to whom. The
	// wake path's refusals are Debug because a healthy board makes many, and
	// a suite that could not see them spent an hour on one. Off by default.
	level := slog.LevelInfo
	if os.Getenv("DIBS_LOG_DEBUG") != "" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(logs.NewHandler(
		slog.NewTextHandler(privatelog.Writer(), &slog.HandlerOptions{Level: level}), logRing,
	)))

	publicCfg, err := resolvePublic(opts)
	if err != nil {
		return err
	}

	for _, retired := range cfg.RetiredWakeSettings {
		slog.Warn(retired.Warning(filepath.Join(*dir, "dibs.toml")))
	}
	// Before the host slot, the listener, and anything else with a side effect.
	// The whole value of this mode is that it can run against a board a
	// different daemon is currently serving.
	if *check {
		return checkReplayMode(*dir, cfg, *addr, *opts.requireIncidentFloor)
	}
	listenAddr, askedScheme, err := resolveListenAddr(*addr, cfg)
	if err != nil {
		return err
	}
	scorer.applyConfig(cfg.Match)

	// Exclusivity, both kinds: this data directory, and this machine.
	release, err := claimHostSlot(listenAddr, askedScheme, *dir, parallelAllowed(*allowParallel))
	if err != nil {
		return err
	}
	defer release()
	nodeID, finishPlacement, limits, err := prepareCheckedBoardStartup(*dir, cfg, opts)
	if err != nil {
		return err
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(*dir, "key"))
	if err != nil {
		return err
	}
	secret, err := loadOrCreateSecret(filepath.Join(*dir, "local.secret"))
	if err != nil {
		return err
	}
	led, err := ledger.Open(filepath.Join(*dir, "ledger.jsonl"), nodeID, box)
	if err != nil {
		return err
	}
	defer func() { _ = led.Close() }()

	st := core.NewState(nodeID, limits)
	start := time.Now()
	// Rebuild the event ring from the ledger as it replays: without this the ring
	// starts empty and the cursor floor jumps to the restart serial, so every
	// polling agent gets E_CURSOR_TOO_OLD after a restart it had no part in.
	var history []core.Event
	led.OnEvents = func(evs []core.Event) { history = append(history, evs...) }
	// A gap is survivable and the board opens anyway, but it means some earlier
	// writer allocated a serial it never appended. Say so once per gap, at WARN,
	// so the trail exists the next time somebody asks why serials skip.
	led.OnSerialGap = func(state, ledger uint64) {
		slog.Warn("ledger serial gap: a serial was allocated but never written; "+
			"resyncing and continuing (the hash chain is intact)",
			"state", state, "ledger", ledger)
	}
	// The expected artifact of a crash mid-append, and safe to discard: the
	// daemon never answered the caller, so nothing was promised. Reported
	// anyway, because a repeat means writes are being lost for some other
	// reason and the only evidence is this line.
	led.OnTornTail = func(bytes int, at int64) {
		slog.Warn("discarded a partial final ledger record: the previous run was "+
			"interrupted mid-write; the op it described was never acknowledged to "+
			"anyone and the hash chain is intact",
			"bytes", bytes, "offset", at)
	}
	// Before the fold, not after it. A ledger from an older release can replay
	// perfectly and still be wrong: see oldVocabularyFailure.
	if old := oldVocabularyFailure(*dir); old != nil {
		return old
	}
	startupCut, err := prepareUpgradeStartup(*dir, nodeID, led, limits)
	if err != nil {
		return err
	}
	n, err := replayStartupLedger(led, st, cfg)
	if err != nil {
		// A record the fold refuses is the one failure this daemon cannot shrug
		// off: state IS the ledger, so a line that will not apply means every
		// line after it describes a board that can no longer be reconstructed.
		// Refusing to start is right: continuing would serve a board that
		// silently disagrees with its own history.
		//
		// What was wrong was saying so in one wrapped Go error and exiting 1. A
		// real board did this (an op accepted live that replay rejected) and the
		// operator was left with `replay: replay apply serial 416: E_AGENT_CLOSED`
		// and no next step at all: a fault with no corrective action, on the one
		// surface where the whole product is unavailable until it is resolved.
		return startupReplayFailure(*dir, err)
	}
	if err := verifyIncidentMode(*dir, st, *opts.requireIncidentFloor); err != nil {
		return err
	}
	if err := boardbackup.CheckRestoreCut(*dir, nodeID, st.Serial, led.HeadHash()); err != nil {
		return err
	}
	logStartupReplay(led, st, n, start, cfg.LedgerHistory())

	bs, err := blobstore.New(*dir, box)
	if err != nil {
		return err
	}
	led.OnEvents = nil // replay is done; live events flow through the engine
	eng := engine.New(st, led, liveness.New(), history)
	setPlatformClockTrust(eng, cfg.Clock)
	eng.SetNativeNotificationProfile(*dir)
	if err := eng.SetHumanPostingStore(*dir); err != nil {
		slog.Warn("human notification recovery unavailable; outstanding asks remain on the board", "err", err)
	}
	eng.SetHintFile(filepath.Join(*dir, "reattach-hints.json"))
	eng.SetAdvisoryFile(filepath.Join(*dir, "scorer-advisories.json"))
	eng.SetRestartWakeFile(filepath.Join(*dir, "wake-receipts.json"))
	// SETTLED BEFORE SERVING. Nothing changes this identity afterwards; see
	// keepAskingSupgang.
	if finishPlacement != nil {
		if err := finishPlacement(); err != nil {
			return err
		}
	}
	identified, adopted := identifyHost(eng, *dir)
	if err := checkHostIsNotDeparted(eng, *dir); err != nil {
		return err
	}
	if err := finishRelocation(*dir, eng.HostID()); err != nil {
		return err
	}
	// Warm the display name asynchronously once relocation has committed.
	// On Darwin its scutil child can carry the board flock between fork and
	// exec, so it must not overlap the relocation crash checkpoints.
	hostname.Current()
	folders := newFolderAccess()
	eng.SetFolderAccess(folders)
	eng.SetBlobs(bs)
	wake, err := wakePolicy(cfg.Wake)
	if err != nil {
		return fmt.Errorf("reading %s/dibs.toml: %w", *dir, err)
	}
	eng.SetWakePolicy(wake)
	if delay, err := cfg.Wake.SenderAlertDelay(); err == nil {
		eng.SetSenderWakeAlertAfter(delay)
	}
	if err := eng.SetFullBoardPolicyDefault(cfg.Limits.FullBoard); err != nil {
		return err
	}
	if window, interval, err := cfg.Wake.AppRestart(); err == nil {
		eng.SetAppRestartDefaults(window, interval,
			cfg.Wake.ResumeAfterAppRestart != "", cfg.Wake.RestartOpenInterval != "")
	}
	// Validate() already refused a malformed value, so this cannot fail here.
	// On unless the operator opted out: see WakeConfig.NoticesWake. A pointer so
	// "unset" and "explicitly false" are distinguishable, which is the whole
	// reason a bool setting with a true default needs one.
	eng.SetNoticesWake(cfg.Wake.NoticesWake == nil || *cfg.Wake.NoticesWake)
	// Same pointer-for-default shape: unset means the documented behaviour,
	// which is that a delivery carries the mail rather than a pointer to it.
	eng.SetMailBodies(cfg.Hooks.MailBodies == nil || *cfg.Hooks.MailBodies)
	// Empty means the default, which SetUnidentifiedPolicy reads as
	// "directory": the value the shipped harnesses need. Validate() has
	// already refused anything that is neither empty nor a known policy.
	eng.SetUnidentifiedPolicy(cfg.Identity.Unidentified)

	// THE FILE FIRST, THEN WHAT AN ADMIN CHANGED SINCE. Recorded through
	// ApplySetting either way, so `configure` with no arguments can say where
	// each value came from: an operator asking "why is this board behaving
	// like that" gets the file or an agent's name, not a shrug.
	for key, v := range map[string]string{
		"wake.extend_turn_for":  cfg.Wake.ExtendTurnFor,
		"identity.unidentified": cfg.Identity.Unidentified,
	} {
		if v != "" {
			eng.ApplySetting(key, v)
		}
	}
	for key, p := range map[string]*bool{
		"wake.notices_wake": cfg.Wake.NoticesWake,
		"wake.sockets":      cfg.Wake.Sockets,
		"hooks.mail_bodies": cfg.Hooks.MailBodies,
	} {
		if p != nil {
			eng.ApplySetting(key, strconv.FormatBool(*p))
		}
	}
	over, oerr := boardconfig.LoadOverrides(*dir)
	if oerr != nil {
		// LOUD, and then carry on with the file's values. A board that refuses
		// to boot over an unreadable overrides file is a board an agent can
		// take down by writing one; a board that ignores it silently is one
		// whose settings say something the operator can read and cannot see
		// applied. So: say so, and run what dibs.toml says.
		slog.Warn("the saved settings could not be read, so the configuration file "+
			"stands on its own", "err", oerr,
			"fix", "delete "+filepath.Join(*dir, boardconfig.OverridesName)+
				" to go back to dibs.toml alone")
	}
	for _, key := range over.Keys() {
		eng.ApplySetting(key, over.Set[key].Value)
	}
	eng.SetSettingStore(func(key, value, by string) error {
		return boardconfig.SaveOverride(*dir, key, value, by)
	})
	eng.SetSocketWakes(cfg.Wake.Sockets == nil || *cfg.Wake.Sockets)
	if retiredStaleReminder(cfg.Wake) {
		slog.Warn("[wake] remind_stale_after is retired and does nothing; you can delete it. " +
			"The daemon now decides liveness from its own evidence: every harness " +
			"lifecycle hook counts as contact, so an agent taking turns is not swept " +
			"dormant and is not asked to announce that it is still there")
	}
	// How to REACH an agent that is not running. Operator's config only: there
	// is no tool, op or admin route that can set this, because it is arbitrary
	// code on this machine and only the person at it may name it.
	if len(cfg.Wake.Exec) > 0 {
		cmds := wakeCommandsFrom(cfg.Wake.Exec)
		eng.SetWakeCommands(cmds)
		slog.Info("the board can deliver to an agent through its harness",
			"harnesses", len(cmds))
	}
	// Where an agent can be MOVED on purpose. Not wake routes: no wake reads
	// this table, and these are the only commands Dibs runs that host an agent.
	if len(cfg.Relocate) > 0 {
		envs := make(map[string]engine.RelocateCommand, len(cfg.Relocate))
		for name, x := range cfg.Relocate {
			envs[name] = engine.RelocateCommand{Argv: x.Argv}
		}
		eng.SetRelocations(envs)
		slog.Info("agents can be relocated to operator-configured environments", "environments", len(envs))
	}
	ctx, stop := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case received := <-signals:
			// The servers close their listeners when this context is cancelled.
			// Write the cause first, while the shutdown is still under our control.
			logOrderlyShutdown(received, startedAt)
			stop()
		case <-ctx.Done():
		}
	}()
	go eng.Run(ctx)
	defer func() {
		stop()
		<-eng.Done() // includes the standing-advice save after its ledgered send
	}()
	if health, err := eng.HumanBindingHealth(ctx); err == nil && health.BlocksActions {
		slog.Warn("operator mailbox requires a binding", "hint", engine.HumanBindingHint)
	}
	// Watches this machine for subagents that have stopped working and tells
	// the agent that spawned them. Its own goroutine: it forks ps, and the
	// writer loop must never wait on a process scan. It reports and never acts.
	// Roles the operator declared. On the admin path, because the daemon IS the
	// admin path. That was not enough on its own: the config names a STRING, and
	// an agent that took the name got the role, which is self-promotion by any
	// other word. The grant now pins the credential of the agent it lands on and
	// closes its window shortly after start. See rolepin.go.
	// The declared names are guarded at ingress before their first grant as
	// well as after: recovery of one of these rows needs its nonce.
	eng.SetPrivilegedNames(append(append([]string{}, cfg.Roles.Coordinator...), cfg.Roles.Admin...))
	// The loop is running now, so the rows this machine already holds can
	// be renamed onto the identity it adopted above.
	renameHost(ctx, eng, adopted)
	keepAskingSupgang(ctx, eng, identified)
	keepDeclaredRolesApplied(ctx, *dir, eng, cfg.Roles)
	// Clears a pid an older build recorded against the operator's own row, which
	// made every restart report them as a dead process. One op, once, and only
	// on a board that already has a human on it.
	eng.RepairHumanProcess(ctx)
	// Tell the coordinator, once, if this machine cannot get a notification in
	// front of the person. Off the boot path: it shells out to the notifier, and
	// the daemon must be answering agents long before anybody asks about
	// notifications.
	go func() {
		reaches, why := notify.Reach()
		eng.CheckReachability(ctx, reaches, why)
	}()
	// After declared roles are applied, so a board configured with a coordinator
	// is not offered a claim it does not need. Asked THROUGH the engine: st is
	// the state the loop now owns, and the goroutine above may be writing to it.
	//
	// DECLARED counts, not merely granted. On a FRESH board the pinned agent has
	// not registered yet, so the pass above grants nothing and HasCoordinator is
	// false: the daemon then minted a generic claim that any same-user agent
	// could read and spend, taking coordinator before the intended identity ever
	// started. Later reconciliation grants the real one and does not demote the
	// opportunist, so the board ends with a coordinator the operator did not
	// choose holding broadcast, eviction and force-release. The claim exists for
	// boards that named nobody; an operator who named somebody has already
	// answered the question it asks.
	installCoordinatorClaim(eng, *dir,
		coordinatorAlreadyDecided(eng.HasCoordinator(ctx), cfg.Roles))
	startSupervision(ctx, eng, cfg.Supervise)
	// Indexing shells out to git across thousands of commits; the daemon must be
	// answering agents long before that finishes, so it lands asynchronously.
	scorer.install(ctx, eng)

	mux := http.NewServeMux()
	// Serving only: -check must never mint or replace a guest signing identity.
	if err := preparePublic(&publicCfg, *dir); err != nil {
		return err
	}
	mcpSrv := mcp.New(eng)
	files := transfer.New(ctx, eng, bs, *dir)
	inviteStore := invites.NewDaemonStore(*dir, eng.AccessTime)
	files.SetInviteStore(inviteStore)
	mcpSrv.SetTransfers(files, "")
	mcpSrv.SetTaskKey(secret) // task ids survive a restart; see mcp/tasks.go
	inviteService := &invites.Service{
		Engine:        eng,
		Store:         invites.Store{Dir: *dir, Clock: eng.AccessTime},
		Policy:        cfg.Invites,
		URL:           publicCfg.URL,
		Mode:          publicCfg.Mode,
		Endpoint:      publicCfg.Endpoint,
		RecoveryNonce: box.GuestRecoveryNonce,
	}
	mcpSrv.SetInvites(inviteService)
	mux.Handle("/mcp", mcpSrv)
	ws, err := web.New(eng)
	if err != nil {
		return err
	}
	ws.Register(mux)
	registerLogsAPI(mux, logRing)
	registerMatchStatusAPI(mux, eng)
	registerIndexAPI(mux, eng, scorer)
	registerWakeAPI(mux, eng, secret)
	registerHostIdentityAPI(mux, eng.NodeID())
	registerFolderAccessAPI(mux, folders)
	registerAdminAPI(mux, eng)
	links, err := newLinkService(eng, cfg.Link, *dir)
	if err != nil {
		return err
	}
	mux.HandleFunc("POST /api/admin/links", links.admin)
	registerInvitationAPI(mux, inviteService)
	registerTransferStatus(mux, publicCfg)
	if publicCfg.Endpoint != nil {
		registerGuestStatus(mux, publicCfg.Endpoint)
	}

	tr, err := resolveTransport(*dir, listenAddr, askedScheme, cfg)
	if err != nil {
		return err
	}
	gate := newAuthGate(secret, filepath.Join(*dir, "admin.hash"), listenAddr)
	gate.hostCredentials = eng
	gate.boardFingerprint = boardconfig.BoardFingerprint(eng.NodeID())
	gate.SetNames(cfg.Name)
	human := registerHumanAPI(mux, eng, gate, *dir)
	registerNativeHumanAPI(mux, eng, human)
	clients := &localtransport.Clients{}
	registerClientTransports(mux, clients)
	privateMux := reportIncidentProtection(mux, *dir, *opts.requireIncidentFloor)
	privateHandler := clients.Handler(fileRoutes(files, gate.wrap(privateMux)))
	srv := &http.Server{
		Addr: listenAddr, Handler: privateHandler,
		ConnContext: clients.ConnContext, ConnState: clients.ConnState,
		ReadHeaderTimeout: 5 * time.Second,
		// No global write timeout: long-polls and SSE hold connections open.
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	scheme := "http"
	if tr.certFile != "" {
		scheme = "https"
	}
	// BIND FIRST, announce second.
	//
	// ListenAndServe binds and serves in one call, so "dibd up" was logged
	// before anything had been bound, and a port collision then printed a
	// confident success line immediately followed by the failure. That is not
	// cosmetic: it fooled this project's own setup checks twice, which grepped
	// for "dibd up", found it, and proceeded to talk to a DIFFERENT daemon
	// that already held the port. An operator reading a log has the same
	// problem. Nothing claims to be up until the socket is ours.
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return bindFailure(listenAddr, err)
	}
	// AND THE CERTIFICATE, before announcing anything.
	//
	// Binding was made to precede the log for exactly this reason and only
	// solved half of it: ServeTLS loads and validates the pair AFTER Serve is
	// called, so a missing, malformed or mismatched key printed the same
	// confident "dibd up" and then died. `dibd -check` could not catch it
	// either, because validateTLS only checks that both path strings are
	// present. Loading here is the same work ServeTLS would do, done while
	// there is still nothing claiming to be up.
	var tlsPair []tls.Certificate
	if tr.certFile != "" {
		cert, cerr := loadPrivateTLSKeyPair(tr.certFile, tr.keyFile)
		if cerr != nil {
			_ = ln.Close()
			return fmt.Errorf("the TLS certificate and key in %s cannot be used "+
				"together (%w), so this daemon would report itself up and then "+
				"immediately fail every connection. Check that tls_cert and tls_key "+
				"exist, are readable, and are a matching pair; removing both makes "+
				"dibd generate its own", *dir, cerr)
		}
		// AND THAT IT NAMES THIS ADDRESS.
		//
		// Loading proves the key belongs to the certificate. boardconfig checks
		// the hostname too, but only against `addr` in dibs.toml, and `-addr`
		// and DIBS_ADDR both outrank that file: a board with an explicit pair
		// and no configured address passed every check, served TLS here, and was
		// refused by every client on hostname verification. This is the first
		// point where the address is settled, so it is the only place the
		// question can actually be answered.
		if err := certificateNamesListener(cert, listenAddr); err != nil {
			_ = ln.Close()
			return fmt.Errorf("%s: %w", *dir, err)
		}
		tlsPair = []tls.Certificate{cert}
	}
	publicFailure, closePublic, err := startPublic(ctx, publicCfg, *dir, eng, secret, stop, files, inviteStore)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer closePublic()
	if publicCfg.Mode == "loopback-forward" {
		slog.Warn("invitation-only plaintext loopback forward remains exposed to another OS user "+
			"squatting its forwarded port",
			"hint", "the laptop-to-Solis labs-broker ssh -R route carries the invited agent bearer token; "+
				"migrate to verified HTTPS end-to-end through SSH and trust the board CA. "+
				"This route must never carry local coordination credentials")
	}
	localHandler := localBackupHandler(ctx, *dir, cfg, eng, led, bs, privateHandler)
	localFailure, closeLocal, err := startLocalIPC(ctx, *dir, localHandler, clients, stop)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer closeLocal()
	joinFailure, closeJoin, err := startJoin(ctx, cfg.Join, *dir, eng, secret, human, stop)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer closeJoin()
	linkFailure, closeLink, err := links.start(ctx, stop)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer closeLink()
	// Roles are the one part of the config that grants standing privilege, and
	// a typo in an agent name means the grant silently applies to nobody. Saying
	// what it did lets an operator see that from the log rather than by reading
	// the ledger, which is what describeDeclaredRoles was written for and was
	// never called to do.
	up := []any{
		"addr", listenAddr, "node", nodeID, "dir", *dir, "transport", tr.why,
		"mcp", scheme + "://" + listenAddr + "/mcp", "board", scheme + "://" + listenAddr + "/",
	}
	if roles := describeDeclaredRoles(cfg.Roles); roles != "" {
		up = append(up, "roles", roles)
	}
	up = append(up, "hint", "run `dibs web` for a board link, `dibs mcp-config` for the agent config")
	slog.Info("dibd up", up...)
	pruneStartupUpgradeCuts(*dir, nodeID, startupCut, cfg.Clock)
	warnIfTheFirewallWillSwallowThis(listenAddr)
	clientDriftBanners = clientDriftBannerAllowed(runtime.GOOS, *opts.appService)
	go monitorClientDrift(ctx, eng, *dir)
	if mail := led.MailHistory(); mail != nil {
		ln = mail.ServingListener(ctx, ln)
	}
	serve := func() error { return srv.Serve(ln) }
	if len(tlsPair) > 0 {
		// The pair already loaded above, so nothing is read from disk here and
		// there is no second chance for it to fail after the log line.
		srv.TLSConfig = tlsConfigFor(tr, *dir, listenAddr, tlsPair[0])
		serve = func() error { return srv.ServeTLS(ln, "", "") }
	}
	if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	select {
	case err := <-localFailure:
		return err
	case err := <-publicFailure:
		return err
	case err := <-joinFailure:
		return err
	case err := <-linkFailure:
		return err
	default:
	}
	return nil
}

func logOrderlyShutdown(received os.Signal, startedAt time.Time) {
	fields := []any{"signal", received.String(), "version", build.Version}
	now := time.Now()
	if received == syscall.SIGTERM && paths.RecentCLIStop(os.Getpid(), startedAt, now) {
		fields = append(fields, "requested_by", "dibs stop")
	}
	slog.Info("dibd stopping", append(fields, "uptime", now.Sub(startedAt).Round(time.Millisecond))...)
}

// warnIfTheFirewallWillSwallowThis says so when this machine's own firewall
// will drop the connections the line above just invited.
//
// It is placed immediately after "dibd up" deliberately: that line prints a
// board URL, and on a filtered machine the URL does not work. The failure has
// no other symptom on this side. The listening socket is open, the port answers
// a TCP probe, and Accept simply never fires, so an operator reading a healthy
// log goes and looks at the network. Found by deploying Dibs as a hub on a Mac
// with the default firewall settings and losing an afternoon to it.
//
// Loopback is never filtered, so a single-machine board says nothing here.
func warnIfTheFirewallWillSwallowThis(listenAddr string) {
	if xport.IsLoopback(listenAddr) {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	if appfirewall.Check(self) != appfirewall.Blocked {
		return
	}
	slog.Warn("this machine's firewall will not let other computers reach the address above",
		"what", "the macOS Application Firewall is on and dibd is not in its list. "+
			"Connections are not refused: they complete and then hang, so the board looks "+
			"up from here and is unreachable from everywhere else",
		"fix", appfirewall.Fix(self),
		"why_no_prompt", "the firewall asks the person at the keyboard, and a daemon "+
			"installed over ssh has nobody to ask")
}

// firstNonEmpty implements the precedence flag > config file > built-in default.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func defaultDir() string { return paths.DataDir() }

// loadOrCreateNodeID returns the stable node identity (v1 federation tax).
func loadOrCreateNodeID(path string) (string, error) {
	// The node-id file inside the daemon's own data directory.
	// #nosec G304
	b, err := os.ReadFile(path)
	if err == nil && len(b) > 0 {
		return string(b), nil
	}
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	if err := os.WriteFile(path, []byte(id), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// startSupervision begins watching for stalled subagents, unless it is off.
//
// Lifted out of run() because run() had reached its complexity budget, and
// because "is this feature on" is a decision worth reading on its own.
func startSupervision(ctx context.Context, eng *engine.Engine, c liveness.Settings) {
	if c.Off {
		slog.Info("stalled-subagent detection is off",
			"note", "`dibs probe --pid N` still answers on demand")
		return
	}
	go eng.Supervise(ctx, superviseSettings(c))
}

// bindFailure turns a refused port into something the reader can act on.
//
// It used to surface Go's own text and nothing else: "listen tcp
// 127.0.0.1:4777: bind: address already in use". True, and useless. Every other
// error in this project carries the corrective call, and the one an operator is
// most likely to meet on a first run did not.
//
// It does NOT fall back to a free port, and that restraint is the point. Clients
// resolve the daemon from DIBS_ADDR or the default, so a daemon that quietly
// moved is a daemon nobody can find: every agent still starts, every call still
// succeeds against nothing, and the fleet is silently partitioned. That is the
// exact failure Dibs exists to prevent, and it would be self-inflicted.
// Discovering the address from the run registry is what would make a fallback
// safe, and until that exists this says what is wrong and stops.
func bindFailure(listenAddr string, err error) error {
	if !errors.Is(err, syscall.EADDRINUSE) {
		return err
	}
	// The registry knows every dibd on this machine, so name the one holding
	// the port rather than making the reader run lsof.
	if live, lerr := paths.LiveDaemons(); lerr == nil {
		for _, d := range live {
			// Not us. This daemon registers its intended address before it binds,
			// so the first entry matching the port is our own, and reporting it
			// told the reader that dibd was already serving a port nothing was
			// serving. Found by holding the port with a plain socket and reading
			// what came out.
			if d.Addr != listenAddr || d.PID == os.Getpid() {
				continue
			}
			return fmt.Errorf("%s is already served by dibd (pid %d) on %s.\n"+
				"  If that is the daemon you want, it is already up.\n"+
				"  To replace it:   dibs stop\n"+
				"  To run alongside it, on its own port and data directory:\n"+
				"    dibd -allow-parallel -addr 127.0.0.1:4778 -dir %s",
				listenAddr, d.PID, d.Dir, "/path/to/other-data")
		}
	}
	return fmt.Errorf("something other than dibd is listening on %s.\n"+
		"  Choose another port:   dibd -addr 127.0.0.1:4778\n"+
		"  Or find the holder:    lsof -nP -iTCP:%s -sTCP:LISTEN",
		listenAddr, portOf(listenAddr))
}

// portOf is the port half of host:port, for a hint that would read oddly with
// the host still attached.
func portOf(addr string) string {
	if _, port, err := net.SplitHostPort(addr); err == nil {
		return port
	}
	return addr
}

// oldVocabularyFailure explains a ledger written by a release before this one,
// or returns nil if this build can fold what is there.
//
// It reads the LEDGER, not a replay error, and it runs BEFORE the fold. Both are
// load-bearing, for different reasons, and both were wrong when this shipped.
//
// Reading the ledger: the obvious version matched the retired word in the error
// text and would never have fired. `register_lane` no longer matches the
// actor-free cases in Apply, so it falls through to actor resolution and dies as
// E_BAD_TOKEN, an error that never names the kind at all.
//
// Running before the fold: a retired op KIND fails replay, loudly. A retired
// FIELD name fails nothing. The record still applies, with that field silently
// zero, and Replay reports success over a board that is quietly wrong. v0.0.4
// and earlier wrote `lane_kind`; this build reads `agent_kind`, so every
// persistent agent in such a ledger folds back as EPHEMERAL, losing nonce resume
// and coordinator eligibility, and a `sweep` that recorded `dead_lanes` folds
// back having marked nobody dead. That is `state == fold(ledger)` broken with no
// error anywhere to hang a check on, which is why this cannot be gated on one.
// It was found by a persistent agent coming back ephemeral on a real board.
//
// It reads the whole ledger rather than a cheap prefix, because a partial scan
// answers "clean" for a board it has not looked at, and a false clean here is
// the exact failure being prevented. Boot already reads every line to fold it.
//
// DELETE AT 0.1.0, along with the apology. By then nobody carries a 0.0.x ledger
// forward and this is a list of words kept alive by no one remembering what it
// was for.
func oldVocabularyFailure(dir string) error {
	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	word := retiredVocabulary(ledgerPath)
	if word == "" {
		return nil
	}
	return fmt.Errorf("this board was written by an older Dibs, back when an agent was a lane.\n"+
		"  Its records say %q, which this build no longer reads. Some of those\n"+
		"  records would still fold, into a board that disagrees with them: that is\n"+
		"  why this stops here rather than opening something subtly wrong.\n\n"+
		"  If you are an agent reading this, you can fix it:\n"+
		"    mv %s %[2]s.old\n"+
		"  then start dibd again, and TELL YOUR HUMAN the old board was set aside\n"+
		"  and why. Their work is untouched; the coordination history is not.\n\n"+
		"  Sorry: one clean break at 0.0.x beat two later", word, ledgerPath)
}

// retiredOpKinds are op kinds no build after v0.0.4 writes. Replay refuses
// these on its own; they are listed so the refusal can say what happened.
//
// Every word here must be one this build NO LONGER writes. The list shipped
// naming the words it had just been renamed TO: `register`, `check_in`,
// `declare`, because the sweep that renamed the vocabulary rewrote this table
// along with everything else. A guard whose trigger fires on the current
// vocabulary tells a person their perfectly good board is obsolete and to move
// it aside. TestTheRetiredWordsAreRetired is what keeps that from recurring.
var retiredOpKinds = map[string]bool{
	"register_lane": true, "resume_lane": true, "wake_lane": true,
	"ack_board": true, "update_lane": true, "close_lane": true,
	"set_slot": true, "clear_slot": true, "send_message": true,
	"ack_message": true, "prune_lane": true,
}

// retiredOpFields are op FIELD names no build after v0.0.4 writes.
//
// These are the dangerous half. An unknown kind stops the fold; an unknown
// field is simply not read, so the op applies with that field zero and nothing
// reports anything. `lane_kind` is why this exists: every release up to v0.0.4
// wrote it, this build reads `agent_kind`, and the difference is every
// persistent agent on an upgraded board folding back as ephemeral.
var retiredOpFields = map[string]bool{
	"lane":        true, // → agent_id
	"lane_kind":   true, // → agent_kind
	"dead_lanes":  true, // → dead_agents
	"stale_lanes": true, // → stale_agents
	"channel":     true, // → space
}

// retiredVocabulary reports the first retired word in a ledger, or "".
//
// DELETE AT 0.1.0. By then nobody carries a 0.0.x ledger forward and this is a
// list of words kept alive by no one remembering what it was for. The apology
// has a shelf life too.
func retiredVocabulary(ledgerPath string) string {
	f, err := os.Open(ledgerPath) // #nosec G304 -- the daemon's own data directory
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scan.Scan() {
		// Into a map, so a field this build has no struct member for is still
		// visible. Decoding into core.Op is what hides these by construction.
		var rec struct {
			Op map[string]json.RawMessage `json:"op"`
		}
		if json.Unmarshal(scan.Bytes(), &rec) != nil {
			continue
		}
		var kind string
		if raw, ok := rec.Op["kind"]; ok {
			_ = json.Unmarshal(raw, &kind)
		}
		if retiredOpKinds[kind] {
			return kind
		}
		for field := range rec.Op {
			if retiredOpFields[field] {
				return field
			}
		}
	}
	return ""
}

// resolveListenAddr answers what this daemon would bind, and refuses what it
// could not.
//
// SHARED WITH -check, which is the point. `-check` returned before any of this,
// so it proved only that the ledger replays: a malformed -addr or DIBS_ADDR was
// never read at all, and `dibs upgrade` treats a zero exit as licence to stop
// the running daemon. The replacement then failed at bind, and recovery retries
// the same binary rather than the previous one, so a board could go down and
// stay down on a question the check claimed to have answered.
//
// DIBS_ADDR sits between the flag and the config file, because the CLI already
// honours it and a daemon that ignored it silently bound the default instead:
// on a machine already running one, that is a collision reported as "address
// already in use" for an address the operator never named.
//
// A scheme is a CLIENT's grammar, and this is a listen address. DIBS_ADDR may
// carry http:// or https:// because a client needs to say what to speak to a
// remote board; net.Listen takes host:port and answers "too many colons in
// address" after the daemon has announced itself and claimed the host slot.
// The scheme is REMEMBERED rather than merely stripped: removing it made
// net.Listen work and left the transport to be re-inferred from the bare
// address, which is how a daemon told to serve http:// on a LAN address served
// TLS while its clients spoke plaintext.
// certificateNamesListener reports whether an explicit pair is valid for the
// address this daemon is about to serve on.
//
// SPLIT FROM run(), which is the whole daemon and cannot be called from a test.
// The decision is the part worth testing: which addresses are checkable, and
// what happens to a certificate that names none of them.
//
// boardconfig performs the same check against `addr` in dibs.toml, and that is
// not enough, because `-addr` and DIBS_ADDR both outrank the file. A board with
// an explicit pair and no configured address therefore passed every check,
// served TLS, and was refused by every client on hostname verification: the
// silent, total, all-at-once failure the managed path renews to avoid. Here the
// address is settled, so the question can finally be answered.
func certificateNamesListener(cert tls.Certificate, listenAddr string) error {
	host := boardconfig.HostToVerify(listenAddr)
	if host == "" || len(cert.Certificate) == 0 {
		return nil // a wildcard bind serves whatever was dialled; nothing to verify
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return fmt.Errorf("the TLS certificate cannot be parsed (%w)", err)
	}
	if err := leaf.VerifyHostname(host); err != nil {
		// A NAME IS WHAT CLIENTS DIAL. A daemon bound to an interface address
		// whose clients reach it as https://hub.example needs a certificate
		// for hub.example, and the interface IP need not be in it; this
		// refused that deployment at start and at -check. A certificate that
		// names no address but names a host is accepted on an IP listener,
		// because verifying the IP would refuse every correct one; a
		// certificate that names only OTHER addresses is still refused.
		// Found by the pre-release review, round forty.
		if net.ParseIP(host) != nil && len(leaf.DNSNames) > 0 {
			return nil
		}
		return fmt.Errorf("the TLS certificate does not name %s (%w), so this daemon "+
			"would serve it and every client dialling that address would refuse the "+
			"connection. Reissue it for the address this daemon listens on, or remove "+
			"tls_cert and tls_key and let Dibs manage one", host, err)
	}
	return nil
}

func resolveListenAddr(flagAddr string, cfg Config) (listenAddr, askedScheme string, err error) {
	listenAddr = firstNonEmpty(flagAddr, os.Getenv("DIBS_ADDR"), cfg.Addr, "127.0.0.1:4777")
	if scheme, rest, found := strings.Cut(listenAddr, "://"); found {
		switch strings.ToLower(scheme) {
		case "http", "https":
			askedScheme, listenAddr = strings.ToLower(scheme), rest
		default:
			return "", "", fmt.Errorf("DIBS_ADDR=%q names a scheme Dibs does not speak: "+
				"use http:// or https://, or give a bare host:port", listenAddr)
		}
	}
	// The config path is checked by boardconfig; an -addr flag and DIBS_ADDR
	// are not, and they OUTRANK it. Same rule, one place.
	host, port, serr := net.SplitHostPort(listenAddr)
	if serr != nil {
		return "", "", fmt.Errorf("the address to listen on, %q, is not host:port: %w. "+
			"net.Listen is handed this verbatim", listenAddr, serr)
	}
	n, perr := strconv.Atoi(port)
	if perr != nil || n < 1 || n > 65535 {
		return "", "", fmt.Errorf("the address to listen on, %q, has no usable port "+
			"(%q): ports run from 1 to 65535, and net.Listen refuses anything else",
			listenAddr, port)
	}
	_ = host
	return listenAddr, askedScheme, nil
}

// checkTransportUsable answers whether this daemon could serve TLS here,
// WITHOUT creating anything.
//
// resolveTransport is the real path and it generates a certificate when one is
// needed, which is exactly what a check running against somebody else's live
// data directory must not do. So this asks the two questions that can be
// answered by reading: a configured pair has to load, and an auto-managed
// signing identity that EXISTS has to be usable. An absent identity is not a
// fault, because startup will create it.
func checkTransportUsable(dir, listenAddr, askedScheme string, cfg Config) error {
	// ASK THE RESOLVER STARTUP ASKS, with generation refused.
	//
	// This re-derived the decision tree: configured pair, then plaintext, then
	// loopback, then the signing identity. Every branch was a chance to
	// disagree with the real one, and three of them did. `http://` with a
	// configured certificate is refused at startup as a contradiction and
	// passed here on the configured-pair branch. `https://` with
	// insecure_plaintext is refused there and passed here on the plaintext
	// branch. A copy of a decision is a decision that will drift, and this one
	// gates `dibs upgrade` stopping a live daemon.
	//
	// transport.Resolve takes cert generation as a callback, so passing one
	// that refuses turns the real function into a side-effect-free question.
	// That matters: this runs against a directory another daemon is serving,
	// and writing into it is the one thing a check must not do.
	wouldGenerate := false
	_, err := xport.Resolve(cfg.TLSCert, cfg.TLSKey, listenAddr, askedScheme,
		cfg.InsecurePlaintext, func() (string, string, error) {
			wouldGenerate = true
			return "", "", errWouldGenerate
		})
	switch {
	case errors.Is(err, errWouldGenerate) || (err == nil && wouldGenerate):
		// A board that needs a certificate it does not have yet. Whether that
		// is a first run or a damaged identity is the next question.
	case err != nil:
		return fmt.Errorf("this build could rebuild the board at %s, but could not "+
			"serve it: %w\n\n"+
			"  Do NOT stop the daemon now running: this configuration is refused\n"+
			"  at startup, so the replacement would not come up", dir, err)
	default:
		return checkPrivateTLSKey(cfg.TLSKey) // explicit pair, or plaintext: nothing to generate
	}

	caCert := filepath.Join(dir, "tls-ca.pem")
	caKey := filepath.Join(dir, "tls-ca-key.pem")
	certGone, certErr := absent(caCert)
	keyGone, keyErr := absent(caKey)
	if jerr := errors.Join(certErr, keyErr); jerr != nil {
		return fmt.Errorf("this build could rebuild the board at %s, but cannot tell "+
			"whether it holds a signing identity: %w\n\n"+
			"  Do NOT stop the daemon now running. Something is wrong with those\n"+
			"  files that is not simply their absence, and a replacement started\n"+
			"  here may be unable to serve at all", dir, jerr)
	}
	if certGone && keyGone {
		return nil // first run here: startup issues one, and that is not a fault
	}
	// Present, so it has to work. ensureCA reads and refuses; it only writes
	// when BOTH files are absent, which the branch above has already returned
	// for.
	if _, _, cerr := ensureCA(caCert, caKey); cerr != nil {
		return fmt.Errorf("this build could rebuild the board at %s, but could not "+
			"serve it: %w\n\n"+
			"  Do NOT stop the daemon now running. It is serving with an identity\n"+
			"  this check cannot reproduce, and stopping it is what makes that\n"+
			"  visible to every machine that joined", dir, cerr)
	}
	return nil
}

// errWouldGenerate is how the preflight tells transport.Resolve's callback
// apart from a real failure: it means "this board needs a certificate", which
// is a question about the signing identity rather than a fault.
var errWouldGenerate = errors.New("a certificate would be generated")

// checkReplay answers "could this build take over this board", and answers it
// while the board is still being served by somebody else.
//
// It exists because the two ways a Dibs upgrade goes wrong are both invisible
// until the new daemon starts, and by then the old one has been stopped. A rule
// added to core.Apply instead of core.Admit is retroactive, so the fold refuses
// records an older build wrote and accepted; a retired op VOCABULARY does the
// same at a different layer. Either one turns an upgrade into a board that will
// not open, on a machine whose whole fleet was coordinating through it minutes
// earlier. Both have happened here.
//
// Running the check from the NEW binary is the point. `dibs` links its own copy
// of core and could fold the ledger itself, but that measures the CLI's build,
// and the binary the service is about to start is exactly the thing in doubt.
//
// Read-only in the sense that matters: no host slot (so it never collides with
// the running daemon), no listener, no ops, and nothing appended. It opens the
// ledger and the key because folding requires decrypting, and those files
// already exist for any board worth checking.
func checkReplayMode(dir string, cfg Config, flagAddr string, requireIncidentFloor bool) error {
	if err := boardbackup.CheckUpgradeInventory(dir); err != nil {
		return fmt.Errorf("cannot protect this board before upgrade: %w", err)
	}
	return checkReplayBoard(dir, cfg, flagAddr, requireIncidentFloor)
}

func checkReplayBoard(dir string, cfg Config, flagAddr string, requireIncidentFloor bool) error {
	// EVERYTHING STARTUP WOULD REFUSE, not just the ledger.
	//
	// This proved replay and nothing else, while its own message claimed to
	// answer whether the build "could take over". `dibs upgrade` reads a zero
	// exit as licence to stop the running daemon, so a malformed -addr, a
	// malformed DIBS_ADDR, an unloadable configured certificate pair or a
	// damaged signing identity all passed the check, and the fleet went down at
	// a bind or a ServeTLS that nobody had asked about. Recovery then retries
	// the same replacement rather than the previous build, so it stays down.
	//
	// Nothing here writes: `dibs upgrade` runs this against a directory another
	// daemon is still serving.
	listenAddr, askedScheme, err := resolveListenAddr(flagAddr, cfg)
	if err != nil {
		return err
	}
	if err := checkReplayTLS(dir, listenAddr, askedScheme, cfg); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "ledger.jsonl")); err != nil {
		return fmt.Errorf("no board at %s: there is nothing to check", dir)
	}
	// LOAD, never create. This is a question about a board, and asking it must
	// not bring one into being: `dibs upgrade` runs this while the previous
	// daemon may still be serving, so anything written here is written into a
	// live data directory by a process that does not own it. A board missing
	// either file is not a board this build could take over, which is the
	// question, so saying so is the right answer rather than a failure.
	nodeID, err := os.ReadFile(filepath.Join(dir, "node_id")) // #nosec G304 -- the operator's own -dir
	if err != nil || len(nodeID) == 0 {
		return fmt.Errorf("no node_id at %s: this is not a board a daemon has served, "+
			"so there is nothing to check", dir)
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return fmt.Errorf("cannot read the board key at %s: %w", dir, err)
	}
	// Same order as run(): a retired vocabulary folds "successfully" into a
	// board that disagrees with its own records, so it has to be caught first
	// or the check passes on exactly the upgrade it exists to stop.
	if old := oldVocabularyFailure(dir); old != nil {
		return old
	}
	led, err := ledger.OpenReadOnly(filepath.Join(dir, "ledger.jsonl"), string(nodeID), box)
	if err != nil {
		return err
	}
	defer func() { _ = led.Close() }()
	limits, err := applyLimits(cfg.Limits, core.DefaultLimits())
	if err != nil {
		return fmt.Errorf("reading %s/dibs.toml: %w", dir, err)
	}
	st := core.NewState(string(nodeID), limits)
	start := time.Now()
	n, err := led.Replay(st)
	if err != nil {
		return fmt.Errorf("this build cannot rebuild the board at %s: %w\n\n"+
			"  Record %d will not apply. Do NOT stop the daemon now running: it is\n"+
			"  serving a board this binary could not reconstruct, and stopping it is\n"+
			"  what makes that unrecoverable.\n\n"+
			"  Stay on the running build, and report this with `dibs verify %s`",
			dir, err, st.Serial+1, filepath.Join(dir, "ledger.jsonl"))
	}
	if err := verifyIncidentPreflight(dir, st, requireIncidentFloor); err != nil {
		return err
	}
	if os.Getenv(boardbackup.UpgradeCheckEnv) == "1" {
		return json.NewEncoder(os.Stdout).Encode(boardbackup.UpgradeCheck{
			Build: build.Version, Missing: led.MissingReaderFeatures(st),
			Cut: boardbackup.Manifest{
				Version: 1, Node: st.NodeID, At: time.Now().UTC(),
				Serial: st.Serial, Head: led.HeadHash(), Limits: limits,
			},
		})
	}
	fmt.Printf("ok: %s replays %d record(s) to serial %d in %s (%d agent(s), %d space(s))\n",
		build.Version, n, st.Serial, time.Since(start).Round(time.Microsecond),
		len(st.Agents), len(st.Spaces))
	return nil
}

func checkReplayTLS(dir, listenAddr, askedScheme string, cfg Config) error {
	if err := checkTransportUsable(dir, listenAddr, askedScheme, cfg); err != nil {
		return err
	}
	// AND THE CERTIFICATE NAMES THIS LISTENER. Same question startup asks, at
	// the same point: after the address is resolved. boardconfig cannot ask it,
	// because `-addr` and DIBS_ADDR outrank the file it reads, and `dibs
	// upgrade` reads this command's exit status as licence to stop a live
	// daemon.
	if cfg.TLSCert != "" {
		pair, perr := loadPrivateTLSKeyPair(cfg.TLSCert, cfg.TLSKey)
		if perr != nil {
			return fmt.Errorf("the TLS certificate and key in %s cannot be used "+
				"together: %w", dir, perr)
		}
		if err := certificateNamesListener(pair, listenAddr); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	return nil
}

// wantsMan spots `-man` before the flag package parses, because the manual must
// not require a valid data directory or a config file to print.
func wantsMan() bool {
	for _, a := range os.Args[1:] {
		if a == "-man" || a == "--man" {
			return true
		}
	}
	return false
}

// manArgs is everything after -man, so `dibd -man -out dibd.8` works.
func manArgs() []string {
	for i, a := range os.Args[1:] {
		if a == "-man" || a == "--man" {
			return os.Args[i+2:]
		}
	}
	return nil
}

// absent reports whether a path is genuinely not there, and says so when it
// cannot tell.
//
// The distinction is the whole point: "no file" is a first run and is fine,
// while "I could not look" is a reason to stop. Collapsing them is how a
// preflight approves a daemon that cannot start.
func absent(path string) (bool, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		// A DANGLING SYMLINK IS NOT AN ABSENCE.
		//
		// os.Stat follows links, so a link whose target is gone reports
		// ErrNotExist and read as "no signing identity here": a first run. Both
		// halves then looked absent, ensureCA generated a NEW identity, and
		// every machine that had run `dibs trust` was locked out by a daemon
		// that reported itself healthy. That is the silent rotation this file
		// has already refused three other ways, arriving through the one call
		// that could not see the difference. Lstat does not follow.
		if _, lerr := os.Lstat(path); lerr == nil {
			return false, fmt.Errorf("%s is a symlink whose target is missing", path)
		}
		return true, nil
	default:
		return false, err
	}
}

// identifyHost names this computer the way the fleet's address plane does.
//
// When this machine is a Supgang member, its Supgang node id is the host id
// every agent on it is stamped with, the same id a bridge on another machine
// asserts for ITS agents, and the same id doctor and the board show a person.
// Without Supgang the ledger's node id stands in, as it did before, and a
// Supgang that is installed but not initialised is reported in its own words
// rather than silently ignored: one computer answering to two names is the
// defect this replaces, and a daemon that fell back without saying so would
// bring it back the first time somebody reinstalled.
func identifyHost(eng *engine.Engine, dir string) (settled bool, adopted hostAdoption) {
	eng.SetDepartedHosts(departedIDs(dir)...)
	if authority, ok := identifyBoundHost(eng, dir); ok {
		return true, authority
	}
	// A FLEET IDENTITY A BRIDGE WAS TOLD ABOUT MID-BOOT IS ADOPTED HERE.
	// It was recorded in the pending file rather than taken up on the
	// spot, because changing what a running machine answers to splits it
	// (supgang.PendingNodeIDFile). A start is where that transition
	// belongs: nothing is racing, and renameHost moves the rows in the
	// same breath. Round fifty of the pre-release review.
	if id := supgang.PromotePendingNodeID(dir); id != "" {
		slog.Info("adopting the fleet identity a bridge was given while this machine "+
			"was already answering to another", "node", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := supgang.Status(ctx)
	switch {
	case errors.Is(err, supgang.ErrNotInstalled):
		// AND A MACHINE THIS BOARD ALREADY KNOWS BY A NODE ID KEEPS IT.
		// Supgang uninstalled, or a PATH that lost it, is a failed lookup
		// like any other: this returned early and the daemon served under
		// its ledger id while every bridge here kept the remembered
		// Supgang one (cmd/dibs/hostid.go does not special-case absence),
		// so the daemon read its own agents as remote and skipped its own
		// wake commands for them. Nothing to WAIT for, so no retry; the
		// identity stands. Round thirty-one of the pre-release review.
		if remembered := supgang.RememberedNodeID(dir); remembered != "" {
			adopted = adoptIdentity(eng, dir, remembered)
			slog.Info("Supgang is not installed here; this computer keeps the identity it is "+
				"already known by", "node", remembered)
		}
		return true, adopted // nothing to wait for: this machine is not in a fleet
	case err != nil:
		// A FAILED LOOKUP DOES NOT RENAME THIS COMPUTER, and the daemon
		// needs that as much as the bridge does (supgang.NodeIDFile). It
		// used to keep the board's own node id, while every bridge here
		// carried the Supgang one: the fold then read this machine's own
		// agents as remote, so the daemon refused its own local wake
		// commands for them and no host bridge existed to take over. Round
		// twenty-nine of the pre-release review, one round after the same
		// defect was closed on the bridge side.
		if remembered := supgang.RememberedNodeID(dir); remembered != "" {
			adopted = adoptIdentity(eng, dir, remembered)
			slog.Warn("Supgang did not answer; this computer keeps the identity it is already "+
				"known by, and this daemon serves under it until it restarts",
				"node", remembered, "supgang", err.Error())
			return false, adopted
		}
		slog.Info("Supgang is installed and did not identify this computer; agents here are "+
			"stamped with the board's own node id until it answers", "supgang", err.Error())
		return false, adopted
	}
	adopted = adoptIdentity(eng, dir, id.NodeID)
	supgang.RememberNodeID(dir, id.NodeID)
	slog.Info("this computer is a Supgang member; its agents carry that identity",
		"name", id.Name, "node", id.NodeID)
	return true, adopted
}

func identifyBoundHost(eng *engine.Engine, dir string) (hostAdoption, bool) {
	id, err := hostidentity.Preferred(eng.NodeID())
	if err != nil {
		slog.Warn("machine authority unavailable; the daemon is keeping its recorded host identity",
			"err", err, "hint", "run dibs doctor and dibs host bind before relocating")
		id = hostidentity.Retained(dir)
		if id != "" {
			return adoptIdentity(eng, dir, id), true
		}
		return hostAdoption{}, true
	}
	if id == "" {
		return hostAdoption{}, false
	}
	if strings.TrimSpace(os.Getenv(hostidentity.HostOverride)) == "" {
		if err := writeLines(filepath.Join(dir, "host_id"), []string{id}); err != nil {
			slog.Warn("could not record the serving host identity for recovery", "err", err)
		}
	}
	if pending := readTrimmed(filepath.Join(dir, supgang.PendingNodeIDFile)); pending != "" && pending != id {
		slog.Warn("pending Supgang identity differs from the selected host authority", "host", id, "pending", pending)
	}
	return adoptIdentity(eng, dir, id), true
}

// hostAdoption is an identity change this daemon is about to make: the ids
// this computer used to answer to, and the one it answers to now. Empty
// when nothing changed.
type hostAdoption struct {
	previous []string
	now      string
}

// adoptIdentity makes id the identity this daemon serves under: it keeps
// the ids this computer used to answer to recognisable at ingress, and
// reports the rename its caller runs once the loop is up.
//
// EVERY PATH THAT ADOPTS AN ID USES THIS ONE. Rounds thirty-five and
// thirty-six gave the aliases and the rename to the branch where Supgang
// answers, and the two fallback branches adopt the SAME fleet id from the
// remembered file with neither: a bridge here that predates the migration
// still asserts the ledger id, and a daemon that starts while Supgang is
// down or uninstalled reads its agents as another machine's. Two of them
// then hold one path exclusively, which is the split all of this exists to
// prevent. Round thirty-eight of the pre-release review.
func adoptIdentity(eng *engine.Engine, dir, id string) hostAdoption {
	// A bridge started before this restart still asserts one of these, and
	// a row registered under one is this machine's row. The id being
	// adopted is dropped by SetHostAliases, so passing it costs nothing.
	previous := []string{supgang.RememberedNodeID(dir), eng.NodeID()}
	if b, err := os.ReadFile(filepath.Join(dir, "host_id")); err == nil { // #nosec G304 -- the operator's own -dir
		previous = append(previous, strings.TrimSpace(string(b)))
	}
	// A computer this board MOVED from is not a former name of this one:
	// its rows stay its own (relocation.go).
	previous = withoutDeparted(dir, previous)
	eng.SetHostID(id)
	eng.SetHostAliases(previous...)
	// AND THE ROWS AND CLAIMS ALREADY HERE are renamed by the caller, once
	// the loop is running: recognising the old id at ingress fixes what
	// arrives, and the board still holds rows registered under it. Round
	// thirty-six of the pre-release review.
	return hostAdoption{previous: previous, now: id}
}

// renameHost rewrites the rows and claims that carry an id this computer
// used to answer to. One op per id, each a no-op when nothing carries it.
//
// Before the engine serves, on the caller's goroutine: Apply is the loop's,
// so this goes through the ordinary queue and is ledgered like any other
// mutating op, which is what makes replay reproduce the substitution.
func renameHost(ctx context.Context, eng *engine.Engine, adopted hostAdoption) {
	now := adopted.now
	if now == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, was := range adopted.previous {
		if was == "" || was == now {
			continue
		}
		res, err := eng.Do(ctx, &core.Op{Kind: core.OpHostRenamed, HostWas: was, HostNow: now})
		if err != nil {
			slog.Warn("could not rename this computer's existing rows onto its fleet identity; "+
				"they are recognised at ingress meanwhile", "was", was, "now", now, "err", err)
			continue
		}
		if n, _ := res["changed"].(int); n > 0 {
			slog.Info("this computer's existing agents now carry its fleet identity",
				"was", was, "now", now, "agents", n, "claims", res["claims"])
		}
	}
}

// keepAskingSupgang goes on asking after a startup lookup that failed, and
// changes NOTHING about the running daemon: it remembers the answer, so the
// next start is right, and says that a restart would pick it up.
//
// The first version of this called SetHostID from the retry goroutine. Two
// separate defects, one round later: the identity a daemon serves under
// decides which agents are on this machine, so changing it while agents
// hold claims splits the board (rows registered before and after read as
// two computers, and both can take one path exclusively); and the setter
// is a plain field the request path reads, so writing it after the engine
// started is a data race. An identity is settled before serving or not at
// all. Round thirty of the pre-release review.
// The returned channel closes when the retry worker exits.
func keepAskingSupgang(ctx context.Context, eng *engine.Engine, settled bool) <-chan struct{} {
	done := make(chan struct{})
	if settled {
		close(done)
		return done
	}
	serving := eng.HostID()
	go func() {
		defer close(done)
		t := time.NewTicker(identifyRetry)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
			id, err := supgang.Status(lookup)
			cancel()
			if err != nil {
				continue
			}
			// NOT REMEMBERED HERE. Remembering is how every other process
			// on this machine learns the identity, and the running daemon
			// cannot change its own: writing it from the retry meant the
			// next bridge to start read the fleet id while this daemon and
			// every older bridge still answered with the other, which is
			// the split this whole sequence exists to prevent. The daemon
			// that adopts the identity is the one that remembers it, at
			// startup. Round thirty-four of the pre-release review.
			if id.NodeID != serving {
				slog.Warn("Supgang now identifies this computer, and this daemon is serving under "+
					"another id: its agents and the bridges here disagree about which machine they "+
					"are on until it restarts (`dibs upgrade` does)",
					"serving", serving, "supgang", id.NodeID, "name", id.Name)
			}
			return
		}
	}()
	return done
}

// identifyRetry is how often a daemon that could not reach Supgang asks
// again: often enough that a service restart is remembered within a turn
// or two, rare enough to be nothing on a machine where Supgang is simply
// slow. A variable so a test need not wait a minute for one tick.
var identifyRetry = time.Minute
