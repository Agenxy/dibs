// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestConfigureServingUnidentifiedBuildStillRefuses(t *testing.T) {
	f := newAppServiceTestFixture(t)
	f.server.Close()
	srv := newLocalTestServer(t, f.dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/board" {
			f.boardRequests.Add(1)
			_, _ = w.Write([]byte(`{"node":"app-fixture","agents":[],"serial":7}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized) // serving board, unknown build
	}))
	defer srv.Close()
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIBS_TEST_APP_SERVICE_READER_CUT", "1")
	err := serviceCommand(nil)
	if err == nil || !strings.Contains(err.Error(), "cannot identify the previous daemon") || f.boardRequests.Load() == 0 {
		t.Fatalf("serving unidentified daemon must not use offline startup: %v", err)
	}
	trace, err := os.ReadFile(f.trace)
	if err != nil || strings.Contains(string(trace), `"mode":"register"`) || strings.Contains(string(trace), `"mode":"unregister"`) {
		t.Fatalf("refused service configuration changed registration: %s %v", trace, err)
	}
}

func TestConfigureOfflineReaderCutUsesRealDaemonStartup(t *testing.T) {
	configureOfflineReaderCut(t, true)
}

func TestConfigureUnregisteredBoardWithoutSoftwareUsesDataOnlyCopy(t *testing.T) {
	configureOfflineReaderCut(t, false)
}

func configureOfflineReaderCut(t *testing.T, registered bool) {
	t.Helper()
	f := newAppServiceTestFixture(t) // native registration/inspection are private fixtures
	f.server.Close()
	if registered {
		if err := paths.WriteServiceDirectory(f.dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
			t.Fatal(err)
		}
	} else if err := clearServiceOwner(f.app); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIBS_TEST_APP_SERVICE_READER_CUT", "1")
	seedOfflineUpgradeBoard(t, f.dir)
	candidate := filepath.Join(f.home, "candidate", "dibd")
	if err := os.MkdirAll(filepath.Dir(candidate), 0o700); err != nil {
		t.Fatal(err)
	}
	buildCLIFixture(t, candidate, "../dibd", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16")
	old := executeAppServiceCommand
	t.Cleanup(func() { executeAppServiceCommand = old })
	var daemon *exec.Cmd
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		out, err := old(cmd)
		if err == nil && len(cmd.Args) == 2 && cmd.Args[1] == "--service-register" {
			daemon = procexec.Command(t.Context(), candidate, "-dir", f.dir, "-addr", f.addr, "-allow-parallel")
			daemon.Env = append(os.Environ(), "DIBS_NOTIFY=off")
			err = daemon.Start()
		}
		return out, err
	}
	t.Cleanup(func() {
		if daemon != nil && daemon.Process != nil {
			_ = daemon.Process.Kill()
			_ = daemon.Wait()
		}
	})
	out, err := captureStdout(t, func() error { return serviceCommand(nil) })
	if err != nil {
		t.Fatalf("offline configure refused before real startup: %v\n%s", err, out)
	}
	cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.dir), "cut-*", "upgrade-cut.json"))
	if err != nil || len(cuts) != 1 {
		t.Fatalf("startup did not save one cut: %v %v", cuts, err)
	}
	for _, text := range []string{"no daemon", "previous build", "--rollback", filepath.Dir(cuts[0])} {
		if !strings.Contains(out, text) {
			t.Errorf("offline configure omitted %q: %s", text, out)
		}
	}
	cutDir := filepath.Dir(cuts[0])
	cut, err := boardbackup.ReadUpgradeCut(cutDir)
	if err != nil || cut.PreviousVerified || cut.Previous != "" {
		t.Fatalf("startup cut invented a verified previous payload: %+v %v", cut, err)
	}
	restored := filepath.Join(f.home, "offline-restored")
	if err := os.Mkdir(restored, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.StageUpgradeRollback(t.Context(), cutDir, restored, cut.Check.Cut); err != nil {
		t.Fatal(err)
	}
	s, _, err := boardbackup.ReplayUpgradeCut(restored, cut.Check.Cut)
	if err != nil || s.Serial != 2 || len(s.Agents) != 1 {
		t.Fatalf("offline restoration did not reproduce the unfenced board: %v %v", s, err)
	}
	err = upgradeRollbackCmd([]string{"--rollback", "--dry-run"})
	if err == nil || !strings.Contains(err.Error(), "own copy of the previous build") {
		t.Fatalf("automatic rollback must refuse with the real offline recovery path: %v", err)
	}
}

func seedOfflineUpgradeBoard(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "machine"), []byte(machineid.Fingerprint()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte("app-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "app-fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	s := core.NewState("app-fixture", core.DefaultLimits())
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "offline-fixture", NewToken: "scratch-token"},
		{Kind: core.OpSetDesktopApprovalSetting, Token: "scratch-token", SettingValue: "true", SettingKey: core.DesktopApprovalSettingKey},
	} {
		now := time.Now()
		if _, _, err := s.Apply(op, now); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(s.Serial, now, op); err != nil {
			t.Fatal(err)
		}
	}
}
