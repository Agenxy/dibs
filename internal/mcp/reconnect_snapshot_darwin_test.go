// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procinfo"
)

// The cmd/dibs overlay stalls the ACTUAL native table read for six seconds,
// ignoring cancellation. No prober or HTTP result is replaced by this test.
func TestBridgeObservationNativeSnapshotShutdown(t *testing.T) {
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") != "shutdown" {
		return
	}
	srv, cancel := newServer(t)
	s := srv.Config.Handler.(*Server)
	start, err := procinfo.Start(os.Getpid())
	if err != nil {
		t.Fatal("setup: own native incarnation:", err)
	}
	params := reconnectParams(s, os.Getpid())
	params["_meta"].(map[string]any)[BridgeStartMetaKey] = procinfo.Stamp(start)
	done := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "server/discover", "params": params})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(string(raw)))
		if err != nil {
			done <- err
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		resp, err := srv.Client().Do(req)
		if err != nil {
			done <- err
			return
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			done <- readErr
			return
		}
		var reply struct {
			Result json.RawMessage
			Error  json.RawMessage
		}
		if err = json.Unmarshal(body, &reply); err == nil && (resp.StatusCode != http.StatusOK || len(reply.Result) == 0 || len(reply.Error) != 0) {
			err = fmt.Errorf("native discovery reply HTTP%d: %s", resp.StatusCode, body)
		}
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		raw, err := os.ReadFile(os.Getenv("DIBS_TEST_SNAPSHOT_RECEIPT"))
		s.bridges.mu.Lock()
		active := len(s.bridges.entries) == 1
		s.bridges.mu.Unlock()
		if err == nil && strings.Contains(string(raw), "kernel entered") && active {
			break
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal("setup: native receipt:", err)
		}
		select {
		case <-deadline:
			t.Fatal("setup: MCP bridge observation never entered the hung native read")
		case <-tick.C:
		}
	}
	started := time.Now()
	cancel()
	select {
	case <-s.eng.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("hung kernel prevented bounded daemon shutdown")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("native shutdown lost the actual MCP reply:", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("hung native observer left its request running after shutdown")
	}
	s.bridges.mu.Lock()
	defer s.bridges.mu.Unlock()
	for _, entry := range s.bridges.entries {
		if entry.inFlight {
			t.Fatal("daemon Done left its native completion worker active")
		}
	}
	t.Logf("real native call still hung; daemon joined its bounded observer in %s", time.Since(started))
}
