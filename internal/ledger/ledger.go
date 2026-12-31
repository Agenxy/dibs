// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package ledger implements the append-only, hash-chained JSONL event log.
// The ledger IS the persistence, the audit history, and the serial authority:
// line position = serial, line order = total order. Each line carries the
// SHA-256 of the previous raw line, making history tamper-evident. Private
// fields (message bodies, agent tokens) are encrypted with the daemon key
// before writing, so ledger readers see ciphertext while `dibs` (same user)
// can decrypt.
package ledger

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mailhistory"
)

// Line is one ledger record. Prev chains to the SHA-256 hex of the previous
// raw line bytes (hashing bytes-as-written needs no canonicalization).
type Line struct {
	S    uint64    `json:"s"`
	T    time.Time `json:"t"`
	N    string    `json:"n"`
	E    string    `json:"e"`
	Prev string    `json:"prev"`
	Op   *core.Op  `json:"op"`
}

// ledgerFile keeps the native file operations explicit. Open supplies os.File;
// behavioral fixtures can hold a real Sync without replacing Append or wiring
// the history reader by hand.
type ledgerFile interface {
	io.ReadWriteSeeker
	io.ReaderAt
	Sync() error
	Close() error
	Truncate(int64) error
}

// Ledger is a single-writer append log. Not safe for concurrent use: the
// engine's single goroutine is the only writer, by design.
type Ledger struct {
	path            string
	f               ledgerFile
	headHash        string
	headSum         [32]byte
	latestOperation time.Time
	box             *Box
	nodeID          string
	mail            *mailhistory.Index
	lastMail        mailhistory.Record
	// readOnly means this handle may not repair what it reads. See OpenReadOnly.
	readOnly bool
	// anchor is the snapshot this ledger continues from, if any.
	anchor   SnapshotHeader
	anchored bool
	// keep is how much ledger history Replay keeps; older lines are folded
	// into the snapshot. Zero keeps everything (KeepHistory).
	keep      time.Duration
	historyAt time.Time // conservative clock for compaction while UTC is unconfirmed
	clock     func() time.Time

	// Derived writer activity: background history yields; the writer never waits.
	historyWriter historyWriterActivity
	// Optional resource-probe callback, installed before Replay.
	onHistoryProgress func(records uint64)

	// OnEvents, if set, receives every event regenerated during Replay.
	OnEvents func([]core.Event)
	// OnRecord receives metadata for successfully applied records. Snapshotted
	// records are absent; callers can inspect Anchor to distinguish that gap.
	OnRecord func(serial uint64, kind string, head string)

	// OnSerialGap, if set, is told when Replay finds the ledger's serial ahead
	// of the replayed state: a serial the writer allocated but never appended.
	// Survivable (see Replay), but never normal: the daemon logs it so a writer
	// bug leaves a trail instead of being silently smoothed over.
	OnSerialGap func(stateSerial, ledgerSerial uint64)

	// OnTornTail, if set, is told when Replay discards a partial final record,
	// the ordinary artifact of a crash between write and fsync.
	//
	// Dropping it is correct: the daemon died before it could answer the caller,
	// so nobody was ever told that op succeeded. Doing it SILENTLY is not.
	// Replay truncates the file to remove the fragment, which is the one place
	// in this system where reading the ledger writes to it, and the log said
	// only "ledger replayed ops=7": indistinguishable from a board that always
	// had seven. By the standard OnSerialGap already sets ("a silent resync
	// would hide the next writer bug completely"), a torn tail earns a line too,
	// and more so, because this one destroys bytes.
	OnTornTail func(bytes int, atOffset int64)
}

const genesis = ""

// MaxRecordBytes bounds NEW encoded JSON records INCLUDING the final newline.
// Readers remain unbounded: released writers could write larger legacy lines.
const MaxRecordBytes = core.MaxLedgerRecordBytes

