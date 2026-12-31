// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build linux

package engine

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestLocalDesktopWatcherDoesNotPollOnLinux(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			// Use the production watcher with its default observers. The app
			// executable these observers look for is a macOS bundle.
			new(Engine).watchAppRestarts(ctx)
		}()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("the local desktop watcher armed a periodic poll on Linux")
		}
	})
}
