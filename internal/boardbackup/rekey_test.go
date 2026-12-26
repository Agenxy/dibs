// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
)

const rekeyMail = "fixture retained ledger mail"

func rekeyFixture(t *testing.T) (source, target string, cut Manifest, legacyID, streamID string) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("private directory enforcement is unavailable")
	}
	source, upgrade, legacyID := stoppedUpgradeFixture(t)
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	rekeyTestWrite(t, filepath.Join(source, "lock"), nil)
	cut = upgrade.Check.Cut
	state, box, err := Replay(source, cut)
	if err != nil {
		t.Fatal(err)
	}
	dest, err := blobstore.New(source, box)
	if err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("fixture attachment data\n"), 9_000)
	upload, err := dest.BeginUpload(int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Abort()
	if _, err := upload.Write(content); err != nil {
		t.Fatal(err)
	}
	streamID, size, err := upload.Commit("")
	if err != nil {
		t.Fatal(err)
	}
	dest.Release(streamID)
	journal, err := ledger.Open(filepath.Join(source, ledgerName), cut.Node, box)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Replay(core.NewState(cut.Node, cut.Limits)); err != nil {
		t.Fatal(err)
	}
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "recipient", NewToken: "recipient-fixture-token"},
		{Kind: core.OpPutBlob, Token: "fixture-token", Blob: streamID, Size: size},
		{Kind: core.OpSendMessage, MsgType: core.MsgNotify, Token: "fixture-token", To: "recipient", Body: rekeyMail},
	} {
		at := time.Now()
		serial := state.Serial
		if _, _, err := state.Apply(op, at); err != nil || state.Serial != serial+1 {
			t.Fatalf("set up %s: %v (serial %d)", op.Kind, err, state.Serial)
		}
		if err := journal.Append(state.Serial, at, op); err != nil {
			t.Fatal(err)
		}
	}
	cut.Serial, cut.Head = state.Serial, journal.HeadHash()
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o700); err != nil {
		t.Fatal(err)
	}
	return source, filepath.Join(out, "copy"), cut, legacyID, streamID
}

func TestRekeyBoardDataPreservesRetainedStateAndChangesEveryCiphertext(t *testing.T) {
	source, target, cut, legacyID, streamID := rekeyFixture(t)
	before := rekeyTree(t, source)
	got, err := RekeyBoardData(t.Context(), source, target, cut.Limits)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cut.Serial != cut.Serial || got.Cut.Node != cut.Node || got.Cut.Head == cut.Head ||
		got.SourceHead != cut.Head || got.Blobs != 2 || !maps.Equal(before, rekeyTree(t, source)) {
		t.Fatalf("wrong cut or changed source: %+v", got)
	}
	rekeyCut := cut
	rekeyCut.Head = got.Cut.Head
	state, newKey, err := Replay(target, rekeyCut)
	if err != nil {
		t.Fatal(err)
	}
	if mail := state.Messages[cut.Serial]; mail == nil || mail.Body != rekeyMail ||
		state.AgentByToken("fixture-token") == nil {
		t.Fatal("snapshot roster or retained tail mail was lost")
	}
	if err := CheckBlobs(t.Context(), target, newKey, state); err != nil {
		t.Fatal(err)
	}
	if err := CheckRestoreStart(target, true); err == nil {
		t.Fatal("the data-only output could be promoted")
	}
	if _, err := os.Stat(filepath.Join(target, "local.secret")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control secret copied: %v", err)
	}
	oldKey, err := ledger.LoadKey(filepath.Join(source, "key"))
	if err != nil {
		t.Fatal(err)
	}
	oldReader, err := ledger.OpenReadOnly(filepath.Join(target, ledgerName), cut.Node, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldReader.Close() }()
	if _, err := oldReader.Replay(core.NewState(cut.Node, cut.Limits)); err == nil {
		t.Fatal("source key could open the destination snapshot")
	}
	for _, id := range []string{legacyID, streamID} {
		if r, err := blobstore.OpenArchiveBlob(target, oldKey, id); err == nil {
			_ = r.Close()
			t.Fatal("source key could open a destination attachment")
		}
	}
	info, err := os.Stat(filepath.Join(target, "key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("destination key is not private: %v, %v", info, err)
	}
}

func TestRekeyBoardDataRefusesLiveOrInvalidSourceAndExistingTarget(t *testing.T) {
	source, target, cut, legacyID, _ := rekeyFixture(t)
	unlock, err := LockStoppedBoard(source)
	if err != nil {
		t.Fatal(err)
	}
	checkRekeyRefusal(t, source, target, cut.Limits, "cannot lock")
	unlock()
	checkRekeyRefusal(t, source, filepath.Join(source, "copy"), cut.Limits, "outside")
	unknown := filepath.Join(source, "unknown-authority.json")
	rekeyTestWrite(t, unknown, nil)
	checkRekeyRefusal(t, source, target, cut.Limits, "unclassified")
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	checkRekeyRefusal(t, source, target, cut.Limits, "new directory")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, ledgerName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rekeyTestWrite(t, path, append(bytes.Clone(raw), []byte("torn record")...))
	checkRekeyRefusal(t, source, target, cut.Limits, "partial final ledger")
	rekeyTestWrite(t, path, raw)
	rel, err := blobstore.BlobFileName(legacyID)
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(source, "blobs", rel)
	rekeyTestWrite(t, blob, []byte("corrupt encrypted attachment"))
	checkRekeyRefusal(t, source, target, cut.Limits, "re-encrypt attachment")
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bad source published a destination: %v", err)
	}
}