// Open opens (creating if needed) the ledger at path.
func Open(path, nodeID string, box *Box) (*Ledger, error) {
	// #nosec G304 -- `path` is the daemon's own ledger inside its data directory,
	// chosen by the operator via -dir/DIBS_DIR. Refusing it means refusing to run.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	key, err := box.historyCursorKey()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Ledger{path: path, f: f, headHash: genesis, box: box, nodeID: nodeID, mail: mailhistory.New(key)}, nil
}

// OpenReadOnly opens an EXISTING ledger for inspection and nothing else.
//
// `dibd -check` replays a board to answer whether this build could take over
// from the daemon now running, and `dibs upgrade` runs it BEFORE the cutover,
// which means while the old daemon may still be serving. It used the ordinary
// Open, so a question about the board could repair the board: O_CREATE made a
// ledger where there was none, and Replay truncated a torn final line, which is
// the record the running daemon was in the middle of writing.
//
// A read-only handle cannot do either. A torn tail is REPORTED through
// OnTornTail and left exactly as found, because repairing it belongs to the
// process that owns the file. Found by a pre-release review, which reproduced
// both the created files and a ledger truncated to zero bytes while the command
// reported success.
func OpenReadOnly(path, nodeID string, box *Box) (*Ledger, error) {
	// #nosec G304 -- the daemon's own ledger inside its data directory.
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open ledger read-only: %w", err)
	}
	key, err := box.historyCursorKey()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Ledger{
		path: path, f: f, headHash: genesis, box: box, nodeID: nodeID, readOnly: true, mail: mailhistory.New(key),
	}, nil
}

// Replay folds every ledger line into st, truncating a torn tail if the last
// write was interrupted. Returns the number of ops replayed.
// OnEvents, if set, receives every event regenerated during Replay. The engine
// uses it to rebuild its event ring, so an agent's cursor survives a daemon
// restart. Without it the ring starts empty and the floor jumps to whatever
// serial the daemon happened to restart at: invalidating every cursor in the
// fleet, which is exactly what happened during a day of rebuilds.
func (l *Ledger) Replay(st *core.State) (int, error) {
	return l.replay(st, nil)
}

