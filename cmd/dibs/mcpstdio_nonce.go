// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/paths"
)

// The nonce lives where the HARNESS can find it, not where the agent's context
// can.
//
// This is the product's central failure, and an agent building on top of Dibs
// stated it better than the source did: "An agent cannot be relied on to carry
// a secret across a context boundary." A persistent agent is told to keep a
// nonce, because the nonce is the only credential that survives a restart. Then
// its context ends, which is the event the nonce exists for, and the nonce goes
// with it. The next session registers under the same name with a new nonce,
// becomes a SIBLING, and cannot read a word of its predecessor's mail.
//
// Measured, on the board this was written against: nine rows for five roles.
// dibs-maintainer, -2 and -3. codex-root and -2. codex-1 and -2. web-lead and
// -2. Every one is the same event. One of them I created myself while fixing
// the others, and one agent reproduced it twice in a day, the second time
// having been warned by the very response that created the first sibling.
//
// So the bridge keeps it. The bridge is a separate process, spawned once per
// session and outliving no context: it is the only participant in this exchange
// with a memory that spans activations and a filesystem to use. A role and
// checkout alone are NOT an identity: two live threads picked the same role,
// the bridge handed both the cached nonce, and their registers kept revoking
// each other's tokens (187303, ledger 179998/180001 and 141903/142025).
//
// The cache now also names the harness's own thread/session, or this bridge's
// measured process incarnation when no harness id exists. The first session
// claims the old project/name cache once, into a separate versioned file; later
// sessions get independent credentials. Unknown evidence supplies no nonce.
//
// The agent's own word still wins. A nonce it supplies is used, then stored
// after acceptance. This only fills a blank.

// nonceStore is the file, under the data directory rather than in the project,
// because a credential does not belong in a tree somebody might commit.
const (
	nonceStore = "harness-nonces.json"
	// Scoped transactions hold a kernel lock, so one fixed scratch name is
	// sufficient. The next lock holder removes it if a writer was interrupted.
	scopedNoncePending = ".nonces-scoped-pending"
	legacyNoncePending = ".nonces-legacy-pending"
	// Existing material remains readable. New writes after compaction must
	// fit this budget without discarding protected credentials.
	scopedNonceWriteBudget = 160 << 20
)

var (
	nonceStoreWriteLimit      = scopedNonceWriteBudget
	errScopedNonceWriteBudget = errors.New("scoped recovery cache write budget exceeded")
	errNonceStoreUnavailable  = errors.New("recovery cache location is unavailable")
)

// rememberedNonce returns the nonce this harness last used for `name` in this
// project, or "".
func rememberedNonce(project, name string) string {
	if project == "" || name == "" {
		return ""
	}
	candidates := nonceCandidates(project, name)
	if len(candidates) == 1 {
		return candidates[0]
	}
	return ""
}

func recordNonce(project, name, nonce, scope string) error {
	if project == "" || name == "" || (nonce == "" && scope == "") {
		return nil
	}
	return updateNonceStore(name, func(all map[string]string) bool {
		changed := nonce != "" && recordNonceIn(all, project, name, nonce, false)
		if scope != "" {
			changed = noteNonceScopeUse(all, name, scope, time.Now()) || changed
		}
		return changed
	})
}

// Selection stays durable before stdout. Expiry is separate housekeeping,
// called only after a successfully flushed reply, never while choosing a nonce.
func maintainAcceptedNonceScope(name string) {
	// Do not hold the credential lock during a native inventory. Another
	// bridge's pre-reply credential transaction must not wait on housekeeping.
	now := time.Now()
	all, err := readNonceStore(nonceStorePath(name))
	if err != nil || !nonceSweepDue(all, now) {
		return
	}
	uses, _ := scopedNonceRetentionInputs(all, name)
	inventory := nonceInventory{uses: uses}
	for _, use := range uses {
		if use.Kind == "bridge-process" && use.PID > 1 && use.Start != "" {
			inventory.live = nonceScopeProcesses()
			break
		}
	}
	if err := updateNonceStore(name, func(all map[string]string) bool {
		return maintainNonceScopes(all, name, now, inventory)
	}); err != nil {
		slog.Warn("could not finish recovery cache housekeeping")
	}
}

