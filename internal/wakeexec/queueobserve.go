// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/procexec"
)

const queueProbeTimeout = time.Second

// queueTarget finds the canonical thread on a queue route. Extra options use
// only the fallback: a remote/profile/config override can name another app.
func queueTarget(argv []string) (string, bool) {
	if len(argv) < 4 || filepath.Base(argv[0]) != "codex" || argv[1] != "queue" {
		return "", false
	}
	for i := 2; i+1 < len(argv); i++ {
		if argv[i] == "--thread" && argv[i+1] != "" {
			return argv[i+1], true
		}
	}
	return "", false
}

func nativeQueueRoute(argv []string) bool {
	return len(argv) == 6 && argv[2] == "--thread" && argv[4] == "--message"
}

// UsesQueueReceipt reports whether RunCommands observes or retains this route's
// pending item. An upstream inferred hold must not override an observed empty queue.
func UsesQueueReceipt(argv []string) bool { _, ok := queueTarget(argv); return ok }

// NativeQueueTemplate is the exact operator-owned queue shape the app-restart
// sweep may reuse. A hard-coded thread or message is not a route to this
// agent, even if it happens to be a valid command for another purpose.
func NativeQueueTemplate(argv []string) bool {
	_, ok := queueTarget(argv)
	return ok && nativeQueueRoute(argv) && argv[3] == "{thread}" && argv[5] == "{message}"
}

// observeQueue uses the harness's own experimental API, never its database.
// initialize and list load no thread (measured on the installed binary).
// An unsupported or changed response is UNKNOWN, never an empty queue.
func observeQueue(binary, thread string) (pending, known bool) {
	p := observeQueueDetail(binary, thread)
	return p.pending, p.known
}

func observeQueueDetail(binary, thread string, receiptAt ...time.Time) queueProbe {
	return observeQueueDetailContext(context.Background(), binary, thread, receiptAt...)
}

func observeQueueDetailContext(parent context.Context, binary, thread string, receiptAt ...time.Time) queueProbe {
	ctx, cancel := context.WithTimeout(parent, queueProbeTimeout)
	defer cancel()
	var probe queueProbe
	withQueueRPC(ctx, binary, func(rpc queueRPC) {
		if len(receiptAt) == 1 {
			probe = rpc.receipt(thread, receiptAt[0])
			return
		}
		probe = rpc.admission(thread, false)
	})
	probe.timedOut = !probe.known && errors.Is(ctx.Err(), context.DeadlineExceeded)
	return probe
}

func corroborateQueueReceipt(parent context.Context, binary, thread string) queueProbe {
	// The regular list keeps its short budget. The longer bounded read has
	// room for turn metadata when a current receipt could defer admission.
	ctx, cancel := context.WithTimeout(parent, 2*queueProbeTimeout)
	defer cancel()
	var probe queueProbe
	withQueueRPC(ctx, binary, func(r queueRPC) { probe = r.admission(thread, true) })
	return probe
}

func (r queueRPC) admission(thread string, corroborate bool) queueProbe {
	source := r.threadSource(thread)
	if source == QueueThreadExecSource {
		return queueProbe{threadSource: source}
	}
	p := r.list(thread)
	p.threadSource = source
	if corroborate && !p.known && p.threadSource != "" {
		// threadSource required the metadata reply to name this exact target.
		observedAt := time.Now().UTC()
		latest := r.lastAppTurn(thread)
		p.lastTurn = latest.StartedAt
		p.turnActivity = latest.activity(thread, observedAt)
	}
	return p
}

func withQueueRPC(ctx context.Context, binary string, read func(queueRPC)) {
	argv := []string{binary, "app-server", "--listen", "stdio://"}
	if !boardconfig.ReadOnlyQueueProbe(argv) {
		return
	}
	// #nosec G204 G702 -- binary is the operator's queue executable; all probe
	// arguments are fixed literals, separately refused by ReadOnlyQueueProbe.
	cmd := procexec.Command(ctx, binary, "app-server", "--listen", "stdio://")
	cmd.WaitDelay = 100 * time.Millisecond
	in, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	defer func() { _ = out.Close() }()
	if err = cmd.Start(); err != nil {
		return
	}
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	defer func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	rpc := queueRPC{enc: json.NewEncoder(in), dec: json.NewDecoder(io.LimitReader(out, 4<<20))}
	if err = rpc.initialize(); err != nil {
		return
	}
	read(rpc)
}

type queueRPC struct {
	enc *json.Encoder
	dec *json.Decoder
}

func (r queueRPC) call(id int, method string, params any) (json.RawMessage, error) {
	if err := r.enc.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for range 32 {
		var out struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := r.dec.Decode(&out); err != nil {
			return nil, err
		}
		if out.ID == id {
			if len(out.Error) > 0 || len(out.Result) == 0 {
				return nil, errors.New("queue RPC failed")
			}
			return out.Result, nil
		}
	}
	return nil, errors.New("queue RPC notification bound exceeded")
}

func (r queueRPC) initialize() error {
	params := map[string]any{
		"clientInfo": map[string]string{"name": "dibs-queue-observer", "version": "1"},
		// The harness gates this experimental method. Shape changes are UNKNOWN.
		"capabilities": map[string]bool{"experimentalApi": true},
	}
	if _, err := r.call(1, "initialize", params); err != nil {
		return err
	}
	return r.enc.Encode(map[string]any{"method": "initialized", "params": map[string]any{}})
}