// visit receives each authenticated retained operation before Apply can
// normalize it. Compacted records are represented by the snapshot instead.
func (l *Ledger) replay(st *core.State, visit func(Line) error) (int, error) {
	if _, err := l.f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if l.mail != nil {
		l.mail.BeginReplay()
	}
	anchor, anchored, err := l.loadSnapshot(st)
	if err != nil {
		return 0, err
	}
	r := bufio.NewReaderSize(l.f, 1<<20)
	var off, validOff, prefixEnd int64
	prev := genesis
	var prevSum [32]byte
	if anchored {
		prev, prevSum = anchor.Head, anchorSum(anchor.Head)
	}
	skipping := false // a full ledger beside a newer snapshot: an interrupted compaction
	n, fileLines := 0, uint64(0)
	var lastT, latestOperation time.Time
	cutoff, compacting := l.compactionCutoff()
	captured, sawOlder := false, false
	capture := func(at int64) error {
		h := SnapshotHeader{Serial: st.Serial, Head: prev, Node: st.NodeID, Created: l.compactionNow()}
		h = snapshotHeaderForState(h, st)
		if err := writeSnapshot(snapshotPath(l.path), h, st, l.box); err != nil {
			return fmt.Errorf("snapshot at serial %d: %w", st.Serial, err)
		}
		anchor, anchored, captured = h, true, true
		prefixEnd, fileLines = at, 0
		return nil
	}
	for {
		raw, err := r.ReadBytes('\n')
		if len(raw) > 0 && err == nil {
			line := raw[:len(raw)-1]
			var rec Line
			if jsonErr := json.Unmarshal(line, &rec); jsonErr != nil {
				return n, fmt.Errorf("ledger corrupt at offset %d (serial ~%d): %w", off, st.Serial+1, jsonErr)
			}
			if anchored && off == 0 && rec.Prev == genesis && anchor.Head != genesis {
				skipping, prev = true, genesis
			}
			if skipping {
				if rec.Prev != prev {
					return n, fmt.Errorf("hash chain broken at serial %d before the snapshot", rec.S)
				}
				sum := sha256.Sum256(line)
				prev, prevSum = hex.EncodeToString(sum[:]), sum
				off += int64(len(raw))
				if rec.S == anchor.Serial {
					if prev != anchor.Head {
						return n, fmt.Errorf("ledger line %d does not hash to the snapshot's anchor", rec.S)
					}
					skipping, prefixEnd, validOff = false, off, off
				}
				continue
			}
			if rec.Prev != prev {
				return n, fmt.Errorf("hash chain broken at serial %d: prev %.12q != head %.12q", rec.S, rec.Prev, prev)
			}
			// The first line inside the kept window, with older lines before it:
			// the state now is the board as of the line before, so it becomes
			// the snapshot and everything older can go.
			//
			// "Older lines before it" means lines OLDER THAN THE WINDOW, not
			// merely earlier in the file: a file that already starts inside
			// the window has nothing to fold, and reading any earlier line as
			// older folded one more kept line into the snapshot on every start.
			if compacting && !captured && sawOlder && !rec.T.Before(cutoff) {
				if err := capture(off); err != nil {
					return n, err
				}
			}
			sawOlder = sawOlder || (compacting && rec.T.Before(cutoff))
			// A line can be valid JSON and still carry no op: a truncation that
			// lands on a brace, a hand-edit, a file from something else. Without
			// this the nil reaches DecryptOp and the daemon panics with a stack
			// trace, which is the one output that tells an operator nothing and
			// hides the careful diagnosis waiting further up the caller.
			if rec.Op == nil {
				return n, fmt.Errorf("ledger corrupt at offset %d (serial %d): record carries no op", off, rec.S)
			}
			if decErr := l.box.DecryptOp(rec.Op); decErr != nil {
				return n, fmt.Errorf("decrypt serial %d: %w", rec.S, decErr)
			}
			// A requirement is a reader-format boundary, like the snapshot
			// header. Do not confuse recognizing it with re-running today's
			// admission policy or adding a retroactive rule to core.Apply.
			if core.ReaderRequirement(rec.Op.Kind) {
				for _, feature := range rec.Op.RequiredFeatures {
					if !core.SupportsReaderRequirement(rec.Op.Kind, feature) {
						return n, fmt.Errorf("ledger serial %d requires unsupported reader feature %q; upgrade dibd",
							rec.S, feature)
					}
				}
			}
			if visit != nil {
				if err := visit(rec); err != nil {
					return n, err
				}
			}
			_, replayEvents, applyErr := st.Apply(rec.Op, rec.T)
			if l.OnEvents != nil && len(replayEvents) > 0 {
				l.OnEvents(replayEvents)
			}
			if applyErr != nil {
				return n, fmt.Errorf("replay apply serial %d: %w", rec.S, applyErr)
			}
			// The hash chain above is the integrity guarantee, not this number.
			//
			// A serial that runs AHEAD of the replayed state means the writer
			// allocated a serial it never appended: a hole. That is a writer
			// bug, and it happened: a real board reached serial 566 with 565
			// lines, missing 447, chain fully intact. Treating it as fatal made
			// the daemon refuse to start at all, so a bug that lost nothing
			// permanently destroyed access to everything. Refusing to open a
			// ledger whose chain verifies is the worse failure by far.
			//
			// So resync and carry on, but say so: a gap is worth diagnosing even
			// though it is survivable, and a silent resync would hide the next
			// writer bug completely.
			//
			// BACKWARD is still fatal. rec.S < st.Serial means replay produced
			// MORE transitions than the writer recorded: the state machine and
			// the ledger genuinely disagree about what an op does, and every
			// serial from here on would be wrong.
			if rec.S < st.Serial {
				return n, fmt.Errorf("serial went backwards on replay: state %d, ledger %d "+
					"(the state machine produced transitions the ledger does not record)", st.Serial, rec.S)
			}
			if st.Serial != rec.S {
				if l.OnSerialGap != nil {
					l.OnSerialGap(st.Serial, rec.S)
				}
				st.Serial = rec.S
			}
			sum := sha256.Sum256(line)
			prev = hex.EncodeToString(sum[:])
			prevSum = sum
			if l.OnRecord != nil {
				l.OnRecord(rec.S, rec.Op.Kind, prev)
			}
			off += int64(len(raw))
			validOff = off
			lastT = rec.T
			if latestOperation.Before(rec.T) {
				latestOperation = rec.T
			}
			n++
			fileLines++
			continue
		}
		if errors.Is(err, io.EOF) {
			// A torn final line (no trailing newline / partial JSON) is the
			// expected crash artifact: truncate it and continue.
			if len(raw) > 0 {
				// Reported, never repaired, on a read-only handle: the process
				// that owns the file is the one entitled to change it, and here
				// that may be a daemon still serving. See OpenReadOnly.
				if l.readOnly {
					if l.OnTornTail != nil {
						l.OnTornTail(len(raw), validOff)
					}
					break
				}
				if err := l.f.Truncate(validOff); err != nil {
					return n, fmt.Errorf("truncate torn tail: %w", err)
				}
				if l.OnTornTail != nil {
					l.OnTornTail(len(raw), validOff)
				}
			}
			break
		}
		if err != nil {
			return n, err
		}
	}
	if skipping {
		return n, fmt.Errorf("the ledger ends at serial %d, before its snapshot's serial %d", st.Serial, anchor.Serial)
	}
	if compacting && !captured && validOff > prefixEnd && lastT.Before(cutoff) {
		if err := capture(validOff); err != nil { // every line is older than the window
			return n, err
		}
	}
	l.headHash = prev
	l.headSum = prevSum
	l.anchor, l.anchored = anchor, anchored
	if latestOperation.IsZero() && anchored {
		// A legacy fully folded snapshot has no operation timestamps
		// left to read. Its creation time is the surviving boot floor.
		latestOperation = anchor.Created
	}
	l.latestOperation = latestOperation
	if prefixEnd > 0 && !l.readOnly {
		// Finish the compaction that was interrupted after its snapshot was
		// written: drop the prefix the snapshot already holds.
		if err := l.dropPrefix(prefixEnd); err != nil {
			return n, err
		}
		validOff -= prefixEnd
	}
	if _, err := l.f.Seek(0, io.SeekEnd); err != nil {
		return n, err
	}
	if l.mail != nil {
		if prefixEnd > 0 && l.readOnly {
			l.mail.Invalidate() // the file still holds a prefix the history fold would misread
		} else {
			l.configureHistory(st.NodeID, st.Limits, st.Serial, fileLines, validOff)
		}
	}
	return n, nil
}