func updateNonceStore(name string, change func(map[string]string) bool) error {
	path := nonceStorePath(name)
	if path == "" {
		return errNonceStoreUnavailable
	}
	// Serialised, and written atomically.
	//
	// This was an unlocked read-modify-truncate-write of a file every bridge on
	// the machine shares, and a fleet starts many bridges at once. Two of them
	// interleaving lose each other's entries; one interrupted between truncate
	// and write leaves invalid JSON, and loadNonces treats a decode failure as
	// an empty map, so a single bad write discards EVERY remembered identity on
	// the machine. Each lost entry is a fresh nonce and therefore a sibling
	// agent that cannot read its predecessor's mail, which is the failure this
	// store exists to prevent. Found by a pre-release review.
	//
	// A lock file for the read-modify-write, and a temp-and-rename for the write
	// itself: rename is atomic, so a reader sees either the old file or the new
	// one and never a half-written one. Recording an accepted selection is best
	// effort; the automatic transaction refuses before forwarding on failure.
	guard, err := lockScopedNonceStore(noncePath())
	if err != nil {
		return err
	}
	defer guard()
	if path == noncePath() {
		unlock := lockNonces(path)
		defer unlock()
	}

	all, err := readNonceStore(path)
	if err != nil {
		return err // never replace a damaged store with an empty one
	}
	if change(all) {
		return writeNonces(path, all)
	}
	return nil
}

func recordNonceIn(all map[string]string, project, name, nonce string, chosen bool) bool {
	key := nonceKey(project, name)
	canonical := canonicalNonceKey(project, name)
	// Old bridges keep reading their exact legacy spelling. Never replace a
	// different credential there; keep every canonical credential as well so
	// an explicit change cannot erase a still-owned identity's recovery secret.
	saved := canonical + "\x00" + fmtNonceDigest(nonce)
	choice := canonical + "\x00choice"
	keepExact := !strings.HasPrefix(name, scopedNamePrefix) || canonical != "dir:v1:"+key
	current := all[canonical]
	if current == "" && strings.HasPrefix(name, scopedNamePrefix) {
		current = all[choice] // the canonical copy may have been compacted
	}
	if current == nonce && all[saved] == nonce &&
		(!keepExact || all[key] != "") && (!chosen || all[choice] == nonce) {
		return false
	}
	if keepExact && all[key] == "" {
		all[key] = nonce
	}
	all[canonical], all[saved] = nonce, nonce
	if chosen {
		all[choice] = nonce // explicit/pinned intent survives removal of the pin
	}
	return true
}

func writeNonces(path string, all map[string]string) error {
	scoped := filepath.Base(path) == scopedNonceStore
	if scoped {
		compactNonceChoices(all)
	}
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if scoped && len(b) > nonceStoreWriteLimit {
		return fmt.Errorf("%w (%d bytes)", errScopedNonceWriteBudget, nonceStoreWriteLimit)
	}
	return writeNonceDocument(path, b, scoped)
}

// Publish already prepared bytes without any row-policy change. Explicit
// retirement/undo cannot run ordinary compaction over unrelated scopes.
func writeNonceDocument(path string, b []byte, scoped bool) error {
	// 0600: this is a credential. The directory is the daemon's own, already
	// holding the local secret and the ledger key.
	tmp, err := createNonceTemp(filepath.Dir(path), scoped)
	if err != nil {
		return err
	}
	name2 := tmp.Name()
	defer func() { _ = os.Remove(name2) }() // no-op once the rename succeeds
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name2, path); err != nil {
		return err
	}
	return syncNonceDirectory(path)
}

