// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package procinfo

import "golang.org/x/sys/unix"

// SessionID reports the POSIX session a live process belongs to. A harness
// that starts a shell tool with setsid gives it a session of its own, so this
// separates a child the harness launched as a server from one a command
// launched, even when the command's shell replaced itself with the child.
func SessionID(pid int) (int, error) {
	if pid <= 0 {
		return 0, ErrUnavailable
	}
	return unix.Getsid(pid)
}
