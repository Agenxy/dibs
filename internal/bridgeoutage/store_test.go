// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func testStore(t *testing.T) Store {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("Unix no-follow receipt storage")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	return Store{Dir: dir, Binding: key, Current: func() (string, error) { return key, nil }}
}

func TestReceiptClaimIsPrivatePersistentAndSharedAcrossConcurrentClaimers(t *testing.T) {
	s := testStore(t)
	var wins atomic.Int32
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			won, err := s.Claim()
			if err != nil && !paths.LockHeldElsewhere(err) {
				t.Error(err)
			}
			if won {
				wins.Add(1)
			}
		})
	}
	group.Wait()
	if wins.Load() != 1 {
		t.Fatal("overlapping claimers got more than one post permission", wins.Load())
	}
	restarted := Store{Dir: s.Dir, Binding: s.Binding, Current: s.Current}
	record, err := restarted.Load()
	if err != nil || !record.Attempted {
		t.Fatal("restart lost attempted receipt", record, err)
	}
	for _, name := range []string{StateFile, LockFile} {
		if err := localtransport.PrivateSingleLinkFile(filepath.Join(s.Dir, name)); err != nil {
			t.Fatal("receipt/lock not private", err)
		}
	}
	if won, err := restarted.Claim(); err != nil || won {
		t.Fatal("restart reposted the same outage", won, err)
	}
	if err := restarted.Clear(); err != nil {
		t.Fatal(err)
	}
	if won, err := restarted.Claim(); err != nil || !won {
		t.Fatal("new episode could not claim after verified recovery", won, err)
	}
}

func TestReceiptProcessClaim(t *testing.T) {
	dir := os.Getenv("DIBS_TEST_OUTAGE_RECEIPT_PROCESS")
	if dir == "" {
		return
	}
	key := strings.Repeat("c", 64)
	s := Store{Dir: dir, Binding: key, Current: func() (string, error) { return key, nil }}
	won, err := s.Claim()
	if err != nil && !paths.LockHeldElsewhere(err) {
		t.Fatal(err)
	}
	if won {
		t.Log("unique-outage-post-permission")
	}
}

func TestActualProcessesShareAndRetainOneReceiptClaim(t *testing.T) {
	s := testStore(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	results := make(chan string, 4)
	for range 4 {
		go func() {
			cmd := procexec.Command(ctx, self, "-test.run=^TestReceiptProcessClaim$", "-test.v")
			cmd.Env = append(os.Environ(), "DIBS_TEST_OUTAGE_RECEIPT_PROCESS="+s.Dir)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Error("independent process claim", string(out), err)
			}
			results <- string(out)
		}()
	}
	winners := 0
	for range 4 {
		winners += strings.Count(<-results, "unique-outage-post-permission")
	}
	if winners != 1 {
		t.Fatal("actual processes did not share one durable attempt", winners)
	}
	cmd := procexec.Command(ctx, self, "-test.run=^TestReceiptProcessClaim$", "-test.v")
	cmd.Env = append(os.Environ(), "DIBS_TEST_OUTAGE_RECEIPT_PROCESS="+s.Dir)
	if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(out), "unique-outage-post-permission") {
		t.Fatal("later process repeated the persisted attempt", string(out), err)
	}
}

func TestUnknownReceiptAndChangedProfileCannotAuthorizePosting(t *testing.T) {
	for _, kind := range []string{"corrupt", "trailing", "missing-attempted", "public", "symlink", "hardlink", "profile-changed"} {
		t.Run(kind, func(t *testing.T) {
			s := testStore(t)
			path := filepath.Join(s.Dir, StateFile)
			body := `{"version":1,"binding":"` + s.Binding + `","attempted":true}`
			switch kind {
			case "corrupt":
				body = "unknown"
			case "trailing":
				body += " {}"
			case "missing-attempted":
				body = `{"version":1,"binding":"` + s.Binding + `"}`
			}
			outside := filepath.Join(t.TempDir(), "unmodified")
			if err := os.WriteFile(outside, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(outside, path)
			case "hardlink":
				err = os.Link(outside, path)
			default:
				err = os.WriteFile(path, []byte(body), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "public" {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "profile-changed" {
				s.Current = func() (string, error) { return strings.Repeat("b", 64), nil }
			}
			if won, err := s.Claim(); err == nil || won {
				t.Fatal("unknown state authorized an alert", kind, won, err)
			}
			got, err := os.ReadFile(outside)
			if err != nil || string(got) != body {
				t.Fatal("refusal modified an external alias", err)
			}
		})
	}
}