func checkRekeyRefusal(t *testing.T, source, target string, limits core.Limits, want string) {
	t.Helper()
	before := rekeyTree(t, source)
	if _, err := RekeyBoardData(t.Context(), source, target, limits); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected %q refusal, got %v", want, err)
	}
	if !maps.Equal(before, rekeyTree(t, source)) {
		t.Fatal("refusal modified the source tree")
	}
}

func TestRekeyBoardDataExitAtPublicationBoundaries(t *testing.T) {
	const exit = 83
	if at := os.Getenv("DIBS_REKEY_TEST_EXIT"); at != "" {
		_, err := rekeyBoardData(t.Context(), os.Getenv("DIBS_REKEY_TEST_SOURCE"),
			os.Getenv("DIBS_REKEY_TEST_TARGET"), core.DefaultLimits(), func(phase string) {
				if phase == at {
					os.Exit(exit)
				}
			})
		t.Fatalf("child exited without reaching %s: %v", at, err)
	}
	for _, at := range []string{"ledger", "blobs", "verified", "published"} {
		t.Run(at, func(t *testing.T) {
			source, target, cut, _, _ := rekeyFixture(t)
			before := rekeyTree(t, source)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := procexec.Command(t.Context(), exe, "-test.run=^TestRekeyBoardDataExitAtPublicationBoundaries$")
			cmd.Env = append(os.Environ(), "DIBS_REKEY_TEST_EXIT="+at, "DIBS_REKEY_TEST_SOURCE="+source,
				"DIBS_REKEY_TEST_TARGET="+target)
			raw, err := cmd.CombinedOutput()
			var failure *exec.ExitError
			if !errors.As(err, &failure) || failure.ExitCode() != exit {
				t.Fatalf("child did not crash at %s: %v\n%s", at, err, raw)
			}
			if !maps.Equal(before, rekeyTree(t, source)) {
				t.Fatal("crash modified the stopped source")
			}
			if at == "published" {
				assertCompleteColdRekey(t, target, cut)
				checkRekeyRefusal(t, source, target, cut.Limits, "new directory")
				return
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-publication exit left a destination: %v", err)
			}
			stages, err := filepath.Glob(filepath.Join(filepath.Dir(target), ".dibs-restore-rekey-*"))
			if err != nil || len(stages) != 1 || CheckRestoreStart(stages[0], true) == nil {
				t.Fatalf("abandoned stage is not safely fenced: %v, %v", stages, err)
			}
			if _, err := RekeyBoardData(t.Context(), source, target, cut.Limits); err != nil {
				t.Fatal(err)
			}
			assertCompleteColdRekey(t, target, cut)
		})
	}
}

func assertCompleteColdRekey(t *testing.T, target string, cut Manifest) {
	t.Helper()
	var marker struct {
		State string `json:"state"`
		RekeyReceipt
	}
	if err := readSmallJSON(filepath.Join(target, RestoreMarker), 16<<10, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.State != rekeyDataState || marker.SourceHead != cut.Head || marker.Cut.Serial != cut.Serial ||
		CheckRestoreStart(target, true) == nil {
		t.Fatalf("published marker is incomplete or permits startup: %+v", marker)
	}
	cut.Head = marker.Cut.Head
	state, box, err := Replay(target, cut)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckBlobs(t.Context(), target, box, state); err != nil {
		t.Fatal(err)
	}
}

func rekeyTree(t *testing.T, dir string) map[string][sha256.Size]byte {
	t.Helper()
	files := make(map[string][sha256.Size]byte)
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			files[path] = [sha256.Size]byte{}
			return nil
		}
		b, err := os.ReadFile(path)
		if err == nil {
			files[path] = sha256.Sum256(b)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func rekeyTestWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
