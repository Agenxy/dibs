// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"time"

	"golang.org/x/sys/unix"
)

const nativeSnapshotAttempts = 3

type snapshotInventory struct {
	slot chan struct{}
	read func() ([]byte, error)
}

var darwinSnapshots = &snapshotInventory{
	slot: make(chan struct{}, 1),
	// SysctlRaw does one size/read attempt, unlike KinfoProcSlice's unbounded
	// ENOMEM retry. This boundary is shared by real callers and fault controls.
	read: func() ([]byte, error) { return unix.SysctlRaw("kern.proc.all") },
}

type snapshotOutcome struct {
	rows []Process
	err  error
}

type snapshotLayout struct {
	size, pid, parent, seconds, micros, status, comm int
}

// Derive ABI offsets from the same native type used by x/sys. Read only the
// scalar identity fields; never reinterpret bytes as a struct full of kernel
// pointers. Width and row bounds are validated before any byte is decoded.
// Same-size semantic ABI drift is outside those checks; same-buffer typed and
// known-process native oracle tests guard upgrades, not every possible ABI drift.
var darwinSnapshotLayout = snapshotLayout{
	size:    int(reflect.TypeFor[unix.KinfoProc]().Size()),
	pid:     snapshotFieldOffset(4, "Proc", "P_pid"),
	parent:  snapshotFieldOffset(4, "Eproc", "Ppid"),
	seconds: snapshotFieldOffset(8, "Proc", "P_starttime", "Sec"),
	micros:  snapshotFieldOffset(4, "Proc", "P_starttime", "Usec"),
	status:  snapshotFieldOffset(1, "Proc", "P_stat"),
	comm:    snapshotFieldOffset(17, "Proc", "P_comm"),
}

func snapshotFieldOffset(width uintptr, names ...string) int {
	typeOf := reflect.TypeFor[unix.KinfoProc]()
	var offset uintptr
	for _, name := range names {
		if typeOf.Kind() != reflect.Struct {
			return -1
		}
		field, ok := typeOf.FieldByName(name)
		if !ok {
			return -1
		}
		offset += field.Offset
		typeOf = field.Type
	}
	if typeOf.Size() != width {
		return -1
	}
	return int(offset)
}

func (l snapshotLayout) valid() bool {
	if l.size != unix.SizeofKinfoProc {
		return false
	}
	for _, field := range [][2]int{
		{l.pid, 4}, {l.parent, 4}, {l.seconds, 8}, {l.micros, 4}, {l.status, 1}, {l.comm, 17},
	} {
		if field[0] < 0 || field[0]+field[1] > l.size {
			return false
		}
	}
	return true
}

// A context cannot interrupt an in-flight sysctl. One shared slot bounds the
// abandoned work to ONE call, not one goroutine per timed-out request. Waiting
// callers use the same aggregate budget and receive no previous caller's rows.
func (r *snapshotInventory) snapshot(parent context.Context) ([]Process, error) {
	ctx, cancel := SnapshotBudgetContext(parent)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case r.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-r.slot
		return nil, err
	}
	done := make(chan snapshotOutcome, 1)
	go func() {
		defer func() { <-r.slot }()
		rows, err := r.inventory(ctx)
		done <- snapshotOutcome{rows, err} // capacity one: an absent waiter cannot hold the slot
	}()
	select {
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return result.rows, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *snapshotInventory) inventory(ctx context.Context) ([]Process, error) {
	for range nativeSnapshotAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := r.read()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, unix.ENOMEM) {
			continue // the table grew between size and read, within this fixed attempt bound
		}
		if err != nil {
			return nil, err
		}
		return decodeSnapshot(ctx, raw)
	}
	return nil, fmt.Errorf("process table grew across %d attempts: %w", nativeSnapshotAttempts, unix.ENOMEM)
}

func decodeSnapshot(ctx context.Context, raw []byte) ([]Process, error) {
	l := darwinSnapshotLayout
	if !l.valid() || len(raw)%l.size != 0 {
		return nil, fmt.Errorf("native process table has invalid layout or length %d", len(raw))
	}
	out := make([]Process, 0, len(raw)/l.size)
	for offset := 0; offset < len(raw); offset += l.size {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := raw[offset : offset+l.size]
		process, err := decodeSnapshotProcess(row, l)
		if err != nil {
			return nil, err
		}
		if process.PID != 0 {
			out = append(out, process)
		}
	}
	return out, ctx.Err()
}

func decodeSnapshotProcess(row []byte, l snapshotLayout) (Process, error) {
	var v struct {
		pid, parent, micros int32
		seconds             int64
	}
	// Decode signed native fields as signed values, rather than narrowing
	// unsigned integers or interpreting a buffer as Go pointer-bearing memory.
	for _, field := range [...]struct {
		offset int
		value  any
	}{
		{l.pid, &v.pid}, {l.parent, &v.parent}, {l.seconds, &v.seconds}, {l.micros, &v.micros},
	} {
		if _, err := binary.Decode(row[field.offset:], binary.NativeEndian, field.value); err != nil {
			return Process{}, err
		}
	}
	if v.pid <= 0 || v.seconds <= 0 || row[l.status] == zombieState {
		return Process{}, nil
	}
	return Process{
		PID: int(v.pid), PPID: int(v.parent), Start: time.Unix(v.seconds, int64(v.micros)*1000),
		Comm: unix.ByteSliceToString(row[l.comm : l.comm+17]),
	}, nil
}
