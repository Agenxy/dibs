// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"

	"github.com/agenxy/dibs/internal/liveness"
)

// Waking a closed Claude Code session in the Claude app.
//
// A Claude Code session in the desktop app is reached through its own socket,
// which exists only while its process runs. The app keeps that process alive
// while the app is open, so the case left is a session whose process has
// ended: the app was quit, or the session was never reopened after a restart.
// For that the app has its own link, claude://code/continue?session=<id>,
// which opens the session and starts its process. Measured 2026-10-01 on the
// installed app: a closed session's process was up 2 seconds after the link
// opened, and its SessionStart hook reached Dibs and resolved to its agent.
// The socket wake then delivers as it would to any running session.
//
// The link takes the APP's id for the session (local_...), not Claude Code's;
// the app keeps both in its session records, so the mapping is read, never
// guessed.

// processAlive is the cross-platform liveness check the daemon already uses:
// syscall.Kill does not exist on Windows, and that broke the build there.
var processAlive = liveness.New()

// localSessionID is the shape the app accepts, from its own link handler.
var localSessionID = regexp.MustCompile(`^local_[A-Za-z0-9-]{1,64}$`)

func claudeSupportDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions")
}

// ClaudeLocalSession is the Claude app's id for a Claude Code session, or ""
// when the app has no record of it (a terminal session, say) or it is archived.
func ClaudeLocalSession(cliSession string) string {
	return ClaudeAppSession("", cliSession)
}

// ClaudeHostSession resolves a CLI identity through the sidecar written by
// Claude Code. Conflicting sidecars establish no app session.
func ClaudeHostSession(known ...string) string {
	local := ""
	for s := range claudeSessionSidecars {
		if !localSessionID.MatchString(s.HostSessionID) || !slices.Contains(known, s.SessionID) {
			continue
		}
		if local != "" && local != s.HostSessionID {
			return ""
		}
		local = s.HostSessionID
	}
	return local
}

// IsClaudeAppSession reports whether s has the shape of the app's own session
// id (local_...), the only shape its continue link accepts.
func IsClaudeAppSession(s string) bool { return localSessionID.MatchString(s) }

// ClaudeAppSession finds the app session that a Claude Code session belongs
// to, by LINEAGE rather than by its current id.
//
// The app's id for a session (local_...) is stable; the Claude Code session id
// inside it is not. Each resume starts a new one and the app moves the old one
// into priorCliSessionIds. Dibs knows an agent by the Claude Code session it
// last saw, so matching only the current id lost every agent whose session had
// been resumed even once: k7-dev on 2026-10-10 was escalated to the person as
// unreachable while the app still held its session, "K7 Dev", with that id in
// its prior list. A record matches when ANY id in its lineage is known.
//
// hint is the app session the agent's own bridge reported (AgentInfo
// AppSession). It is a claim, so it is honoured only when that record's
// lineage contains a known id: an agent cannot point Dibs at somebody else's
// session. Otherwise a record running a known id now beats one that only
// lists it as prior, and among those the most recently active wins.
func ClaudeAppSession(hint string, known ...string) string {
	local, _ := ClaudeAppSessionNow(hint, known...)
	return local
}

// ClaudeAppSessionNow is ClaudeAppSession plus the Claude Code id that app
// session runs as NOW, which is the id its live process and socket carry.
func ClaudeAppSessionNow(hint string, known ...string) (local, current string) {
	dir := claudeSupportDir()
	want := map[string]bool{}
	for _, k := range known {
		if isThreadID(k) {
			want[k] = true
		}
	}
	if dir == "" || len(want) == 0 {
		return "", ""
	}
	best, bestCLI, bestRank, bestActivity := "", "", 0, int64(-1)
	for _, rec := range claudeRecords(dir) {
		rank := rec.lineageRank(want)
		if rank == 0 {
			continue
		}
		if hint != "" && rec.SessionID == hint {
			return rec.SessionID, rec.CLISessionID // the bridge's claim, confirmed by the app's own lineage
		}
		if rank > bestRank || (rank == bestRank && rec.LastActivityAt > bestActivity) {
			best, bestCLI, bestRank, bestActivity = rec.SessionID, rec.CLISessionID, rank, rec.LastActivityAt
		}
	}
	return best, bestCLI
}

// claudeRecord is the part of the app's session record the mapping reads.
type claudeRecord struct {
	SessionID          string   `json:"sessionId"`
	CLISessionID       string   `json:"cliSessionId"`
	PriorCLISessionIDs []string `json:"priorCliSessionIds"`
	IsArchived         bool     `json:"isArchived"`
	LastActivityAt     int64    `json:"lastActivityAt"`
}

