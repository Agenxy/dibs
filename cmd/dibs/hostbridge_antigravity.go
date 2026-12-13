// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func hostAntigravityAvailable(dir string) bool {
	joined, err := joinedHostProfile(dir)
	return err == nil && joined && antigravity.Installed()
}

func (b *wakeBridge) inspectJoinedAntigravity(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		b.refreshJoinedAntigravity(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *wakeBridge) refreshJoinedAntigravity(ctx context.Context) {
	var targets []engine.JoinedAntigravityTarget
	if err := b.antigravityBindingRequest(ctx, http.MethodGet, nil, &targets); err != nil {
		slog.Debug("joined Antigravity verification targets unavailable", "err", err)
		return
	}
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		if target.Host != b.host || target.Binding != 0 || !filepath.IsAbs(target.Workspace) {
			continue
		}
		if err := b.verifyAntigravity(ctx, target.Session, target.Workspace); err != nil {
			slog.Debug("joined Antigravity conversation could not be verified", "agent", target.Agent, "err", err)
			continue
		}
		var receipt struct{ Changed bool }
		if err := b.antigravityBindingRequest(ctx, http.MethodPost, &target, &receipt); err != nil {
			slog.Debug("joined Antigravity verification was not recorded", "agent", target.Agent, "err", err)
		} else if receipt.Changed {
			slog.Info("joined Antigravity conversation verified", "agent", target.Agent)
		}
	}
}

func (b *wakeBridge) antigravityBindingRequest(
	ctx context.Context, method string, target *engine.JoinedAntigravityTarget, result any,
) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var body []byte
	if target != nil {
		var err error
		body, err = json.Marshal(target)
		if err != nil {
			return err
		}
	}
	url := b.origin + engine.JoinedAntigravityBindingPath
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Dibs-Local", b.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hub Antigravity binding route returned HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(result)
}

func (b *wakeBridge) executeAntigravity(ctx context.Context, wr engine.WakeRequest) wakeexec.NativeOutcome {
	out := wakeexec.NativeOutcome{NoRetry: true, Disposition: "not_sent"}
	if !b.antigravity || !wr.NoNavigation ||
		(wr.Harness != antigravity.Harness && wr.Harness != antigravity.Client) {
		out.Detail = "the joined bridge cannot deliver this Antigravity native wake"
		return out
	}
	owed, err := b.wakeOwed(ctx, wr)
	if err != nil {
		out.Detail = "the hub did not confirm that the Antigravity wake is still owed"
		return out
	}
	if !owed {
		out.Settled, out.Disposition = true, "settled"
		return out
	}
	submit, err := b.prepareAntigravity(ctx, wr.Thread, wr.CWD)
	if err != nil {
		out.Detail = "the joined bridge could not verify the live Antigravity hub and workspace"
		return out
	}
	owed, err = b.wakeOwed(ctx, wr)
	if err != nil {
		out.Detail = "the hub did not confirm that the Antigravity wake is still owed"
		return out
	}
	if !owed {
		out.Settled, out.Disposition = true, "settled"
		return out
	}
	if err := submit(ctx, wakeexec.Compose(wr.MsgType)); err != nil {
		out.Disposition, out.Detail = "unknown", "Antigravity app acceptance is unconfirmed"
		return out
	}
	out.OK, out.Disposition = true, "accepted"
	out.Detail = "Antigravity app accepted the notice"
	return out
}
