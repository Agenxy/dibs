// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

const hostHumanEnrollPath = "/api/human/host-enroll"

// bridgeHumanUI replaces only local device/UI boundaries in fixtures. The
// host attachment, relay protocol and signed answer path remain production.
type bridgeHumanUI struct {
	available func(context.Context) bool
	key       func() (signer, error)
	ask       func(humanask.Message) (humanask.Answer, error)
}

func defaultBridgeHumanUI() *bridgeHumanUI {
	return &bridgeHumanUI{
		available: hostHumanAvailability(hostHumanReach),
		key:       func() (signer, error) { return deviceKey{file: filepath.Join(paths.DataDir(), "host-human.key")}, nil },
		ask:       humanask.Ask,
	}
}

// No posting, permission request, admin password or presence prompt. A GUI
// domain existing somewhere is insufficient: this bridge must run in it.
func hostHumanReach(ctx context.Context) (bool, string) {
	joined, err := joinedHostProfile(paths.DataDir())
	if err != nil || !joined {
		return false, ""
	}
	switch runtime.GOOS {
	case "darwin":
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		out, err := procexec.Command(probe, "/bin/launchctl", "managername").Output()
		if err != nil || strings.TrimSpace(string(out)) != "Aqua" {
			return false, "this bridge is outside the Aqua session"
		}
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return false, "this bridge has no graphical session"
		}
	default:
		return false, ""
	}
	return notify.Reach()
}

// One observer belongs to one bridge's human worker, so checks during the
// same unavailability only log when the reason changes.
func hostHumanAvailability(reach func(context.Context) (bool, string)) func(context.Context) bool {
	var lastReason string
	return func(ctx context.Context) bool {
		ok, reason := reach(ctx)
		switch {
		case ok && lastReason != "":
			slog.Info("host bridge human presenter is available again")
			lastReason = ""
		case !ok && reason != "" && reason != lastReason:
			slog.Info("host bridge has no human presenter; mail remains pending", "reason", reason)
			lastReason = reason
		}
		return ok
	}
}

// Started once by follow and owned by the bridge lifetime, independently of
// wake reconnects. A quiet agent stream must not prevent human delivery.
func (b *wakeBridge) startHuman(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.followHuman(ctx)
	}()
	return func() { cancel(); <-done }
}

func (b *wakeBridge) followHuman(ctx context.Context) {
	ui := b.humanUI
	if ui == nil {
		return
	}
	// Notifier startup/settings can recover while the agent wake stream stays quiet.
	for !ui.available(ctx) {
		sleepCtx(ctx, 30*time.Second)
		if ctx.Err() != nil {
			return
		}
	}
	key, err := ui.key()
	for err != nil && ctx.Err() == nil {
		slog.Error("host bridge device key unavailable", "err", err)
		sleepCtx(ctx, 5*time.Second)
		if ctx.Err() == nil {
			key, err = ui.key()
		}
	}
	for ctx.Err() == nil {
		st, err := b.enrollHuman(ctx, key)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("host bridge could not attach human presenter; mail remains pending", "err", err)
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		r := newRelay(b.origin, st, key, ui.ask)
		r.coordination = b.secret
		r.client, r.stream = b.client, b.streams
		if err := r.follow(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("host human presenter interrupted; retrying enrollment", "err", err)
		}
		// No manual bridge restart is a recovery mechanism. Keep the device
		// key, but obtain authority for the current host issuance again. The
		// legacy enclave relay still stops when the person declines to sign.
		sleepCtx(ctx, 5*time.Second)
	}
}

func (b *wakeBridge) enrollHuman(ctx context.Context, key signer) (relayState, error) {
	pub, err := key.Create()
	if err != nil {
		return relayState{}, err
	}
	var out struct{ Key, Node string }
	_, err = postJSONContext(ctx, b.client, b.origin+hostHumanEnrollPath,
		map[string]string{"X-Dibs-Local": b.secret}, map[string]string{"public_key": pub}, &out)
	if err == nil && (out.Key == "" || out.Node == "") {
		err = fmt.Errorf("host relay enrollment returned no key or node")
	}
	return relayState{Key: out.Key, Node: out.Node, Board: b.origin}, err
}
