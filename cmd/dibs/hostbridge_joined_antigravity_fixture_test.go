// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "context"

func init() {
	setJoinedWakeDesktop = func(b *wakeBridge, prepare func(context.Context, string, string) (func(context.Context, string) error, error)) {
		b.antigravity = true
		b.prepareAntigravity = prepare
	}
}
