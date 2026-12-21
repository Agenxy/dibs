// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"errors"
	"io"
	"os"
)

// BackupEnd confirms the reader still points to the writer's ledger and
// returns the last fully written prefix. Call only at a writer boundary.
func (l *Ledger) BackupEnd(reader *os.File) (int64, error) {
	file, ok := l.f.(*os.File)
	if !ok {
		return 0, errors.New("backup requires a file-backed ledger")
	}
	active, err := file.Stat()
	if err != nil {
		return 0, err
	}
	opened, err := reader.Stat()
	if err != nil {
		return 0, err
	}
	if !os.SameFile(active, opened) {
		return 0, errors.New("the board ledger changed before the backup cut")
	}
	return l.f.Seek(0, io.SeekCurrent)
}
