// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

// machineFile records which computer last served this data directory, as a
// machineid fingerprint. departedFile lists the host ids of computers this
// board has moved away from.
const (
	machineFile  = "machine"
	departedFile = "departed_host_ids"
)

// A COPIED BOARD MUST NOT BECOME THE COMPUTER IT WAS COPIED FROM.
//
// Moving a hub is docs/STANDBY.md's promotion: stop the old daemon, copy the
// whole directory, fence the old machine, start on the new one. Every id the
// directory remembers names the OLD machine (supgang_node_id, host_id, and
// the ledger's node id when the old machine had no Supgang), and
// adoptIdentity treats them as this computer's former names. So the new hub
// renamed every row the old machine's agents held to itself, or, with
// Supgang not answering, served under the old machine's id outright. Either
// way the old machine's agents read as local to the new one: their claims
// compared against this filesystem, and its wake routes went looking for
// threads that live on the other computer. Silently, which is the part that
// is not acceptable (a board that half-reads its state must refuse).
//
// So the directory records the computer it is served on, and a daemon that
// finds itself somewhere else refuses to start until the operator says the
// move is deliberate, with -relocate. That start records the old ids as
// DEPARTED: never adopted, never aliased, so rows carrying them stay the old
// machine's, which rejoins the board as a joined host under that same id.

// errMovedWithoutRelocate is the refusal a moved directory gets.
var errMovedWithoutRelocate = errors.New("this data directory was last served on another computer")

func boardForkRefusal(reason error, hint string) error {
	return fmt.Errorf("%w. Two daemons serving copies of one board fork it, and "+
		"nothing can merge a fork (docs/STANDBY.md). %s", reason, hint)
}

