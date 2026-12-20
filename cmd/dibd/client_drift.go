// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/clientdrift"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/plugins"
)

type clientDriftWarning struct {
	kind string
	what string
	fix  string
}

var (
	clientDriftNotificationAvailable = notify.Available
	postClientDriftNotification      = notify.Banner
)

// clientDriftBannerAllowed says whether this daemon may put a client version
// warning on the person's screen. On macOS only the installed service
// (-app-service) may: it is the daemon whose PATH and clients the warning is
// about. Any other dibd on the same Mac, above all one a test or a gate
// started with a newer version stamp, compares the person's real PATH with
// its own build and would announce the installed CLI as stale when it is not.
// That happened on 2026-12-20 against a 0.0.34 CLI and a 0.0.34 service. The
// WARN line and the board notice are unaffected; only the banner is gated.
func clientDriftBannerAllowed(goos string, appService bool) bool {
	return goos != "darwin" || appService
}

var clientDriftBanners = true

func localClientDrift() []clientDriftWarning {
	var warnings []clientDriftWarning
	if home, err := plugins.CodexHome(); err == nil {
		if installed, current, _ := plugins.CodexRootStatus(home, mcp.ToolsFingerprint()); installed && !current {
			warnings = append(warnings, clientDriftWarning{
				"codex-plugin",
				"Codex's Dibs plugin does not have a verified current version root",
				plugins.CodexUpdate,
			})
		}
	}
	for _, binary := range clientdrift.OlderBinaries(os.Getenv("PATH"), build.Version) {
		warnings = append(warnings, clientDriftWarning{"path-binary", binary.Description(), clientdrift.PathUpdate})
	}
	return warnings
}

const (
	codexHookApprovalDrift = "codex-hook-approval"
	claudePluginDrift      = "claude-plugin"
)

func observeClaudeDrift() (clientDriftState, []clientDriftWarning) {
	home, _ := os.UserHomeDir()
	older, shipped, observed := plugins.ObserveClaudeVersions(home)
	if len(older) == 0 {
		if observed {
			return clientDriftState{key: "clear"}, nil
		}
		return clientDriftState{}, nil
	}
	what := fmt.Sprintf("Claude Code's Dibs plugin includes older versions (%s); this build ships %s",
		strings.Join(older, ", "), shipped)
	digest := sha256.Sum256([]byte(what))
	return clientDriftState{key: fmt.Sprintf("%x", digest), body: what + "\n" + plugins.ClaudeUpdate},
		[]clientDriftWarning{{claudePluginDrift, what, plugins.ClaudeUpdate}}
}

func monitorClientDrift(ctx context.Context, eng *engine.Engine, dir string) {
	seen := make(map[clientDriftWarning]bool)
	hooks := codexTrustObserver()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		local := localClientDrift()
		hookWarnings := hooks.observe(ctx)
		claude, claudeWarnings := observeClaudeDrift()
		seen = logClientDrift(seen, slices.Concat(local, hookWarnings, claudeWarnings))
		for _, warning := range local {
			notifyClientDrift(dir, warning)
		}
		publishBoardDrift(ctx, eng, dir, codexHookApprovalDrift, hooks.approval, hookWarnings)
		publishBoardDrift(ctx, eng, dir, claudePluginDrift, claude, claudeWarnings)
		eng.PruneBridgeBuilds(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func logClientDrift(seen map[clientDriftWarning]bool, warnings []clientDriftWarning) map[clientDriftWarning]bool {
	current := make(map[clientDriftWarning]bool, len(warnings))
	for _, warning := range warnings {
		current[warning] = true
		if !seen[warning] {
			slog.Warn(warning.what, "client_kind", warning.kind, "fix", warning.fix)
		}
	}
	return current
}

func publishBoardDrift(
	ctx context.Context, eng *engine.Engine, dir, kind string, state clientDriftState, warnings []clientDriftWarning,
) {
	if err := state.notify(ctx, dir, kind, eng.ReportClientDrift); err != nil {
		slog.Debug("client drift notice pending", "client_kind", kind, "err", err)
	}
	if state.body != "" {
		return
	}
	for _, warning := range warnings {
		notifyClientDrift(dir, warning)
	}
}

// Reserve before posting: an ambiguous notification result or daemon restart
// must not send the same kind/build notice again. The local WARN remains the
// evidence if posting fails. No bridge notice enters this path.
func notifyClientDrift(dir string, warning clientDriftWarning) {
	if !clientDriftBanners || !clientDriftNotificationAvailable() {
		return
	}
	state := filepath.Join(dir, "client-version-notices")
	if err := os.MkdirAll(state, 0o700); err != nil { // #nosec G703 -- daemon-owned data directory
		return
	}
	key := sha256.Sum256([]byte(warning.kind + "\x00" + build.Version))
	path := filepath.Join(state, fmt.Sprintf("%x", key))
	// #nosec G304 G703 -- digest under daemon-owned data directory
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	_ = f.Close()
	if err := postClientDriftNotification("Dibs client version warning", "", warning.what+"\n"+warning.fix); err != nil {
		slog.Debug("client version notice could not be posted", "client_kind", warning.kind, "err", err)
	}
}
