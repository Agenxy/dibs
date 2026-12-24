// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package testcodexipc is a framed, independently encoded desktop-app fixture.
// It contacts no installed app and records every native input it receives.
package testcodexipc

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Thread is the fixture agent identity.
const Thread = "7c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"

// Server records requests from the real production protocol client.
type Server struct {
	Mode           string // idle, active, no-owner, changed, disconnect, refused, wrong-owner, router-timeout
	BeforeSnapshot func()
	// Owns, when set, answers owner discovery per thread: false is the
	// router's no-client-found, as for a thread the app has not loaded.
	Owns    func(thread string) bool
	socket  string
	t       *testing.T
	mu      sync.Mutex
	inputs  []map[string]any
	follows int
	ended   int
	errors  []error
}

// Start publishes an isolated private socket and removes it at test cleanup.
func Start(t *testing.T, mode string, before func()) *Server {
	t.Helper()
	return start(t, &Server{Mode: mode, BeforeSnapshot: before})
}

// StartWithOwner fixes the discovery callback before the server accepts calls.
func StartWithOwner(t *testing.T, mode string, owns func(string) bool) *Server {
	t.Helper()
	return start(t, &Server{Mode: mode, Owns: owns})
}

func start(t *testing.T, s *Server) *Server {
	t.Helper()
	s.socket = privateHome(t)
	s.listen(t)
	return s
}

// StartRestarting publishes the socket file with nothing accepting on it,
// which is what a restarting app leaves: every dial is refused. Return brings
// the app back at the same path, as a relaunched app recreates its socket.
func StartRestarting(t *testing.T, mode string) *Server {
	t.Helper()
	s := &Server{Mode: mode}
	s.socket = privateHome(t)
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	if err = os.Chmod(s.socket, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	s.t = t
	return s
}

// Return starts accepting at the socket StartRestarting left refusing.
func (s *Server) Return() {
	s.t.Helper()
	if err := os.Remove(s.socket); err != nil {
		s.t.Fatal(err)
	}
	s.listen(s.t)
}

func privateHome(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("measured desktop protocol uses a Unix socket")
	}
	home, err := os.MkdirTemp("", "di-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("CODEX_HOME", home)
	t.Setenv("DIBS_TEST_NATIVE_IPC", "1")
	dir := filepath.Join(home, "ipc")
	if err = os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "ipc.sock")
}

func (s *Server) listen(t *testing.T) {
	t.Helper()
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(s.socket, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.serve(c)
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, err := range s.errors {
			t.Errorf("app fixture failed: %v", err)
		}
	})
}

// Inputs returns submitted native messages.
func (s *Server) Inputs() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.inputs...)
}

// Ended counts connections that submitted an input and then closed. A
// recorded input is not the end of a delivery: the client still reads the
// reply, so a test that stops the engine on Inputs alone can cancel a call
// mid-exchange. Connections without an input (owner checks) are not counted.
func (s *Server) Ended() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// Follows counts stream-follow requests, which fetch full thread history.
func (s *Server) Follows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.follows
}

func (s *Server) serve(c net.Conn) {
	carried := false
	defer func() { s.end(c, carried) }()
	_ = c.SetDeadline(time.Now().Add(25 * time.Second))
	for {
		f, err := read(c)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return
		}
		if err != nil {
			s.recordError(err)
			return
		}
		carried = carried || isInput(f)
		response := s.answer(f)
		if response == nil {
			continue
		}
		if strings.HasPrefix(s.Mode, "large-") && f["method"] == "thread-owner-discovery" {
			snapshot := s.answer(map[string]any{
				"method": "thread-stream-following-changed",
				"params": map[string]any{"following": true, "conversationId": Thread},
			})
			// Injection is unsolicited and must not count as a real follow.
			s.mu.Lock()
			s.follows--
			s.mu.Unlock()
			if err = write(c, snapshot); err != nil {
				s.recordError(err)
				return
			}
		}
		if s.Mode == "disconnect" && f["method"] == "thread-follower-start-turn" {
			return
		}
		if err = write(c, response); err != nil {
			s.recordError(err)
			return
		}
	}
}

// end closes a served connection and counts it when it carried an input.
func (s *Server) end(c net.Conn, carried bool) {
	_ = c.Close()
	if carried {
		s.mu.Lock()
		s.ended++
		s.mu.Unlock()
	}
}

func isInput(f map[string]any) bool {
	m := f["method"]
	return m == "thread-follower-start-turn" || m == "thread-follower-steer-turn"
}

func (s *Server) recordError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errors = append(s.errors, err)
}

