// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
	"github.com/agenxy/dibs/internal/upgradepayload"
)

const (
	admittedFeatureB = "fixture-admitted-b/v1"
	admittedFeatureC = "fixture-admitted-c/v1"
)

// These are current-source test generations, not historical-release fixtures.
// Both extra reader requirements enter through the compiled registry, never
// through a manually populated plan/check. No app or native service is used.
func TestAdmittedWriterFailureKeepsOlderPairThroughNextUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" || testing.Short() {
		t.Skip("real POSIX daemon generations and confirmed rollback")
	}
	f := newAdmittedWriterFixture(t)
	a := f.bin
	f.build(t, a, "0.0.16", "")
	seedOfflineUpgradeBoard(t, f.board)
	f.start(t, filepath.Join(a, "dibd"))
	f.wait(t)
	f.stop(t)
	if version, err := boardbackup.ServingBuild(f.board); err != nil || version != "0.0.16" {
		t.Fatalf("setup: A was not the admitted writer: %q %v", version, err)
	}
	bVersion := "0.0.17"
	if runtime.GOOS == "linux" {
		bVersion = f.taskInstall(t)
	} else {
		if _, err := upgradepayload.RetainInstalled(f.board, a); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"dibs", "dibd"} {
			if err := os.Remove(filepath.Join(f.bin, name)); err != nil {
				t.Fatal(err)
			}
		}
		f.build(t, f.bin, bVersion, f.overlay(t, "../..", admittedFeatureB))
	}
	b := f.prepare(t)
	if !slices.Contains(b.upgradeCheck.Missing, admittedFeatureB) {
		t.Fatal("setup: actual B did not report its new reader requirement")
	}
	if err := b.captureReaderCut(); err != nil {
		t.Fatal(err)
	}
	aCut := b.readerCut.published
	aReceipt, err := boardbackup.ReadUpgradeCut(aCut)
	if err != nil || !aReceipt.PreviousVerified || aReceipt.PreviousVersion != "0.0.16" {
		t.Fatalf("setup: B did not preserve a verified A pair: %+v %v", aReceipt, err)
	}
	aState, _, err := boardbackup.ReplayUpgradeCut(aCut, aReceipt.Check.Cut)
	if err != nil {
		t.Fatal("setup: A's saved records cannot replay:", err)
	}
	if version, err := boardbackup.ServingBuild(f.board); err != nil || version != "0.0.16" {
		t.Fatalf("setup: preparation changed A's admission before B started: %q %v", version, err)
	}
	occupied := testport.Reserve(t, "tcp", f.addr)
	failed := procexec.Command(t.Context(), filepath.Join(f.bin, "dibd"), "-dir", f.board,
		"-addr", occupied.Addr, "-allow-parallel")
	out, failedErr := failed.CombinedOutput()
	// Production wraps the bind syscall's EADDRINUSE with a corrective hint;
	// its public error deliberately does not retain the syscall's prose.
	if failedErr == nil || !strings.Contains(string(out), "something other than dibd is listening on "+occupied.Addr) {
		t.Fatalf("setup: B did not refuse its occupied listener: %v %s", failedErr, out)
	}
	if version, err := boardbackup.ServingBuild(f.board); err != nil || version != bVersion {
		t.Fatalf("B did not become admitted before failing to listen: %q %v", version, err)
	}
	if observed := runningDaemon(f.board); observed.pid != 0 || observed.unknown {
		t.Fatalf("failed B registered a serving process: %+v", observed)
	}
	client := &http.Client{Timeout: 200 * time.Millisecond}
	if response, err := client.Get("http://" + occupied.Addr + "/api/board"); err == nil {
		_ = response.Body.Close()
		t.Fatal("setup: B answered on the reserved port")
	}
	client.CloseIdleConnections()
	occupied.Release(t)
	if runtime.GOOS == "linux" {
		manifest := filepath.Join(aCut, "upgrade-cut.json")
		before, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if version := f.taskInstall(t); version != bVersion {
			t.Fatalf("same-build source reinstall changed identity: %q -> %q", bVersion, version)
		}
		after, err := os.ReadFile(manifest)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("same-build source reinstall changed A's immutable paired cut: %v", err)
		}
		cache := boardbackup.UpgradePayloadCache(f.board)
		if !upgradepayload.Matches(cache, bVersion, false) {
			t.Fatal("real task reinstall did not itself retain the admitted B pair")
		}
		if err := upgradepayload.CheckRecord(cache); err != nil {
			t.Fatal("real task reinstall retained a damaged B pair:", err)
		}
	} else if _, err := upgradepayload.RetainInstalled(f.board, f.bin); err != nil {
		t.Fatal("failed admitted B was not retained for C:", err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		if err := os.Remove(filepath.Join(f.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.build(t, f.bin, "0.0.18", f.overlay(t, "../..", admittedFeatureB, admittedFeatureC))
	c := f.prepare(t)
	if !slices.Contains(c.upgradeCheck.Missing, admittedFeatureC) || !slices.Contains(c.upgradeCheck.Missing, admittedFeatureB) {
		t.Fatalf("setup: C's actual check lost requirements the failed B never wrote: %+v", c.upgradeCheck)
	}
	if err := c.cutover(); err != nil {
		t.Fatal("actual C cutover:", err)
	}
	// TCP serving begins only after startup's bounded pruning. The native
	// IPC used by cutover confirmation can answer a little earlier.
	public := &http.Client{Timeout: 2 * time.Second}
	response, err := public.Get("http://" + f.addr + "/")
	if err != nil {
		t.Fatal("C did not reach its public serving stage:", err)
	}
	_ = response.Body.Close()
	public.CloseIdleConnections()
	cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.board), "cut-*"))
	if err != nil || len(cuts) != 2 || !slices.Contains(cuts, aCut) {
		t.Fatalf("C lost A's older paired cut: %v %v", cuts, err)
	}
	f.run(t, filepath.Join(f.bin, "dibs"), "register", "--name", "c-only", "--json")
	latest, err := previewUpgradeRollback(f.board, "")
	if err != nil || latest.version != bVersion {
		t.Fatalf("default rollback did not name failed admitted B: %+v %v", latest, err)
	}
	preview, err := captureStdout(t, func() error { latest.report(); return nil })
	if err != nil || !strings.Contains(preview, "previous build 0.0.16") || !strings.Contains(preview, aCut) {
		t.Fatalf("default B preview hid older A: %s %v", preview, err)
	}
	selected, err := previewUpgradeRollback(f.board, aCut)
	if err != nil {
		t.Fatal(err)
	}
	if selected.p.app != nil || selected.p.unit != "" {
		t.Fatal("fixture unexpectedly selected a native service")
	}
	newer := selected.current
	newerState, _, err := boardbackup.ReplayUpgradeCut(f.board, newer)
	if err != nil {
		t.Fatal("setup: C's current records did not match its confirmed head:", err)
	}
	hasCRecord := false
	for _, agent := range newerState.Agents {
		hasCRecord = hasCRecord || agent.Name == "c-only"
	}
	if !hasCRecord || newer.Serial <= aReceipt.Check.Cut.Serial {
		t.Fatal("setup: C did not actually add newer coordination to roll back")
	}
	newerDaemon, err := upgradeDigest(filepath.Join(f.bin, "dibd"))
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeRollbackCmd([]string{
		"--rollback", "--rollback-cut=" + aCut, "--confirm-rollback=" + selected.fence(),
	}); err != nil {
		t.Fatal("confirmed A rollback:", err)
	}
	_, restored, err := rollbackCheck(selected.p, filepath.Join(f.bin, "dibd"), f.board, true)
	if err != nil || restored.Build != "0.0.16" || restored.Cut.Serial != aReceipt.Check.Cut.Serial ||
		restored.Cut.Head != aReceipt.Check.Cut.Head {
		t.Fatalf("A did not read the exact restored saved generation: %+v %v", restored, err)
	}
	var board struct {
		Agents []struct{ Name string }
	}
	if err := getAt("http://"+f.addr, "/api/board", &board); err != nil || len(board.Agents) != len(aState.Agents) {
		t.Fatalf("A's records were not restored: %+v %v", board, err)
	}
	savedNames := make(map[string]bool)
	for _, saved := range aState.Agents {
		savedNames[saved.Name] = true
	}
	for _, agent := range board.Agents {
		if !savedNames[agent.Name] {
			t.Fatalf("restored A contains a record not in its saved generation: %q", agent.Name)
		}
	}
	journal, err := readRollbackJournal(f.board)
	if err != nil {
		t.Fatal(err)
	}
	quarantine := filepath.Join(rollbackRoot(f.board), "newer-board")
	if err := boardbackup.CheckRestoreStart(quarantine, false); err == nil {
		t.Fatal("newer quarantine lost its cold fence")
	}
	// -check intentionally refuses a quarantined board. Audit it through the
	// read-only fold instead, without clearing or weakening the cold fence.
	quarantined, _, err := boardbackup.ReplayUpgradeCut(quarantine, newer)
	if err != nil || !reflect.DeepEqual(quarantined.Agents, newerState.Agents) {
		t.Fatalf("the B/C generation was not preserved at its exact serial/head: %v", err)
	}
	if digest, err := upgradeDigest(filepath.Join(journal.Native, "newer-payload", "dibd")); err != nil || digest != newerDaemon {
		t.Fatalf("C's software was not preserved in quarantine: %v", err)
	}
	for name, want := range map[string]string{"dibs": aReceipt.PreviousCLI, "dibd": aReceipt.PreviousID} {
		if digest, err := upgradeDigest(filepath.Join(f.bin, name)); err != nil || digest != want {
			t.Fatalf("A's exact %s bytes were not restored: %v", name, err)
		}
	}
}