func (r queueRPC) threadSource(thread string) string {
	raw, err := r.call(90, "thread/read", map[string]any{"threadId": thread, "includeTurns": false})
	if err != nil {
		return ""
	}
	var result struct {
		Thread struct {
			ID     string `json:"id"`
			Source string `json:"source"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Thread.ID != thread {
		return ""
	}
	switch result.Thread.Source {
	case QueueThreadExecSource, "appServer", "cli", "vscode":
		return result.Thread.Source
	default:
		return ""
	}
}

func (r queueRPC) list(thread string) queueProbe {
	var cursor *string
	var observed queueProbe
	for page := 0; page < 16; page++ {
		raw, er := r.call(page+2, "thread/queue/list", map[string]any{"threadId": thread, "limit": 100, "cursor": cursor})
		if er != nil {
			break
		}
		rows, next, known := decodeQueuePage(raw)
		if !known {
			break
		}
		observed.mergePage(observeQueueItems(rows))
		if next == nil {
			observed.known = true
			return observed
		}
		cursor = next
	}
	// A positive row still proves retention. The newest item's age is
	// unknown until all pages have been read, so recovery cannot re-enqueue.
	observed.newestIssuedAt = time.Time{}
	return observed
}

func (p *queueProbe) mergePage(page queueProbe) {
	if !page.pending {
		return
	}
	if !p.pending {
		*p = page
		return
	}
	if p.issuedAt.IsZero() || page.issuedAt.IsZero() {
		p.issuedAt, p.newestIssuedAt = time.Time{}, time.Time{}
		return
	}
	if page.issuedAt.Before(p.issuedAt) {
		p.issuedAt = page.issuedAt
	}
	if page.newestIssuedAt.After(p.newestIssuedAt) {
		p.newestIssuedAt = page.newestIssuedAt
	}
}

func queuePage(raw json.RawMessage) (pending, known bool, next *string) {
	p, k, n, _ := queuePageDetail(raw)
	return p, k, n
}

func queuePageDetail(raw json.RawMessage) (pending, known bool, next *string, issued time.Time) {
	rows, next, known := decodeQueuePage(raw)
	if !known {
		return false, false, nil, time.Time{}
	}
	p := observeQueueItems(rows)
	return p.pending, p.known, next, p.issuedAt
}

func decodeQueuePage(raw json.RawMessage) (rows []queueItem, next *string, known bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, nil, false
	}
	data, ok := fields["data"]
	if !ok || string(data) == "null" {
		return nil, nil, false
	}
	nc, ok := fields["nextCursor"]
	if !ok || json.Unmarshal(nc, &next) != nil {
		return nil, nil, false
	}
	if json.Unmarshal(data, &rows) != nil {
		return nil, nil, false
	}
	for _, row := range rows {
		if row.ID == "" || row.Input == nil {
			return nil, nil, false
		}
	}
	return rows, next, true
}

// A drain failure needs stronger evidence than the normal pending probe: scan
// every bounded page and require exactly one Dibs item at the timestamp sent.
// An item consumed before this observation is indistinguishable from missing.
func (r queueRPC) receipt(thread string, expected time.Time) queueProbe {
	return r.matchingReceipt(thread, expected, true)
}

func (r queueRPC) matchingReceipt(thread string, expected time.Time, sole bool) queueProbe {
	var cursor *string
	var found queueProbe
	count, matches := 0, 0
	for page := 0; page < 16; page++ {
		raw, err := r.call(page+2, "thread/queue/list", map[string]any{"threadId": thread, "limit": 100, "cursor": cursor})
		if err != nil {
			return queueProbe{receipt: "observation_error"}
		}
		rows, next, known := decodeQueuePage(raw)
		if !known {
			return queueProbe{receipt: "observation_error"}
		}
		for _, row := range rows {
			notice, ok := row.dibsNotice()
			if !ok {
				continue
			}
			count++
			at, _ := noticeIssuedAt(notice)
			if at.Equal(expected) {
				matches++
				found = queueProbe{issuedAt: at, itemID: row.ID}
			}
		}
		if next == nil {
			switch {
			case count == 0:
				return queueProbe{receipt: "missing_or_dispatched"}
			case matches > 1 || (sole && count != 1):
				return queueProbe{receipt: "ambiguous"}
			case matches == 0:
				return queueProbe{receipt: "wrong_timestamp"}
			default:
				found.pending, found.known, found.receipt = true, true, "matched"
				return found
			}
		}
		cursor = next
	}
	return queueProbe{receipt: "observation_error"}
}

type queueItem struct {
	ID    string `json:"id"`
	Input []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"input"`
}

func (r queueItem) dibsNotice() (string, bool) {
	if len(r.Input) != 1 || r.Input[0].Type != "text" {
		return "", false
	}
	s := r.Input[0].Text
	return s, isDibsWake(s)
}

func observeQueueItems(rows []queueItem) queueProbe {
	var pending bool
	var issued, newest time.Time
	legacyAge := false
	for _, r := range rows {
		if notice, ok := r.dibsNotice(); ok {
			pending = true
			at, _ := noticeIssuedAt(notice)
			legacyAge = legacyAge || at.IsZero()
			if !at.IsZero() && (issued.IsZero() || at.Before(issued)) {
				issued = at
			}
			if at.After(newest) {
				newest = at
			}
		}
	}
	if legacyAge {
		issued, newest = time.Time{}, time.Time{} // legacy entries have unknown age
	}
	return queueProbe{pending: pending, known: true, issuedAt: issued, newestIssuedAt: newest}
}

func isDibsWake(text string) bool {
	_, legacy := legacyWakeKind(text)
	return legacy || timestampedWake(text)
}
