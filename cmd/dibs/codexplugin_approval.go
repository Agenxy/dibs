// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
)

// Ask the same Codex and home used by the installer. Keep a verified install
// usable even when the separate approval query or write is unavailable.
func (p *codexPluginPlan) reportHookApproval(out io.Writer, previous priorHookApproval) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		warnHookApproval(out, "the Codex app-server could not start: "+err.Error())
		return
	}
	defer app.close()
	hooks, err := app.dibsHooks()
	if err != nil {
		warnHookApproval(out, "Codex could not read the current hook list: "+err.Error())
		return
	}
	if len(hooks) == 0 {
		warnHookApproval(out, "Codex returned no Dibs hooks")
		return
	}
	reason := previous.reason
	if len(previous.hooks) > 0 {
		if pending, _ := sortHooks(hooks); len(pending) > 0 {
			hooks, reason = p.preserveHookApproval(out, app, previous.hooks, hooks)
		}
	}
	reportHookApprovalState(out, hooks, reason)
}

func reportHookApprovalState(out io.Writer, hooks []codexHook, reason string) {
	pending, disabled := sortHooks(hooks)
	switch {
	case len(pending) > 0:
		if reason == "" {
			reason = "Codex reports that the saved approval needs review"
		}
		warnHookApproval(out, fmt.Sprintf("Codex hooks need re-trust (%d of %d): %s", len(pending), len(hooks), reason))
	case len(disabled) > 0:
		_, _ = fmt.Fprintf(out, "WARNING: Codex reports %d of %d Dibs hooks switched off. Enable them in `/hooks`. "+
			"`dibs codex-hooks --trust` cannot change that switch.\n", len(disabled), len(hooks))
	default:
		_, _ = fmt.Fprintf(out, "Saved Codex configuration reports all %d Dibs hooks approved and on.\n", len(hooks))
	}
	_, _ = fmt.Fprintln(out, codexHookReloadNotice)
}

func warnHookApproval(out io.Writer, reason string) {
	_, _ = fmt.Fprintf(out, "WARNING: Dibs Codex hook approval needs attention: %s. "+
		"Inspect with `dibs codex-hooks`, then review with `dibs codex-hooks --trust` or Codex `/hooks`.\n", reason)
}

func checkInstalledHookApproval(out io.Writer) {
	home, err := codexPluginHome()
	if err != nil {
		warnHookApproval(out, "the Codex configuration directory could not be located: "+err.Error())
		return
	}
	installed, err := installedCodexPlugin(home)
	if err != nil {
		warnHookApproval(out, "the Codex plugin configuration could not be read: "+err.Error())
		return
	}
	if !installed && !plugins.CodexHookSourceShipped(filepath.Join(home, "hooks.json")) {
		return
	}
	bin := codexBinary()
	if bin == "" {
		warnHookApproval(out, "the Codex runtime could not be found")
		return
	}
	p := codexPluginPlan{home: home, bin: bin}
	p.reportHookApproval(out, priorHookApproval{})
}