// loadSnapshot replaces st with the snapshot beside the ledger, if there is
// one, keeping the caller's node and limits: they are this daemon's config.
func (l *Ledger) loadSnapshot(st *core.State) (SnapshotHeader, bool, error) {
	if l.path == "" {
		return SnapshotHeader{}, false, nil
	}
	h, snap, ok, err := readSnapshot(snapshotPath(l.path), l.box)
	if err != nil || !ok {
		return h, ok, err
	}
	if snap.NodeID != st.NodeID {
		return h, false, fmt.Errorf("snapshot belongs to node %q, this ledger to %q", snap.NodeID, st.NodeID)
	}
	limits := st.Limits
	*st = *snap
	st.Limits = limits
	return h, true, nil
}

func anchorSum(head string) [32]byte {
	var sum [32]byte
	b, err := hex.DecodeString(head)
	if err == nil && len(b) == len(sum) {
		copy(sum[:], b)
	}
	return sum
}

// Append writes one op as the record for serial s, fsyncing before return.
// Must be called after the op was applied (serial already assigned).
func (l *Ledger) Append(serial uint64, ts time.Time, op *core.Op) error {
	l.historyWriter.busy.Store(true)
	defer l.historyWriter.busy.Store(false)
	offset, err := l.f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	enc := *op // shallow copy; encryption replaces sensitive fields
	if err := l.box.EncryptOp(&enc); err != nil {
		return err
	}
	rec := Line{S: serial, T: ts, N: l.nodeID, E: op.Kind, Prev: l.headHash, Op: &enc}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if len(line) >= MaxRecordBytes {
		return fmt.Errorf("encoded ledger record is %d bytes including newline (limit %d); "+
			"nothing written: reduce the operation payload and report the writer with `dibs verify`",
			len(line)+1, MaxRecordBytes)
	}
	if _, err := l.f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("ledger append: %w", err)
	}
	if err := l.f.Sync(); err != nil {
		return fmt.Errorf("ledger fsync: %w", err)
	}
	sum := sha256.Sum256(line)
	if l.mail != nil {
		l.recordMail(serial, ts, offset, int64(len(line)+1), l.headSum, sum)
	}
	l.headHash = hex.EncodeToString(sum[:])
	l.headSum = sum
	if wall := ts.UTC(); l.latestOperation.Before(wall) {
		l.latestOperation = wall
	}
	return nil
}