func prepareBoardDirectory(dir string, check, relocate bool) error {
	if err := rejectJoinedDaemon(dir); err != nil {
		return err
	}
	if err := boardbackup.CheckQuarantinedBuild(dir, build.Version); err != nil {
		return err
	}
	if !check {
		if err := boardbackup.CheckRollbackStart(dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if localtransport.Supported() {
		// Validate the directory and config authority before reading config.
		// Upgrade's replay preflight never performs the subsequent tightening.
		if _, err := localtransport.InspectDirectory(dir); err != nil {
			return err
		}
	}
	if err := boardbackup.CheckRestoreStart(dir, relocate && !check); err != nil {
		return err
	}
	if err := checkPendingRelocationStart(dir, relocate && !check); err != nil {
		return err
	}
	return checkFencedBoard(dir)
}

// Repeat both checks under the lock shared with the client-profile publisher.
func checkBoardServingMode(dir string, relocate bool) error {
	if err := rejectJoinedDaemon(dir); err != nil {
		return err
	}
	if err := boardbackup.CheckRollbackStart(dir); err != nil {
		return err
	}
	if err := boardbackup.CheckQuarantinedBuild(dir, build.Version); err != nil {
		return err
	}
	if err := boardbackup.CheckRestoreStart(dir, relocate); err != nil {
		return err
	}
	if err := checkPendingRelocationStart(dir, relocate); err != nil {
		return err
	}
	return checkFencedBoard(dir)
}

func checkFencedBoard(dir string) error {
	const hint = "For deliberate rollback, fence the promoted hub first, then run " +
		"dibd -unfence -dir <restored-dir> before starting the local service"
	fence, err := paths.ReadBoardFence(dir)
	if err != nil {
		return boardForkRefusal(fmt.Errorf("cannot read this data directory's hub fence: %w", err), hint)
	}
	if fence == nil {
		return nil
	}
	reason := fmt.Errorf("this data directory was fenced at serial %d after moving to hub %q at %q (key pin %q)",
		fence.Serial, fence.NodeID, fence.BoardURL, fence.KeyPin)
	return boardForkRefusal(reason, hint)
}

func unfenceBoard(opts *daemonOpts) error {
	if opts.requireIncidentFloor != nil && *opts.requireIncidentFloor {
		return errors.New("-unfence cannot be used with -require-incident-floor; use signed custodian recovery")
	}
	if *opts.check || *opts.relocate || *opts.appService {
		return errors.New("-unfence is an offline rollback action; use dibd -unfence -dir <restored-dir> on its own")
	}
	dir := *opts.dir
	if err := checkPendingRelocationStart(dir, false); err != nil {
		return err
	}
	if err := rejectJoinedDaemon(dir); err != nil {
		return err
	}
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil {
			return err
		}
	}
	unlock, err := lockLegacyUnfence(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := checkPendingRelocationStart(dir, false); err != nil {
		return err
	}
	if err := incidentfloor.CheckLegacyFenceRemoval(dir); err != nil {
		return err
	}
	if err := paths.RemoveBoardFence(dir); err != nil {
		return fmt.Errorf("cannot clear the hub fence at %s; check the restored directory in docs/STANDBY.md: %w", dir, err)
	}
	fmt.Printf("Cleared the hub fence at %s. Start the local service, then run dibs doctor.\n", dir)
	return nil
}

func lockLegacyUnfence(dir string) (func(), error) {
	// A cold copy may omit the lock. Do not create it in a protected copy
	// merely to refuse unfencing. Repeat admission under the actual lock.
	if _, err := os.Lstat(filepath.Join(dir, "lock")); errors.Is(err, os.ErrNotExist) {
		if err := incidentfloor.CheckLegacyFenceRemoval(dir); err != nil {
			return nil, err
		}
	}
	unlock, err := paths.LockBoardDirectory(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot lock %s for rollback; stop its local daemon and retry: %w", dir, err)
	}
	return unlock, nil
}

// Verify relocation authority before opening or replaying the ledger. The
// returned step publishes placement only after replay has been verified.
func prepareBoardStartup(dir string, relocate bool) (string, func() error, error) {
	path := filepath.Join(dir, "node_id")
	var node string
	var err error
	if relocate {
		var data []byte
		data, err = localtransport.ReadPrivateFile(path)
		node = string(data)
		if err != nil || strings.TrimSpace(node) == "" {
			return "", nil, relocationRecoveryError(dir, errors.New("the copied board has no readable node_id"))
		}
	} else {
		node, err = loadOrCreateNodeID(path)
		if err != nil {
			return "", nil, err
		}
	}
	finish, err := prepareRelocation(dir, relocate, node)
	return node, finish, err
}

func prepareRelocation(dir string, relocate bool, ledgerNode string) (func() error, error) {
	pending, err := readPendingRelocation(dir)
	if err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	here := machineid.Fingerprint()
	recorded := readTrimmed(filepath.Join(dir, machineFile))
	if !relocate {
		if pending != nil {
			return nil, relocationRecoveryError(dir, errors.New("relocation is incomplete"))
		}
		return prepareOrdinaryPlacement(dir, here, recorded)
	}
	if here == "" {
		return nil, relocationRecoveryError(dir, hostidentity.ErrNoFingerprint)
	}
	if pending != nil && pending.ToMachine != here {
		return nil, relocationRecoveryError(dir, errors.New("pending relocation belongs to another computer"))
	}
	if pending == nil && recorded == here {
		return nil, fmt.Errorf("-relocate: this data directory has not moved; it was last " +
			"served on this computer. Drop -relocate: it would record this computer's own " +
			"identity as departed")
	}
	intent, identityFile, err := establishRelocationAuthority(dir, ledgerNode, recorded, here, pending)
	if err != nil {
		return nil, err
	}
	return func() error {
		departed, err := applyRelocation(dir, ledgerNode, identityFile, intent)
		if err != nil {
			return err
		}
		slog.Warn("this board has moved to this computer; the computer it left keeps its agents "+
			"under its own id and rejoins as a joined host", "departed", strings.Join(departed, ","))
		return nil
	}, nil
}

func prepareOrdinaryPlacement(dir, here, recorded string) (func() error, error) {
	if here == "" || recorded == here {
		return nil, nil
	}
	if recorded != "" {
		return nil, boardForkRefusal(errMovedWithoutRelocate, "If the old computer is fenced (its "+
			"daemon stopped, its service disabled, its directory moved aside) and the hub is "+
			"moving here on purpose, start once with -relocate. Otherwise start the daemon on "+
			"the computer this directory belongs to")
	}
	return func() error {
		writeMachine(dir, here)
		return nil
	}, nil
}

// departureHostIDs captures the old computer's ids BEFORE any of its files
// are removed. A pending relocation keeps this exact set across interruption.
func departureHostIDs(dir, ledgerNode string, prior []string) ([]string, error) {
	var departed []string
	remembered, err := relocationIdentityFile(dir, supgang.NodeIDFile)
	if err != nil {
		return nil, err
	}
	host, err := relocationIdentityFile(dir, "host_id")
	if err != nil {
		return nil, err
	}
	for _, id := range []string{remembered, host} {
		departed = appendID(departed, id)
	}
	// The initial hub can have rows under the ledger node even after
	// adopting another identity. On later moves the ledger node travels
	// with the ledger and can already belong to a departed computer.
	if !slices.Contains(prior, ledgerNode) {
		departed = appendID(departed, ledgerNode)
	}
	return departed, nil
}

// checkHostIsNotDeparted refuses to serve under an id a computer this board
// moved away from still holds.
func checkHostIsNotDeparted(eng *engine.Engine, dir string) error {
	departed, err := relocationDepartedHosts(dir)
	if err != nil {
		return relocationRecoveryError(dir, err)
	}
	if !slices.Contains(departed, eng.HostID()) {
		return nil
	}
	return fmt.Errorf("this computer has no host identity of its own yet: the only one "+
		"available, %s, belongs to the computer this board moved from. On this computer run "+
		"dibs host bind --from <its-original-profile> before retrying dibd -relocate", eng.HostID())
}

// departedIDs lists the host ids recorded as departed in dir.
func departedIDs(dir string) []string {
	var out []string
	for _, line := range strings.Split(readTrimmed(filepath.Join(dir, departedFile)), "\n") {
		out = appendID(out, line)
	}
	return out
}

// withoutDeparted drops departed ids from ids.
func withoutDeparted(dir string, ids []string) []string {
	departed := departedIDs(dir)
	if len(departed) == 0 {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return slices.Contains(departed, strings.TrimSpace(id))
	})
}

func appendID(ids []string, id string) []string {
	id = strings.TrimSpace(id)
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 G703 -- a file in the operator's own data directory
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeMachine(dir, fingerprint string) {
	if err := writeLines(filepath.Join(dir, machineFile), []string{fingerprint}); err != nil {
		slog.Warn("could not record which computer serves this board", "err", err)
	}
}

// writeLines replaces path whole, through a temporary file and a rename.
func writeLines(path string, lines []string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".new-")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(strings.Join(lines, "\n") + "\n")
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name()) // #nosec G703 -- temporary file created above
		return errors.Join(werr, cerr)
	}
	// #nosec G703 -- temporary file created above.
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		_ = os.Remove(tmp.Name()) // #nosec G703 -- temporary file created above
		return err
	}
	// #nosec G703 -- atomic replacement inside the checked board directory.
	return os.Rename(tmp.Name(), path)
}
