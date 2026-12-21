// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

const (
	principalArgument = "_dibs_principal"
	principalLifetime = time.Minute
)

type principalReceipt struct {
	Session string        `json:"session"`
	Lane    principalLane `json:"lane"`
	Tool    string        `json:"tool"`
	Digest  string        `json:"digest"`
	ChildID string        `json:"child_id,omitempty"`
	Expires time.Time     `json:"expires"`
}

type principalLane struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

func principalDirectory(dir string) string { return filepath.Join(dir, "bridge-principals") }

func ownPrincipalLane(dir, session string) bool {
	live, ok := readPrincipalLane(filepath.Join(principalDirectory(dir), "lane-"+session), session)
	return ok && live == (principalLane{PID: os.Getpid(), Start: bridgeStarted()})
}

func publishPrincipalLane(dir, session string) error {
	folder := principalDirectory(dir)
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return err
	}
	if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := localtransport.CheckDirectoryBoundary(folder); err != nil {
		return err
	}
	path := filepath.Join(folder, "lane-"+session)
	lease := principalLane{PID: os.Getpid(), Start: bridgeStarted()}
	if current, ok := readPrincipalLane(path, session); ok && current == lease {
		return nil
	}
	// The fast read can coincide with another bridge publishing its marker.
	// Only remove an invalid marker after the publisher has left this lock.
	unlock, err := lockScopedNonceStore(filepath.Join(dir, nonceStore))
	if err != nil {
		return err
	}
	defer unlock()
	return claimPrincipalLane(path, session, lease)
}

func claimPrincipalLane(path, session string, lease principalLane) error {
	current, ok := readPrincipalLane(path, session)
	if ok {
		if current == lease {
			return nil
		}
		return errors.New("another bridge owns the qualified Claude Code lane")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writePrincipalFile(path, lease)
}

func readPrincipalLane(path, session string) (principalLane, bool) {
	raw, err := localtransport.ReadPrivateSingleFile(path)
	var lane principalLane
	if err != nil || json.Unmarshal(raw, &lane) != nil {
		return lane, false
	}
	_, ok := harnessenv.ClaudeProcessForBridge(lane.PID, lane.Start, session)
	return lane, ok
}

func hookPrincipal() {
	var in struct {
		Event     string         `json:"hook_event_name"`
		Session   string         `json:"session_id"`
		Agent     string         `json:"agent_id"`
		Tool      string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.NewDecoder(io.LimitReader(os.Stdin, bridgeMaxLine)).Decode(&in) != nil ||
		in.Event != "PreToolUse" || !core.LooksLikeThreadID(in.Session) || in.ToolInput == nil {
		return
	}
	tool, ok := strings.CutPrefix(in.Tool, "mcp__plugin_dibs_dibs__")
	if !ok || tool == "" {
		return
	}
	dir, err := paths.SelectDir(false)
	if err != nil {
		return
	}
	folder := principalDirectory(dir.Dir)
	if localtransport.CheckDirectoryBoundary(folder) != nil {
		return
	}
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+in.Session), in.Session)
	if !ok {
		return
	}
	out := stampPrincipalInput(folder, in.Session, lane, tool, in.Agent, in.ToolInput, time.Now())
	if len(out) > 0 {
		fmt.Println(string(out))
	}
}

func stampPrincipalInput(
	folder, session string, lane principalLane, tool, childID string, input map[string]any, now time.Time,
) []byte {
	delete(input, principalArgument)
	key, digest := mintNonce(), principalArgumentsDigest(input)
	if key == "" || digest == "" {
		return nil
	}
	prunePrincipalReceipts(folder, now)
	receipt := principalReceipt{
		Session: session, Lane: lane, Tool: tool, Digest: digest, ChildID: childID,
		Expires: now.Add(principalLifetime),
	}
	if writePrincipalFile(filepath.Join(folder, "call-"+key), receipt) != nil {
		return nil
	}
	input[principalArgument] = key
	body, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse",
		"updatedInput":  input,
	}})
	return body
}

func principalArgumentsDigest(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func consumePrincipalReceipt(
	folder, session string, lane principalLane, tool, key string, args map[string]any, now time.Time,
) (principalReceipt, bool) {
	var receipt principalReceipt
	if len(key) != 64 {
		return receipt, false
	}
	if _, err := hex.DecodeString(key); err != nil {
		return receipt, false
	}
	path := filepath.Join(folder, "call-"+key)
	raw, err := localtransport.ReadPrivateSingleFile(path)
	if err != nil || json.Unmarshal(raw, &receipt) != nil ||
		receipt.Session != session || receipt.Lane != lane || receipt.Tool != tool ||
		receipt.Digest == "" || principalArgumentsDigest(args) != receipt.Digest ||
		!receipt.Expires.After(now) || receipt.Expires.Sub(now) > principalLifetime {
		return principalReceipt{}, false
	}
	if err := os.Remove(path); err != nil {
		return principalReceipt{}, false
	}
	return receipt, true
}

func writePrincipalFile(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	// #nosec G304 -- a fixed private directory and a validated or generated name.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	return errors.Join(err, f.Close())
}

func prunePrincipalReceipts(folder string, now time.Time) {
	// #nosec G304 -- the checked private receipt directory.
	d, err := os.Open(folder)
	if err != nil {
		return
	}
	defer func() { _ = d.Close() }()
	entries, _ := d.ReadDir(32)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "call-") {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > principalLifetime {
			_ = os.Remove(filepath.Join(folder, entry.Name()))
		}
	}
}