// LatestOperationTime is a writer-side observation, populated by Replay.
func (l *Ledger) LatestOperationTime() time.Time { return l.latestOperation }

// HeadHash returns the current chain head (anchor this externally).
func (l *Ledger) HeadHash() string { return l.headHash }

// Close closes the underlying file.
func (l *Ledger) Close() error { return l.f.Close() }

// Verify walks a ledger file and checks the hash chain without needing the
// daemon key (hashes cover ciphertext). Returns lines checked and head hash.
func Verify(path string) (int, string, error) {
	n, head, _, err := verifyLedger(path)
	return n, head, err
}

// VerifiedSerial returns the last serial in the verified chain or snapshot anchor.
func VerifiedSerial(path string) (uint64, error) {
	_, _, serial, err := verifyLedger(path)
	return serial, err
}

func verifyLedger(path string) (int, string, uint64, error) {
	return verifyLedgerRecords(path, false, nil)
}

func verifyLedgerRecords(path string, ignoreTornTail bool, visit func([]byte) error) (int, string, uint64, error) {
	// #nosec G304 -- operator-supplied ledger path; `dibs verify` exists precisely
	// to be pointed at a file.
	f, err := os.Open(path)
	if err != nil {
		return 0, "", 0, err
	}
	defer func() { _ = f.Close() }()
	// A compacted ledger starts at its snapshot's anchor, which the snapshot's
	// plaintext header states: no key is needed for that either.
	anchor, anchored, err := readSnapshotHeader(snapshotPath(path))
	if err != nil {
		return 0, "", 0, err
	}
	reader := bufio.NewReaderSize(f, 1<<20)
	prev := genesis
	n := 0
	var serial uint64
	for {
		raw, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return n, prev, serial, err
		}
		// Ordinary replay never applies a record without its final newline.
		if len(raw) == 0 || (ignoreTornTail && errors.Is(err, io.EOF)) {
			break
		}
		line := raw
		if raw[len(raw)-1] == '\n' {
			line = raw[:len(raw)-1]
		}
		var rec struct {
			S    uint64 `json:"s"`
			Prev string `json:"prev"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return n, prev, serial, fmt.Errorf("line %d: bad JSON: %w", n+1, err)
		}
		if n == 0 && anchored && rec.Prev == anchor.Head {
			prev = anchor.Head
		}
		if rec.Prev != prev {
			return n, prev, serial, fmt.Errorf("chain broken at serial %d", rec.S)
		}
		if visit != nil {
			if err := visit(raw); err != nil {
				return n, prev, serial, fmt.Errorf("serial %d: %w", rec.S, err)
			}
		}
		sum := sha256.Sum256(line)
		prev = hex.EncodeToString(sum[:])
		serial = rec.S
		n++
	}
	if n == 0 && anchored {
		prev = anchor.Head // every line is folded into the snapshot
		serial = anchor.Serial
	}
	return n, prev, serial, nil
}
