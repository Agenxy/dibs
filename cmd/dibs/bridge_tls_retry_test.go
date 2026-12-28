// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBridgeTimeoutRetryHint(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"send"}}`)
	call := func(t *testing.T, client *http.Client, origin string) (message, hint string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+"/mcp", bytes.NewReader(line))
		if err != nil {
			t.Fatal(err)
		}
		var stdout bytes.Buffer
		forward(client, req, line, &syncWriter{w: bufio.NewWriter(&stdout)}, nil)
		var reply struct {
			ID    int `json:"id"`
			Error struct {
				Message string `json:"message"`
				Data    struct {
					Hint string `json:"hint"`
				} `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil || reply.ID != 7 {
			t.Fatalf("forward did not answer the call: %s (%v)", stdout.Bytes(), err)
		}
		return reply.Error.Message, reply.Error.Data.Hint
	}

	t.Run("handshake timeout", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		hello := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				hello <- err
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			var recordType [1]byte
			if _, err = io.ReadFull(conn, recordType[:]); err == nil && recordType[0] != 22 {
				err = fmt.Errorf("first record type %d, want TLS handshake", recordType[0])
			}
			hello <- err
			// Absorb the ClientHello but never answer it.
			_, _ = io.Copy(io.Discard, conn)
		}()
		transport := &http.Transport{TLSHandshakeTimeout: 300 * time.Millisecond}
		defer transport.CloseIdleConnections()
		message, hint := call(t, &http.Client{Transport: transport, Timeout: 3 * time.Second}, "https://"+listener.Addr().String())
		select {
		case err := <-hello:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("test listener did not receive the TLS handshake")
		}
		if !strings.Contains(message, "TLS handshake timeout") {
			t.Fatalf("expected a TLS handshake timeout, got %q", message)
		}
		if !strings.Contains(hint, "the call was not sent") || !strings.Contains(hint, "repeat the call") ||
			strings.Contains(hint, "may or may not") {
			t.Fatalf("uncompleted handshake did not give safe retry advice: %q", hint)
		}
	})

	t.Run("response timeout after TLS", func(t *testing.T) {
		request := make(chan []byte, 2)
		server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			request <- body
			<-r.Context().Done()
		}))
		defer server.Close()
		transport := server.Client().Transport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = 300 * time.Millisecond
		defer transport.CloseIdleConnections()
		message, hint := call(t, &http.Client{Transport: transport, Timeout: 3 * time.Second}, server.URL)
		select {
		case body := <-request:
			if !bytes.Equal(body, line) {
				t.Fatalf("server did not receive the original call: %q", body)
			}
		default:
			t.Fatal("test server did not receive the call")
		}
		select {
		case <-request:
			t.Fatal("bridge automatically repeated the call")
		default:
		}
		if !strings.Contains(message, "timeout awaiting response headers") ||
			!strings.Contains(hint, "may or may not have been applied") || !strings.Contains(hint, "op_id") ||
			strings.Contains(hint, "the call was not sent") {
			t.Fatalf("response timeout did not preserve uncertainty: %q with hint %q", message, hint)
		}
	})
}