func createNonceTemp(dir string, scoped bool) (*os.File, error) {
	name := legacyNoncePending
	if scoped {
		name = scopedNoncePending
	}
	// #nosec G304 -- both named scratch files are under the shared kernel lock.
	return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

// lockNonces serialises the read-modify-write above across bridge processes.
//
// A lock FILE rather than flock, because the bridge cross-compiles to four
// targets and the advisory-lock APIs differ across them; an exclusive create is
// the one primitive that means the same thing everywhere. Bounded: a lock older
// than the timeout is assumed to belong to a bridge that died holding it and is
// taken, because losing a nonce costs a sibling and blocking forever costs the
// registration.
func lockNonces(path string) func() {
	lock := path + ".lock"
	deadline := time.Now().Add(2 * time.Second)
	for {
		// #nosec G304 -- `lock` is noncePath() with a fixed suffix, and
		// noncePath is DIBS_DIR or ~/.dibs with a constant filename. Never
		// caller input; the same path the store beside it already uses.
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lock) }
		}
		if fi, serr := os.Stat(lock); serr == nil && time.Since(fi.ModTime()) > 10*time.Second {
			_ = os.Remove(lock) // stale: whoever held it is gone
			continue
		}
		if time.Now().After(deadline) {
			// Proceed unserialised rather than drop the identity. The write
			// below is still atomic, so the worst case is a lost entry and not
			// a corrupt file.
			return func() {}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mintNonce generates one when neither the agent nor the store has one.
//
// 256 bits, well past the >=128 the protocol asks for. The agent never sees it
// unless it looks at its own registration, which is fine: it is the harness's
// copy, and the agent supplying its own still wins.
func mintNonce() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "" // no entropy: register without one rather than with a guessable one
	}
	return hex.EncodeToString(b)
}

func nonceKey(project, name string) string { return project + "\x00" + name }

func canonicalNonceKey(project, name string) string {
	return "dir:v1:" + paths.Canonical(project) + "\x00" + name
}

func fmtNonceDigest(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

// Credentials are grouped by a real directory on this machine, never by a
// case-folded string. Missing/unreadable paths keep their exact legacy key.
// A 17th distinct credential is returned to the admission gate as an error,
// rather than truncating the group to 16 and silently choosing a subset.
func nonceCandidates(project, name string) []string {
	all, _ := readNonceStore(nonceStorePath(name))
	return nonceCandidatesIn(all, project, name)
}

func nonceCandidatesIn(all map[string]string, project, name string) []string {
	if project == "" || name == "" {
		return nil
	}
	canonical := canonicalNonceKey(project, name)
	if chosen := all[canonical+"\x00choice"]; chosen != "" {
		return []string{chosen}
	}
	seen := map[string]bool{}
	add := func(nonce string) {
		if nonce != "" {
			seen[nonce] = true
		}
	}
	add(all[nonceKey(project, name)])
	add(all[canonical])
	current, _ := os.Stat(project)
	for key, nonce := range all {
		if strings.HasPrefix(key, canonical+"\x00") || nonceAliasOf(key, name, current) {
			add(nonce)
		}
		if len(seen) > core.MaxRecoveryNonces {
			break
		}
	}
	out := make([]string, 0, len(seen))
	for nonce := range seen {
		out = append(out, nonce)
	}
	sort.Strings(out)
	return out
}

func nonceAliasOf(key, name string, current os.FileInfo) bool {
	if current == nil || !current.IsDir() {
		return false
	}
	other, role, found := strings.Cut(key, "\x00")
	if !found || role != name || strings.HasPrefix(other, "dir:v1:") {
		return false
	}
	old, err := os.Stat(other)
	return err == nil && os.SameFile(current, old)
}

func noncePath() string {
	dir := os.Getenv("DIBS_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".dibs")
	}
	return filepath.Join(dir, nonceStore)
}

func loadNonces() map[string]string {
	out := map[string]string{}
	path := noncePath()
	if path == "" {
		return out
	}
	b, err := os.ReadFile(path) // #nosec G304 -- a fixed filename under the data directory
	if err != nil {
		return out
	}
	if json.Unmarshal(b, &out) != nil {
		return map[string]string{}
	}
	return out
}

// projectKey is the identity of "this checkout", from what the bridge already
// discovered for the registration.
//
// The repository root where there is one, because two sessions in different
// subdirectories of one checkout are the same project and must reattach to the
// same agent. Falls back to the working directory, which is what a tree with no
// git still has. Empty when neither is known, and then nothing is remembered:
// guessing here would attach one project's identity to another.
func projectKey(args map[string]any) string {
	for _, k := range []string{"repo_dir", "cwd"} {
		v, _ := args[k].(string)
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if k == "repo_dir" {
			// .git is the marker, not the project: two worktrees of one
			// repository are one project here.
			return filepath.Clean(strings.TrimSuffix(filepath.Clean(v),
				string(filepath.Separator)+".git"))
		}
		// Resolved HERE, from cwd, because repo_dir never arrives at this point.
		//
		// This function said it keys by the repository root and listed repo_dir
		// first, which reads as though one would be supplied. Nothing supplies
		// it: the daemon fills repo_dir in during registration, and this runs in
		// the bridge, before the request is sent. So every ordinary session fell
		// through to cwd and was keyed by the exact subdirectory it started in.
		// Launching one role from the repository root and once from cmd/dibs
		// produced two agents, which is the sibling failure this whole store
		// exists to prevent, arrived at from the other side.
		//
		// Walked rather than shelled out: this is on the path of every
		// registration, and `git rev-parse` is a subprocess to answer a question
		// a directory walk answers exactly.
		return repoRootOf(filepath.Clean(v))
	}
	return ""
}

// repoRootOf walks up for the checkout containing dir, or returns dir.
//
// A worktree's `.git` is a FILE rather than a directory, and it is still the
// marker: both spellings mean "a checkout starts here".
func repoRootOf(dir string) string {
	for cur := dir; ; {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return dir // no checkout above it: the directory is the project
		}
		cur = parent
	}
}

