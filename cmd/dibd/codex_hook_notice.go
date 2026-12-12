// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/plugins"
)

type codexApprovalState struct {
	key  string
	body string
}

func observeCodexApproval(report plugins.CodexHookReport, warnings []clientDriftWarning) codexApprovalState {
	var modified []string
	knownClear := len(report.Hooks) > 0
	for _, hook := range report.Hooks {
		switch hook.Trust {
		case "modified":
			modified = append(modified, fmt.Sprintf("%s:%t", hook.Event, hook.ShippedContent))
		case "trusted", "managed":
		default:
			knownClear = false
		}
	}
	if len(modified) == 0 {
		if knownClear {
			return codexApprovalState{key: "clear"}
		}
		return codexApprovalState{}
	}
	slices.Sort(modified)
	key := sha256.Sum256([]byte(strings.Join(modified, "\x00")))
	var lines []string
	for _, warning := range warnings {
		lines = append(lines, warning.what+"\n"+warning.fix)
	}
	return codexApprovalState{key: hex.EncodeToString(key[:]), body: strings.Join(lines, "\n")}
}

// The receipt remembers only the last measured state. Clearing a real
// episode permits the same symptom to alert again if it recurs.
type codexApprovalReceipt struct {
	Key       string `json:"key"`
	Episode   string `json:"episode,omitempty"`
	Delivered bool   `json:"delivered,omitempty"`
}

func (s codexApprovalState) notify(
	ctx context.Context, dir string, post func(context.Context, string, string) error,
) error {
	if s.key == "" {
		return nil
	}
	return s.send(ctx, filepath.Join(dir, "codex-hook-approval-notice.json"), post)
}

func (s codexApprovalState) send(
	ctx context.Context, path string, post func(context.Context, string, string) error,
) error {
	var receipt codexApprovalReceipt
	// #nosec G304 G703 -- fixed local receipt in the daemon's own data directory.
	raw, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return err
		}
	}
	if s.key == "clear" && receipt.Key == "" {
		return nil
	}
	if s.key != receipt.Key {
		receipt = codexApprovalReceipt{Key: s.key}
		if s.body != "" {
			var episode [16]byte
			_, _ = rand.Read(episode[:])
			receipt.Episode = hex.EncodeToString(episode[:])
		}
		// Record the ID before asking the writer so a retry after an
		// uncertain reply uses the same durable mail operation.
		if err := storeCodexApprovalReceipt(path, receipt); err != nil {
			return err
		}
	}
	if s.body == "" || receipt.Delivered {
		return nil
	}
	if err := post(ctx, receipt.Episode, s.body); err != nil {
		return err
	}
	receipt.Delivered = true
	return storeCodexApprovalReceipt(path, receipt)
}

func storeCodexApprovalReceipt(path string, receipt codexApprovalReceipt) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".hook-approval-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(receipt)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	// #nosec G703 -- atomically replace the fixed local receipt with our own private temp file.
	return os.Rename(f.Name(), path)
}