// readClaudeRecord reads one record, refusing an archived one and an id the
// app's link would not accept.
func readClaudeRecord(f string) (claudeRecord, bool) {
	var rec claudeRecord
	raw, err := os.ReadFile(f) //nolint:gosec // the app's own records, under the user's home
	if err != nil || json.Unmarshal(raw, &rec) != nil || rec.IsArchived || !localSessionID.MatchString(rec.SessionID) {
		return rec, false
	}
	return rec, true
}

// lineageRank is 2 when the record runs a known id now, 1 when it lists one
// as prior, and 0 when its lineage holds none of them.
func (r claudeRecord) lineageRank(want map[string]bool) int {
	if want[r.CLISessionID] {
		return 2
	}
	for _, p := range r.PriorCLISessionIDs {
		if want[p] {
			return 1
		}
	}
	return 0
}

// ClaudeLineages maps each unarchived app session's CURRENT Claude Code
// session id to the earlier ids the app has recorded for it. A resume gives
// a session a new id, and Dibs may know the agent only by an earlier one.
//
// The peer cache asks every few seconds: see claudeRecords.
func ClaudeLineages() map[string][]string {
	dir := claudeSupportDir()
	if dir == "" {
		return nil
	}
	out := map[string][]string{}
	for _, rec := range claudeRecords(dir) {
		if !isThreadID(rec.CLISessionID) {
			continue
		}
		for _, p := range rec.PriorCLISessionIDs {
			if isThreadID(p) {
				out[rec.CLISessionID] = append(out[rec.CLISessionID], p)
			}
		}
	}
	return out
}

// claudeRecords is every usable record the app holds, in path order.
//
// The records also hold the app's own session data, so parsing them is the
// expensive part: 567 MB across 1101 files on the machine that found this,
// where one uncached lookup per waiting seat every thirty seconds held the
// daemon at most of a core. A record is parsed again only when its file was
// replaced or its size or modification time changed. EVERY lookup over the
// directory goes through here: the lineage map had this cache for months
// while the lookup beside it parsed everything each time.
func claudeRecords(dir string) []claudeRecord {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*", "local_*.json"))
	claudeRecordCache.Lock()
	defer claudeRecordCache.Unlock()
	seen := make(map[string]bool, len(files))
	var out []claudeRecord
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		seen[f] = true
		c, ok := claudeRecordCache.files[f]
		if !ok || c.info.Size() != info.Size() || !c.info.ModTime().Equal(info.ModTime()) || !os.SameFile(c.info, info) {
			c = cachedClaudeRecord{info: info}
			c.rec, c.usable = parseClaudeRecord(f)
			if c.usable || c.rec.SessionID != "" {
				claudeRecordCache.files[f] = c
			} else {
				delete(claudeRecordCache.files, f) // unread or torn: look again next time
			}
		}
		if c.usable {
			out = append(out, c.rec)
		}
	}
	for f := range claudeRecordCache.files {
		if !seen[f] {
			delete(claudeRecordCache.files, f)
		}
	}
	return out
}

type cachedClaudeRecord struct {
	info   os.FileInfo
	rec    claudeRecord
	usable bool
}

var claudeRecordCache = struct {
	sync.Mutex
	files map[string]cachedClaudeRecord
}{files: map[string]cachedClaudeRecord{}}

// parseClaudeRecord is a var so a test can count what is actually parsed.
var parseClaudeRecord = readClaudeRecord

// ClaudeOpenArgv opens a session in the Claude app by its app id.
func ClaudeOpenArgv(local string) []string {
	if !localSessionID.MatchString(local) {
		return nil
	}
	return []string{"/usr/bin/open", "claude://code/continue?session=" + local}
}

// ClaudeSessionRunning reports whether a Claude Code session's process is
// alive, from the session files Claude Code writes under ~/.claude/sessions.
func ClaudeSessionRunning(cliSession string) bool {
	for s := range claudeSessionSidecars {
		if s.SessionID == cliSession && s.PID > 0 && processAlive.Alive(s.PID) {
			return true
		}
	}
	return false
}

type claudeSessionSidecar struct {
	PID           int    `json:"pid"`
	SessionID     string `json:"sessionId"`
	HostSessionID string `json:"hostSessionId"`
	Entrypoint    string `json:"entrypoint"`
	ProcStart     string `json:"procStart"`
	filename      string
}

func claudeSessionSidecars(yield func(claudeSessionSidecar) bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	files, _ := filepath.Glob(filepath.Join(home, ".claude", "sessions", "*.json"))
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // Claude Code's own session files
		if err != nil {
			continue
		}
		s := claudeSessionSidecar{filename: filepath.Base(f)}
		if json.Unmarshal(raw, &s) == nil && s.SessionID != "" && !yield(s) {
			return
		}
	}
}
