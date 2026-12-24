// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mailhistory"
)

const historyBootstrapChunk = 256

// Frozen boot inputs and a derived scheduling hint cross the serving boundary.
// There is no live State here: the background fold constructs its own objects.
type historyReplay struct {
	file    io.ReaderAt
	box     *Box
	node    string
	limits  core.Limits
	head    mailhistory.Record
	records uint64
	writer  *historyWriterActivity
	// The fold starts where the ledger file does: from the snapshot, and
	// chained to its anchor, when there is one.
	start  func() (*core.State, error)
	anchor string
	// Called on the private builder, before the index can publish Ready.
	onProgress func(records uint64)
}

func (l *Ledger) configureHistory(node string, limits core.Limits, serial, records uint64, end int64) {
	source := &historyReplay{
		file: l.f, box: l.box, node: node, limits: limits, records: records,
		head:   mailhistory.Record{Serial: serial, End: end, Hash: l.headSum},
		writer: &l.historyWriter, onProgress: l.onHistoryProgress,
	}
	if l.anchored {
		path, box := snapshotPath(l.path), l.box
		source.anchor = l.anchor.Head
		source.start = func() (*core.State, error) {
			_, st, ok, err := readSnapshot(path, box)
			if err == nil && !ok {
				err = errors.New("the snapshot this ledger continues from is gone")
			}
			if err != nil {
				return nil, err
			}
			st.Limits = limits
			return st, nil
		}
	}
	l.mail.ConfigureBootstrap(source.head, records, source.run)
}

func (s *historyReplay) run(ctx context.Context, index *mailhistory.Index) error {
	_, last, err := s.fold(ctx, index)
	if err != nil {
		return err
	}
	index.ReplayProjector().Finish(last)
	return nil
}

// The fold returns its private objects only to its caller. Production discards
// them; test callers compare full canonical encodings before releasing them.
func (s *historyReplay) fold(ctx context.Context, index *mailhistory.Index) (*core.State, mailhistory.Record, error) {
	s.reportProgress(0)
	// SectionReader uses ReadAt: the writer's append offset is never changed,
	// and bytes appended after the frozen boot boundary cannot enter this fold.
	input := &historyReader{source: s.file, writer: s.writer, ctx: ctx}
	reader := bufio.NewReaderSize(io.NewSectionReader(input, 0, s.head.End), historyReadBytes)
	shadow := core.NewState(s.node, s.limits)
	if s.start != nil {
		var err error
		if shadow, err = s.start(); err != nil {
			return nil, mailhistory.Record{}, err
		}
	}
	projector := index.ReplayProjector()
	var scratch mailhistory.Snapshot
	var offset int64
	previous := anchorSum(s.anchor)
	var last mailhistory.Record
	for n := uint64(0); n < s.records; n++ {
		if err := ctx.Err(); err != nil {
			return nil, mailhistory.Record{}, err
		}
		if n%historyBootstrapChunk == 0 {
			if err := s.writer.wait(ctx); err != nil {
				return nil, mailhistory.Record{}, err
			}
		}
		raw, err := readHistoryLine(reader)
		if err != nil {
			return nil, mailhistory.Record{}, fmt.Errorf("history bootstrap at record %d: %w", n, err)
		}
		record, err := s.foldRecord(raw, previous, s.anchor, shadow, &scratch, projector, ctx, n, offset)
		if err != nil {
			return nil, mailhistory.Record{}, err
		}
		last, previous, offset = record, record.Hash, record.End
		if (n+1)%historyBootstrapChunk != 0 {
			continue
		}
		s.reportProgress(n + 1)
		projector.Progress(last)
		// Bound runnable work between yields; elapsed time and shadow heap are
		// measured alongside actual writer p99, never assumed harmless.
		runtime.Gosched()
	}
	if offset != s.head.End || previous != s.head.Hash || shadow.Serial != s.head.Serial {
		return nil, mailhistory.Record{}, errors.New("history bootstrap disagrees with the validated boot boundary")
	}
	if s.records%historyBootstrapChunk != 0 {
		s.reportProgress(s.records)
	}
	return shadow, last, nil
}

func (s *historyReplay) reportProgress(records uint64) {
	if s.onProgress != nil {
		s.onProgress(records)
	}
}

func (s *historyReplay) foldRecord(raw []byte, previous [32]byte, anchor string, shadow *core.State,
	scratch *mailhistory.Snapshot, projector *mailhistory.ReplayProjector,
	ctx context.Context, ordinal uint64, offset int64,
) (mailhistory.Record, error) {
	var rec Line
	line := raw[:len(raw)-1]
	if err := json.Unmarshal(line, &rec); err != nil {
		return mailhistory.Record{}, err
	}
	prev := anchor
	if ordinal > 0 {
		prev = hex.EncodeToString(previous[:])
	}
	if rec.Op == nil || rec.Prev != prev {
		return mailhistory.Record{}, errors.New("history bootstrap record or chain is invalid")
	}
	if err := s.box.DecryptOp(rec.Op); err != nil {
		return mailhistory.Record{}, err
	}
	before := mailhistory.Capture(shadow, rec.Op, scratch)
	_, events, err := shadow.Apply(rec.Op, rec.T)
	if err != nil {
		return mailhistory.Record{}, err
	}
	if rec.S < shadow.Serial {
		return mailhistory.Record{}, errors.New("history bootstrap serial went backwards")
	}
	shadow.Serial = rec.S // same survivable forward-gap rule as boot Replay
	sum := sha256.Sum256(line)
	record := mailhistory.Record{
		Serial: rec.S, At: rec.T, Offset: offset, End: offset + int64(len(raw)), Prev: previous, Hash: sum,
	}
	if err := projector.Observe(ctx, ordinal, record, before, shadow, rec.Op, events); err != nil {
		return mailhistory.Record{}, err
	}
	return record, nil
}

// The next read may reuse the buffer: the fold, hash and projector finish
// before that read. Large historical lines keep Replay's behavior, with one
// owned line only when the fixed reader buffer cannot contain it.
func readHistoryLine(reader *bufio.Reader) ([]byte, error) {
	raw, err := reader.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return raw, err
	}
	owned := append([]byte(nil), raw...)
	for errors.Is(err, bufio.ErrBufferFull) {
		raw, err = reader.ReadSlice('\n')
		owned = append(owned, raw...)
	}
	return owned, err
}
