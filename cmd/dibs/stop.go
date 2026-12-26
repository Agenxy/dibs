// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/paths"
)

// selectDaemon picks the one daemon serving dir, and reports how many others
// were deliberately left alone.
//
// Split out from stopDaemon because this is the part that decides which process
// receives a signal, and a mistake here kills somebody else's fleet. It is a
// pure function of the registry so it can be tested without spawning daemons.
func selectDaemon(live []paths.Daemon, dir string) (mine *paths.Daemon, others int, err error) {
	var found []paths.Daemon
	for _, d := range live {
		// An entry we could not decode is always a stranger. IsStranger says so
		// but check Unknown explicitly too: signalling a pid we could not
		// attribute is exactly the mistake this function exists to prevent.
		if d.Unknown || d.IsStranger(dir) {
			others++
			continue
		}
		found = append(found, d)
	}
	switch len(found) {
	case 0:
		return nil, others, nil
	case 1:
		return &found[0], others, nil
	default:
		// The flock makes this impossible; say so rather than picking one.
		return nil, others, fmt.Errorf("%d daemons claim %s, which the directory lock should "+
			"prevent: stop them by pid and report this", len(found), dir)
	}
}

// stop is the verb. It exists separately from stopDaemon so that arguments are
// inspected BEFORE anything is signalled.
//
// `dibs stop --help` stopped the daemon and exited 0. The dispatch ignored
// os.Args[2:] entirely, so asking a destructive command what it does performed
// it, and this is the second time in this CLI: configure.go carries a comment
// about `dibs configure --help` being taken as a directory named "--help".
// Once is a slip; twice is a pattern, so this one refuses anything it does not
// understand rather than assuming an unrecognised argument is harmless.
func stop(args []string) error {
	// TWO passes, and the order matters. Returning as soon as help was seen made
	// the verdict depend on argument ORDER: `dibs stop --help --force` printed
	// help and exited 0, silently accepting a flag that does not exist, while
	// `--force --help` refused it. An argument this command does not understand
	// is a misunderstanding about what it does, and that is worth saying whether
	// or not help was also asked for.
	help := false
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			help = true
		default:
			return fmt.Errorf("`dibs stop` takes no arguments, and %q is not one. "+
				"it stops the daemon for the data directory in DIBS_DIR (or ~/.dibs) "+
				"and nothing else. Refusing rather than guessing, because this is not "+
				"an action to perform on a directory you did not mean", a)
		}
	}
	if help {
		fmt.Println("usage: dibs stop")
		fmt.Print(stopHelp)
		return nil
	}
	return stopDaemonWithRequest(paths.DataDir(), true)
}

const stopHelp = `dibs stop: stop the daemon serving this data directory

  Stops ONLY the daemon registered against DIBS_DIR (default ~/.dibs).
  Other daemons on this machine are left running: Dibs is built so several
  isolated fleets can coexist, and "pkill dibd" ends all of them.

  Sends SIGTERM, so the ledger closes cleanly and claims are released, then
  waits for the process to exit so a replacement can start immediately.

  Stopping something that is not running is not an error.
  A macOS system LaunchDaemon is different: this command refuses before sending
  a signal. Its administrator must bootout the exact system job to prevent
  KeepAlive from restarting it. See docs/HUB-MOVE.md.
`

// stopDaemon stops the daemon serving THIS data directory, and only that one.
//
// The documentation used to say `pkill dibd`, which is wrong in a product
// whose whole design permits several deliberately isolated daemons on one
// machine: a broad kill by name takes down a colleague's fleet, or a scratch
// daemon somebody is mid-debug on, and reports success either way. Running
// agents lose their coordination and nothing tells them why.
//
// The registry already knows which process holds which directory: it is how a
// second daemon is refused, so a precise stop needs no new bookkeeping.
func stopDaemon(dir string) error {
	return stopDaemonWithRequest(dir, false)
}

func stopDaemonWithRequest(dir string, explicit bool) error {
	if err := refuseSystemServiceChange(dir, "dibs stop"); err != nil {
		return err
	}
	live, err := paths.LiveDaemons()
	if err != nil {
		return fmt.Errorf("reading the daemon registry: %w", err)
	}

	d, others, err := selectDaemon(live, dir)
	if err != nil {
		return err
	}
	if d == nil {
		// Not an error. "Stop what is not running" is satisfied.
		fmt.Printf("no daemon is running on %s\n", dir)
		if others > 0 {
			fmt.Printf("  %d other daemon(s) are running on other directories and were left alone\n", others)
		}
		return nil
	}
	proc, err := os.FindProcess(d.PID)
	if err != nil {
		return fmt.Errorf("pid %d from the registry: %w", d.PID, err)
	}
	if explicit {
		if err := paths.RecordCLIStop(d.PID); err != nil {
			slog.Debug("could not record the dibs stop request", "pid", d.PID, "error", err)
		}
	}
	// SIGTERM, not SIGKILL. The daemon closes its ledger and releases its claims
	// on the way out; killing it outright leaves a torn tail for the next start
	// to discard and every claim standing until it times out.
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			fmt.Printf("daemon on %s had already exited\n", dir)
			return nil
		}
		return fmt.Errorf("signalling pid %d: %w", d.PID, err)
	}

	// Wait, so the caller can start a replacement immediately. Without this,
	// `dibs stop && dibd &` races the outgoing process for the flock and the
	// new daemon refuses to start, which reads as a broken command.
	// LONG ENOUGH FOR A REAL SHUTDOWN. Ten seconds was arbitrary and too short:
	// the daemon closes its ledger on the way out, and one that has just replayed
	// thousands of records can take longer than that. Waiting costs nothing and
	// the alternative, below, is an operator told their board is fine while it
	// disappears behind them.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		// Signal 0 tests for existence. An error here means the process is GONE,
		// which is the success we are waiting for: hence returning nil on a
		// non-nil error, which reads backwards and is why it is spelled out.
		//nolint:nilerr // an error from signal 0 means the process is GONE, which
		// is the success this loop waits for. nilerr sees `err != nil` followed by
		// `return nil` and cannot know the error IS the answer.
		if gone := proc.Signal(syscall.Signal(0)) != nil; gone {
			fmt.Printf("stopped dibd (pid %d) on %s\n", d.PID, dir)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	// AND SAY THAT THE SIGNAL LANDED, because it did.
	//
	// This used to read "it is still holding <dir>", which the caller turned
	// into "nothing else was changed". Both are false in the way that matters: a
	// SIGTERM HAS been delivered and the daemon is on its way out. It exited a
	// few seconds after this fired, and because a clean exit is not a crash,
	// launchd's KeepAlive did not bring it back. The board went down and the
	// operator was told it had not.
	return fmt.Errorf("dibd (pid %d) has been sent SIGTERM and has not exited after "+
		"60s. It is shutting down, not ignoring you, so treat it as STOPPING rather "+
		"than running: it will release %s shortly, and nothing will restart it, "+
		"because a clean exit is not a crash. Start it again with `dibd -dir %s`, or "+
		"if it is genuinely wedged: kill -9 %d",
		d.PID, dir, dir, d.PID)
}