// enrichNonce is the decision, split from the JSON plumbing that calls it so it
// can be tested without a bridge, a harness, or a daemon.
//
// AGENTS.md: test the decision, not the wrapper. The wrapper is one map
// assignment; the decision is which of three sources the credential comes from,
// and it is the one with the product failure in it.
func enrichNonce(args map[string]any, pinned, scope string) error {
	name, _ := args["name"].(string)
	if name == "" || scope == "" {
		return nil
	}
	role := name
	project := projectKey(args)
	// An operator who pinned DIBS_AGENT_NONCE has said which identity this is,
	// and nothing here may argue with it.
	//
	// This ran BEFORE setPinnedIdentity attaches the header, and injected the
	// remembered nonce into the arguments. The daemon then applies its own rule
	// that an agent's stated nonce beats a transport one, correctly, and the
	// result was that the bridge's memory silently outranked the operator's
	// configuration: a session started with a pinned identity reattached to
	// whichever agent the bridge happened to remember, redirecting its mail and
	// its history while appearing to honour the config. Reproduced by a
	// pre-release review, which registered two siblings and watched the bridge
	// pick the wrong one.
	//
	// The registration reply records the explicit choice for a later run.
	// Rejected attempts never allocate filesystem entries for their scopes.
	if supplied, _ := args["nonce"].(string); supplied != "" || pinned != "" {
		return nil
	}
	if supplied := args["recovery_nonces"]; supplied != nil {
		return nil // explicit candidate group is validated by the daemon
	}
	candidates, err := scopedNoncePlan(project, role, scope, "")
	if err != nil {
		return err
	}
	if len(candidates) > 1 {
		args["recovery_nonces"] = candidates
		return nil // proof is required; never probe a candidate here
	}
	nonce := ""
	if len(candidates) == 1 {
		nonce = candidates[0]
	}
	if nonce != "" {
		args["nonce"] = nonce
	}
	return nil
}
