// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"encoding/binary"
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Both readers consume the SAME real table, not two inventories whose PIDs can
// race. The typed view is x/sys's SysctlKinfoProcSlice decoding operation.
func TestSnapshotScalarReaderMatchesNativeTypedOracle(t *testing.T) {
	raw, err := unix.SysctlRaw("kern.proc.all")
	if err != nil {
		t.Fatal("setup: read real native table:", err)
	}
	if len(raw) == 0 || len(raw)%unix.SizeofKinfoProc != 0 {
		t.Fatalf("setup: real native table has invalid length %d", len(raw))
	}
	rows, err := decodeSnapshot(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	uidOffset := snapshotFieldOffset(4, "Eproc", "Ucred", "Uid")
	if uidOffset < 0 || uidOffset+4 > unix.SizeofKinfoProc {
		t.Fatal("native UID layout changed")
	}
	entry := 0
	foundSelf := false
	for offset := 0; offset < len(raw); offset += unix.SizeofKinfoProc {
		bytes := raw[offset : offset+unix.SizeofKinfoProc]
		typed := (*unix.KinfoProc)(unsafe.Pointer(&bytes[0]))
		// UID is not exposed by Process; verify its scalar ABI independently
		// as an extra layout oracle without adding unused production evidence.
		if uid := binary.NativeEndian.Uint32(bytes[uidOffset : uidOffset+4]); uid != typed.Eproc.Ucred.Uid {
			t.Fatalf("entry %d UID differs: scalar=%d typed=%d", offset/unix.SizeofKinfoProc, uid, typed.Eproc.Ucred.Uid)
		}
		if int(typed.Proc.P_pid) == os.Getpid() {
			foundSelf = true
			if int(typed.Eproc.Ppid) != os.Getppid() || int(typed.Eproc.Ucred.Uid) != os.Geteuid() {
				t.Fatal("known process parent/UID disagrees with native oracle")
			}
		}
		if typed.Proc.P_pid <= 0 || typed.Proc.P_starttime.Sec <= 0 || typed.Proc.P_stat == zombieState {
			continue
		}
		want := Process{
			PID: int(typed.Proc.P_pid), PPID: int(typed.Eproc.Ppid),
			Start: time.Unix(typed.Proc.P_starttime.Sec, int64(typed.Proc.P_starttime.Usec)*1000),
			Comm:  unix.ByteSliceToString(typed.Proc.P_comm[:]),
		}
		if entry >= len(rows) || rows[entry] != want {
			t.Fatalf("entry %d scalar identity differs from typed native oracle", offset/unix.SizeofKinfoProc)
		}
		entry++
	}
	if entry != len(rows) {
		t.Fatalf("scalar reader returned %d rows, typed oracle returned %d", len(rows), entry)
	}
	if !foundSelf {
		t.Fatal("real table omitted the known oracle process")
	}
	t.Logf("same-buffer native oracle checked %d entries, %d live identities", len(raw)/unix.SizeofKinfoProc, entry)
}
