// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/engine"
)

type failedWakeWrite struct{ *httptest.ResponseRecorder }

func (failedWakeWrite) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWakePumpRecordsExitReason(t *testing.T) {
	for _, reason := range []string{"context canceled", "request channel closed", "send failed"} {
		t.Run(reason, func(t *testing.T) {
			trace := &engine.RequestStageTrace{}
			ctx, cancel := context.WithCancel(engine.WithRequestStageTrace(t.Context(), trace))
			defer cancel()
			requests := make(chan engine.WakeRequest, 1)
			rec := httptest.NewRecorder()
			stream := sseStream{w: rec, fl: rec}
			switch reason {
			case "context canceled":
				cancel()
			case "request channel closed":
				close(requests)
			case "send failed":
				stream.w = failedWakeWrite{rec}
				requests <- engine.WakeRequest{ID: 1}
			}
			pumpWake(ctx, stream, requests, nil)
			if !strings.Contains(trace.String(), "wake stream ended: "+reason) {
				t.Fatalf("lost exit reason %q: %s", reason, trace)
			}
		})
	}
}