type admittedWriterFixture struct {
	home, board, bin, addr     string
	children                   []admittedWriterChild
	sourceClone, sourceOverlay string
	sourceInstalls             int
}

type admittedWriterChild struct {
	cmd  *exec.Cmd
	done chan error
}

func newAdmittedWriterFixture(t *testing.T) *admittedWriterFixture {
	t.Helper()
	f := &admittedWriterFixture{home: cliIPCProfile(t)}
	f.board, f.bin = filepath.Join(f.home, "board"), filepath.Join(f.home, "installed")
	for _, dir := range []string{f.board, f.bin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"HOME": f.home, "XDG_CONFIG_HOME": filepath.Join(f.home, "config"), "CODEX_HOME": filepath.Join(f.home, "codex"),
		"CLAUDE_CONFIG_DIR": filepath.Join(f.home, "claude"), "DIBS_DIR": f.board, "DIBS_ADDR": "http://127.0.0.1:1",
		"DIBS_NOTIFY": "off", "DIBS_NO_UPDATE_CHECK": "1", "DIBS_ALLOW_PARALLEL": "1", "DIBS_TOKEN": "",
		"DIBS_NONCE": "admitted-writer-fixture", "CODEX_THREAD_ID": "", "CODEX_SESSION_ID": "", "CLAUDE_SESSION_ID": "",
	} {
		t.Setenv(key, value)
	}
	t.Setenv("PATH", f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	noHarnesses := filepath.Join(f.home, "no-host-harnesses")
	if err := os.Mkdir(noHarnesses, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"supgang", "remap", "codex", "claude", "opencode", "pi", "gemini"} {
		if err := os.Symlink("/usr/bin/false", filepath.Join(noHarnesses, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", noHarnesses+string(os.PathListSeparator)+os.Getenv("PATH"))
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	f.addr = port.Addr
	port.Release(t)
	t.Cleanup(func() {
		if runningDaemon(f.board).pid != 0 {
			if err := stopDaemon(f.board); err != nil {
				t.Error("stop private restored writer:", err)
			}
		}
		for _, child := range f.children {
			select {
			case err := <-child.done:
				if err != nil {
					t.Error("private writer exit:", err)
				}
			default:
				_ = child.cmd.Process.Kill()
				if err := <-child.done; err != nil {
					t.Logf("reaped private cleanup child: %v", err)
				}
			}
		}
	})
	return f
}

func (f *admittedWriterFixture) build(t *testing.T, dir, version, overlay string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	flags := []string{"-ldflags=-X github.com/agenxy/dibs/internal/build.Version=" + version}
	if overlay != "" {
		flags = append(flags, "-overlay="+overlay)
	}
	for _, name := range []string{"dibs", "dibd"} {
		source := "."
		if name == "dibd" {
			source = "../dibd"
		}
		buildCLIFixture(t, filepath.Join(dir, name), source, flags...)
	}
}

func (f *admittedWriterFixture) overlay(t *testing.T, repo string, features ...string) string {
	t.Helper()
	source, err := filepath.Abs(filepath.Join(repo, "internal", "core", "reader_features.go"))
	if err != nil {
		t.Fatal(err)
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	const anchor = "OpRequireV24Features: {"
	if strings.Count(string(body), anchor) != 1 {
		t.Fatal("fixture reader registry has no unique generation boundary")
	}
	var extra string
	for _, feature := range features {
		extra += strconv.Quote(feature) + ","
	}
	root := filepath.Join(f.home, fmt.Sprintf("generation-%d", len(features)))
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(root, "reader_features.go")
	if err := os.WriteFile(replacement, []byte(strings.Replace(string(body), anchor, anchor+extra, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "overlay.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *admittedWriterFixture) prepare(t *testing.T) *plan {
	t.Helper()
	p := &plan{dir: f.board, installed: filepath.Join(f.bin, "dibd"), running: daemonState{parallel: true}}
	if err := p.proveReplacement(); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareReaderCut(); err != nil {
		t.Fatal(err)
	}
	if p.readerCut == nil {
		t.Fatal("real candidate requirements did not plan a paired cut")
	}
	p.start = func(installed, dir, unit string, _ daemonState) error {
		if installed != filepath.Join(f.bin, "dibd") || dir != f.board || unit != "" {
			return fmt.Errorf("private start escaped its standalone fixture")
		}
		cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.board), "cut-*"))
		if err != nil {
			return fmt.Errorf("inspect the pre-pruning fixture cuts: %w", err)
		}
		if len(cuts) != 3 {
			return fmt.Errorf("setup must enter C with three cuts before bounded pruning: %v", cuts)
		}
		f.start(t, installed)
		return nil
	}
	return p
}

func (f *admittedWriterFixture) start(t *testing.T, binary string) {
	t.Helper()
	log, err := os.CreateTemp(f.home, "writer-*.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd := procexec.Command(t.Context(), binary, "-dir", f.board, "-addr", f.addr, "-allow-parallel")
	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Start()
	_ = log.Close()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	f.children = append(f.children, admittedWriterChild{cmd, done})
}

func (f *admittedWriterFixture) wait(t *testing.T) {
	t.Helper()
	if _, err := waitForBoard(f.addr, 10*time.Second, nil); err != nil {
		t.Fatal("private writer did not serve:", err)
	}
}

func (f *admittedWriterFixture) stop(t *testing.T) {
	t.Helper()
	if err := stopDaemon(f.board); err != nil {
		t.Fatal(err)
	}
	child := f.children[len(f.children)-1]
	select {
	case err := <-child.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("private writer did not exit after stop")
	}
}

func (f *admittedWriterFixture) run(t *testing.T, binary string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if out, err := procexec.Command(ctx, binary, args...).CombinedOutput(); err != nil {
		t.Fatalf("private command failed: %v %s", err, out)
	}
}