func (s *Server) answer(f map[string]any) map[string]any {
	p, _ := f["params"].(map[string]any)
	r := map[string]any{
		"type": "response", "requestId": f["requestId"], "method": f["method"],
		"resultType": "success", "handledByClientId": "owner", "result": map[string]any{},
	}
	switch f["method"] {
	case "initialize":
		r["result"] = map[string]string{"clientId": "dibs-client"}
	case "thread-owner-discovery":
		if s.Mode == "no-owner" {
			return routerError(f, "no-client-found")
		}
		s.ownerResult(r)
		if thread, _ := p["conversationId"].(string); s.Owns != nil && !s.Owns(thread) {
			return routerError(f, "no-client-found")
		}
	case "thread-stream-following-changed":
		s.mu.Lock()
		s.follows++
		s.mu.Unlock()
		if p["following"] != true {
			return nil
		}
		return s.snapshot(p["conversationId"])
	case "thread-follower-start-turn", "thread-follower-steer-turn":
		return s.inputReply(f, r)
	default:
		return nil
	}
	return r
}

// inputReply records a submitted input and answers it as the owner would.
func (s *Server) inputReply(f, r map[string]any) map[string]any {
	if f["method"] == "thread-follower-steer-turn" && s.Mode != "active" && s.Mode != "large-active" &&
		s.Mode != "refused" && s.Mode != "wrong-owner" {
		// Refused before any input reaches the agent, so it is not recorded.
		// The owner's refusal to steer a thread with no running turn, in the
		// router's shape with the thrown message as its code (26.1111.21308).
		p, _ := f["params"].(map[string]any)
		const ended = "Cannot steer conversation %v because its active turn already ended"
		return routerError(f, fmt.Sprintf(ended, p["conversationId"]))
	}
	s.mu.Lock()
	s.inputs = append(s.inputs, f)
	input := len(s.inputs)
	s.mu.Unlock()
	if s.Mode == "router-timeout" {
		return routerError(f, "request-timeout")
	}
	if s.Mode == "refused" {
		r["resultType"], r["error"] = "error", "refused"
	}
	if s.Mode == "wrong-owner" {
		r["handledByClientId"] = "somebody-else"
	}
	if f["method"] == "thread-follower-start-turn" {
		turn := "new-turn"
		if s.Mode == "sequence" {
			turn = "turn-" + strconv.Itoa(input)
		}
		if s.Mode == "active" || s.Mode == "large-active" {
			turn = "prior-turn"
		}
		r["result"] = map[string]any{"result": map[string]any{
			"turn": map[string]string{"id": turn, "status": "inProgress"},
		}}
	} else {
		r["result"] = map[string]any{"result": map[string]string{"turnId": "prior-turn"}}
	}
	return r
}

// routerError is the shape the app's router writes for a request it could
// not route: no method and no handling client (ChatGPT 26.1007.30912).
func routerError(f map[string]any, code string) map[string]any {
	return map[string]any{"type": "response", "requestId": f["requestId"], "resultType": "error", "error": code}
}

func (s *Server) ownerResult(r map[string]any) {
	if s.BeforeSnapshot != nil {
		s.BeforeSnapshot() // historical fixture seam: before the input freshness fence
	}

	r["result"] = map[string]bool{"supportsUntrustedAppInput": s.Mode != "unsupported"}
	if s.Mode == "changed" {
		r["result"] = map[string]string{"changed": "owner metadata"}
	}
}

func (s *Server) snapshot(conversation any) map[string]any {
	status := "idle"
	if s.Mode == "active" || s.Mode == "large-active" {
		status = "active"
	}
	version := 11
	if s.Mode == "changed" {
		version = 12
	}
	turns := []any{map[string]string{"turnId": "prior-turn"}}
	if strings.HasPrefix(s.Mode, "large-") {
		turns = []any{map[string]any{"turnId": "older-turn", "items": []any{
			map[string]string{"type": "agentMessage", "text": strings.Repeat("history ", 1_310_720)},
		}}, map[string]string{"turnId": "prior-turn"}}
	}
	return map[string]any{
		"type": "broadcast", "sourceClientId": "owner", "version": version,
		"method": "thread-stream-state-changed", "params": map[string]any{
			"hostId": "local", "conversationId": conversation, "change": map[string]any{
				"type": "snapshot", "conversationState": map[string]any{
					"id": conversation, "threadRuntimeStatus": map[string]string{"type": status}, "turns": turns,
				},
			},
		},
	}
}

func read(r io.Reader) (map[string]any, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(header[:])
	if n == 0 || n > 1<<20 {
		return nil, errors.New("fixture frame outside bound")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var f map[string]any
	err := json.Unmarshal(b, &f)
	return f, err
}

func write(w io.Writer, f map[string]any) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(b) > 16<<20 {
		return errors.New("fixture write exceeds bound")
	}
	header := make([]byte, 4)
	// #nosec G115 -- len(b) is checked against the 16 MiB fixture bound above.
	binary.LittleEndian.PutUint32(header, uint32(len(b)))
	_, err = w.Write(append(header, b...))
	return err
}
