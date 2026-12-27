// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// The pre-replacement door must keep the last admitted writer's real software,
// not merely accept a new flag or report success without retaining anything.
func TestInstallcheckCommandRetainsLastAdmittedWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("private local upgrade copies are unsupported")
	}
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	root := t.TempDir()
	installed, dir := filepath.Join(root, "installed"), filepath.Join(root, "board")
	for _, folder := range []string{installed, dir} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.RecordServingBuild(dir, "0.0.16"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		cmd := procexec.Command(ctx, "go", "build", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16",
			"-o", filepath.Join(installed, name), "../../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build previous %s: %v\n%s", name, err, out)
		}
	}
	bin := filepath.Join(root, "installcheck")
	build := procexec.Command(ctx, "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build installcheck: %v\n%s", err, out)
	}
	cmd := procexec.Command(ctx, bin, "-retain-from", installed)
	cmd.Env = append(os.Environ(), "HOME="+root, "DIBS_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("retention may not block installation: %v\n%s", err, out)
	}
	cache := boardbackup.UpgradePayloadCache(dir)
	for _, name := range []string{"dibs", "dibd"} {
		got, err := os.ReadFile(filepath.Join(cache, name))
		if err != nil {
			t.Fatalf("successful pre-install command did not retain previous %s: %v\n%s", name, err, out)
		}
		want, err := os.ReadFile(filepath.Join(installed, name))
		if err != nil || string(got) != string(want) {
			t.Fatalf("retained %s is not the installed previous image: %v", name, err)
		}
	}
	t.Run("failed-install retry keeps the admitted cache", func(t *testing.T) {
		before := retainedImages(t, cache)
		appendImageTrailer(t, filepath.Join(installed, "dibs"))
		out := runRetentionCommand(t, bin, installed, root, dir)
		if !strings.Contains(out, "is already retained") || retainedImages(t, cache) != before {
			t.Fatalf("retry replaced the already retained admitted build: %s", out)
		}
	})
	t.Run("space demand refuses before copying", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			// The safe control is an unreadable optional file, and only a Mac
			// install has one. An unreadable dibs or dibd stops the command
			// before the space check; a readable one would fill the disk if
			// the check were gone. The check itself is tested on every system
			// by TestRetainedRecordBoundsAndSpaceRefusal.
			t.Skip("no optional payload file on this system to carry the demand")
		}
		if os.Geteuid() == 0 {
			t.Skip("root bypasses mode 000: this sparse control must be unreadable to bound its I/O safely")
		}
		board := filepath.Join(t.TempDir(), "board")
		if err := os.Mkdir(board, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(board, "ledger.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := boardbackup.RecordServingBuild(board, "0.0.16"); err != nil {
			t.Fatal(err)
		}
		free, err := blobstore.FreeBytesAt(installed)
		if err != nil || free > math.MaxInt64/2-(1<<30) {
			t.Fatalf("setup: cannot represent a sparse demand above measured free space: %d %v", free, err)
		}
		path := filepath.Join(installed, "dibs-presence")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o000)
		if err != nil {
			t.Fatal(err)
		}
		// ftruncate creates a hole, not allocated content. Keep it unreadable
		// and prove that below: removing the space check must fail promptly,
		// never hash or materialize this logical demand onto the disk.
		err = file.Truncate(int64(free)*2 + (1 << 30))
		closeErr := file.Close()
		t.Cleanup(func() { _ = os.Remove(path) })
		if err != nil || closeErr != nil {
			t.Fatalf("setup sparse demand: %v %v", err, closeErr)
		}
		if probe, err := os.Open(path); !os.IsPermission(err) {
			if probe != nil {
				_ = probe.Close()
			}
			t.Fatalf("setup cannot safely bound the sparse control's read: %v", err)
		}
		out := runRetentionCommand(t, bin, installed, root, board)
		if !strings.Contains(out, "pre-upgrade copy needs") || !strings.Contains(out, "installation continues") {
			t.Fatalf("actual command skipped the space refusal: %s", out)
		}
		stages, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(board), ".dibs-previous-*"))
		if err != nil || len(stages) != 0 {
			t.Fatalf("space refusal left copy stages: %v %v", stages, err)
		}
		if _, err := os.Lstat(boardbackup.UpgradePayloadCache(board)); !os.IsNotExist(err) {
			t.Fatalf("space refusal published a partial payload: %v", err)
		}
	})
	t.Run("damaged cache cannot replace missing installed software", func(t *testing.T) {
		appendImageTrailer(t, filepath.Join(cache, "dibs"))
		if err := os.Remove(filepath.Join(installed, "dibd")); err != nil {
			t.Fatal(err)
		}
		before := retainedImages(t, cache)
		out := runRetentionCommand(t, bin, installed, root, dir)
		if !strings.Contains(out, "damage record") || !strings.Contains(out, "installation continues") {
			t.Fatalf("damage must warn without blocking the install: %s", out)
		}
		if retainedImages(t, cache) != before {
			t.Fatal("failed retention overwrote its existing cache")
		}
		stages, err := filepath.Glob(filepath.Join(filepath.Dir(cache), ".dibs-previous-*"))
		if err != nil || len(stages) != 0 {
			t.Fatalf("failed retention left unpublished stages: %v %v", stages, err)
		}
	})
	t.Run("legacy cache does not require a damage receipt", func(t *testing.T) {
		if err := os.Remove(filepath.Join(cache, "retained-payload.json")); err != nil {
			t.Fatal(err)
		}
		before := retainedImages(t, cache)
		out := runRetentionCommand(t, bin, installed, root, dir)
		if !strings.Contains(out, "is already retained") || retainedImages(t, cache) != before {
			t.Fatalf("legacy cache was rejected or overwritten: %s", out)
		}
	})
	for _, version := range []string{"", "devel", "devel+abcdef123456.dirty", "0.0.17"} {
		t.Run("unusable admitted writer "+version, func(t *testing.T) {
			board := filepath.Join(t.TempDir(), "board")
			if err := os.Mkdir(board, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(board, "ledger.jsonl"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if version != "" {
				if err := boardbackup.RecordServingBuild(board, version); err != nil {
					t.Fatal(err)
				}
			}
			out := runRetentionCommand(t, bin, installed, root, board)
			if !strings.Contains(out, "installation continues") {
				t.Fatalf("unusable prior identity did not warn: %s", out)
			}
			if _, err := os.Lstat(boardbackup.UpgradePayloadCache(board)); !os.IsNotExist(err) {
				t.Fatalf("unusable prior identity created a cache: %v", err)
			}
		})
	}
}

func runRetentionCommand(t *testing.T, bin, installed, home, dir string) string {
	t.Helper()
	cmd := procexec.Command(t.Context(), bin, "-retain-from", installed)
	cmd.Env = append(os.Environ(), "HOME="+home, "DIBS_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("retention must not block install: %v\n%s", err, out)
	}
	return string(out)
}

func retainedImages(t *testing.T, dir string) [2][32]byte {
	t.Helper()
	var sums [2][32]byte
	for i, name := range []string{"dibs", "dibd"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		sums[i] = sha256.Sum256(body)
	}
	return sums
}

func appendImageTrailer(t *testing.T, path string) {
	t.Helper()
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	version, err := build.ArtifactVersion(info)
	if err != nil || version != "0.0.16" {
		t.Fatalf("setup previous image has wrong build identity: %q %v", version, err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Go build identity survives a harmless trailer. This exercises damage
	// detection, not the simpler missing-version or unreadable-image branch.
	trailer := []byte("\nfixture copy-time damage\n")
	if bytes.HasSuffix(body, trailer) {
		t.Fatal("setup would not introduce fresh image damage")
	}
	if err := os.WriteFile(path, append(body, trailer...), 0o700); err != nil {
		t.Fatal(err)
	}
	info, err = buildinfo.ReadFile(path)
	if err != nil {
		t.Fatal("setup lost Go build identity after damage:", err)
	}
	if after, err := build.ArtifactVersion(info); err != nil || after != version {
		t.Fatalf("setup changed build identity instead of only damaging the copy: %q %v", after, err)
	}
}

func TestInstallcheckSkipsProfilesWithoutLocalLedger(t *testing.T) {
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "installcheck")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := procexec.Command(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("setup installcheck: %v %s", err, out)
	}
	for _, kind := range []string{"absent", "fresh", "joined"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			board := filepath.Join(root, "profile")
			if kind != "absent" {
				if err := os.Mkdir(board, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "joined" {
				if err := os.WriteFile(filepath.Join(board, paths.JoinedHostMode), []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := runRetentionCommand(t, bin, filepath.Join(root, "no-prior-install"), root, board)
			if out != "" {
				t.Fatalf("%s profile without a local ledger emitted a spurious warning: %s", kind, out)
			}
			if _, err := os.Lstat(boardbackup.UpgradeStore(board)); !os.IsNotExist(err) {
				t.Fatalf("%s profile initialized upgrade state: %v", kind, err)
			}
		})
	}
}
