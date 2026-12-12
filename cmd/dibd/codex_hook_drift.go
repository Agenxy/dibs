// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/sibling"
)

// Observations, not approvals. The existing client monitor calls this at
// startup and checks identities for the runtime and the approval inputs on
// later passes. hooks/list runs when one of those observations changes.
type codexTrustWatch struct {
	previous       string
	previousInfo   os.FileInfo
	previousInputs string
	runtimeKey     string
	warnings       []clientDriftWarning
	approval       clientDriftState
	resolve        func() string
	inspect        func(context.Context) (plugins.CodexHookReport, error)
	enabled        func() bool
	inputs         func() string
}

var codexTrustObserver = newCodexTrustWatch

func newCodexTrustWatch() *codexTrustWatch {
	return &codexTrustWatch{
		resolve: sibling.Codex, inspect: readCodexHookReport, inputs: codexApprovalInputs,
		enabled: func() bool {
			home, err := plugins.CodexHome()
			if err != nil {
				return false
			}
			installed, _ := plugins.CodexInstalled(home)
			return installed || plugins.CodexHookSourceShipped(filepath.Join(home, "hooks.json"))
		},
	}
}

func (w *codexTrustWatch) observe(ctx context.Context) []clientDriftWarning {
	if w.enabled != nil && !w.enabled() {
		w.previous = ""
		w.warnings = nil
		w.approval = clientDriftState{}
		return nil
	}
	bin := w.resolve()
	info, err := os.Stat(bin)
	if err != nil || !info.Mode().IsRegular() {
		w.previous = ""
		w.warnings = nil
		w.approval = clientDriftState{}
		return nil
	}
	inputs := ""
	if w.inputs != nil {
		inputs = w.inputs()
	}
	sameRuntime := w.previous == bin && sameCodexRuntime(info, w.previousInfo)
	if sameRuntime && w.previousInputs == inputs {
		return w.warnings
	}
	w.previous = bin
	w.previousInfo = info
	w.previousInputs = inputs
	w.warnings = nil
	w.approval = clientDriftState{}
	return w.readObservedTrust(ctx, bin, info, inputs, sameRuntime)
}

func (w *codexTrustWatch) readObservedTrust(
	ctx context.Context, bin string, info os.FileInfo, inputs string, sameRuntime bool,
) []clientDriftWarning {
	identity := fmt.Sprintf("%s:%d:%d", bin, info.Size(), info.ModTime().UnixNano())
	if !sameRuntime || w.runtimeKey == "" {
		w.runtimeKey = ""
		digest, err := codexRuntimeDigest(bin)
		if err != nil {
			return w.unverified(identity)
		}
		w.runtimeKey = fmt.Sprintf("codex-hook-trust-%x", sha256.Sum256([]byte(identity+":"+digest)))
	}
	report, err := w.inspect(ctx)
	if ctx.Err() != nil {
		return nil
	}
	current, statErr := os.Stat(bin)
	if err != nil || report.Binary != bin || statErr != nil || !sameCodexRuntime(info, current) {
		return w.unverified(identity)
	}
	if w.inputs != nil && w.inputs() != inputs {
		return nil // observed configuration changed during the read
	}
	w.warnings = codexHookWarnings(report, w.runtimeKey)
	w.approval = observeCodexApproval(report, w.warnings)
	return w.warnings
}

func codexApprovalInputs() string {
	home, err := plugins.CodexHome()
	if err != nil {
		return ""
	}
	cache := plugins.CodexCacheBase(home)
	files := []string{filepath.Join(home, "config.toml"), filepath.Join(home, "hooks.json"), cache}
	entries, _ := os.ReadDir(cache)
	for _, entry := range entries {
		if entry.IsDir() {
			files = append(files, filepath.Join(cache, entry.Name(), "hooks.json"))
		}
	}
	var observed strings.Builder
	for _, file := range files {
		if info, err := os.Stat(file); err == nil {
			_, _ = fmt.Fprintf(&observed, "%s:%d:%d:%d\n", file, info.Size(), info.Mode(), info.ModTime().UnixNano())
		}
	}
	return observed.String()
}

func sameCodexRuntime(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() &&
		a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}

func codexRuntimeDigest(bin string) (string, error) {
	f, err := os.Open(bin) // #nosec G304 G703 -- locally resolved executable; binary digest only.
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, f)
	_ = f.Close()
	return fmt.Sprintf("%x", digest.Sum(nil)), err
}

func (w *codexTrustWatch) unverified(identity string) []clientDriftWarning {
	w.warnings = []clientDriftWarning{{
		fmt.Sprintf("codex-hook-trust-%x", sha256.Sum256([]byte(identity))),
		"Codex hook approval could not be verified after a runtime or configuration change",
		"Run `dibs codex-hooks` to inspect hook approval; Dibs changed no trust or enablement.",
	}}
	return w.warnings
}

func codexHookWarnings(report plugins.CodexHookReport, key string) []clientDriftWarning {
	var warnings []clientDriftWarning
	unchanged, changed := 0, 0
	for _, h := range report.Hooks {
		if h.Trust != "modified" {
			continue
		}
		if h.ShippedContent {
			unchanged++
		} else {
			changed++
		}
	}
	if unchanged > 0 {
		warnings = append(warnings, clientDriftWarning{
			key,
			fmt.Sprintf(
				"Codex reports %d Dibs hooks as modified (source matches shipped bytes); approval needs review", unchanged,
			),
			"Inspect with `dibs codex-hooks`, then review with `dibs codex-hooks --trust` or Codex `/hooks`. " +
				"Already-loaded threads may need a hook reload.",
		})
	}
	if changed > 0 {
		warnings = append(warnings, clientDriftWarning{
			key + "-content",
			fmt.Sprintf("Codex reports %d modified Dibs hooks whose source is different or unverified", changed),
			"Inspect with `dibs codex-hooks` and review the changed source in Codex `/hooks`. " +
				"Restore the shipped plugin with `dibs codex-plugin install` if needed before reviewing approval.",
		})
	}
	return warnings
}

// Query our paired CLI rather than duplicating Codex's app-server protocol.
// --json is mutually exclusive with --trust. No thread is started or resumed,
// and no config/batchWrite or hook enablement operation is issued here.
func readCodexHookReport(ctx context.Context) (plugins.CodexHookReport, error) {
	var report plugins.CodexHookReport
	self, err := os.Executable()
	if err != nil {
		return report, err
	}
	cli := filepath.Join(filepath.Dir(self), "dibs")
	if _, err := os.Stat(cli); err != nil {
		cli = sibling.Find("dibs")
	}
	ctx, cancel := context.WithTimeout(ctx, 65*time.Second)
	defer cancel()
	// #nosec G204 G702 -- paired Dibs CLI, fixed read-only arguments.
	cmd := procexec.Command(ctx, cli, "codex-hooks", "--json")
	cmd.Env = append(os.Environ(), "DIBS_ADMIN=1")
	cmd.WaitDelay = 100 * time.Millisecond
	var output codexHookBuffer
	cmd.Stdout = &output
	err = cmd.Run()
	if err != nil {
		return report, err
	}
	err = json.Unmarshal(output, &report)
	return report, err
}

type codexHookBuffer []byte

func (b *codexHookBuffer) Write(p []byte) (int, error) {
	if len(p) > (64<<10)-len(*b) {
		return 0, errors.New("hook report exceeds its metadata bound")
	}
	*b = append(*b, p...)
	return len(p), nil
}
