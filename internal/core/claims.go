// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"path"
	"sort"
	"strings"
)

// CleanPath normalizes a claim path: absolute, cleaned, no trailing slash,
// with `/` as the only separator it knows.
//
// A claim is a path an AGENT supplied, recorded in the ledger and replayed
// on whichever machine holds it. filepath.Clean here made the fold depend on
// the host: on Windows it rewrote every `/` to `\`, and every comparison in
// this package, which writes `/`, stopped matching. The first Windows run
// granted an exclusive claim over a file another agent held exclusively
// (issue #113). path.Clean is the host-independent one.
//
// It does NOT fold `\` to `/`. That was the first fix for #113, and it was
// the fold changing what an existing op means: a backslash is an ordinary
// character in a unix filename, so a ledger holding separate claims over
// `/tmp/a\b` and `/tmp/a/b` replayed with them collapsed, and refused a claim
// it had granted. Windows spellings are folded at INGRESS instead
// (engine.normalizeSeparators), which is where an impure fact such as "this
// daemon runs on Windows" belongs: recorded into the op, so replay on any
//
// A UNC ROOT KEEPS ITS TWO SLASHES. `path.Clean` collapses a leading `//`
// to one, and that is not cosmetic here: `//server/share/repo` is a share
// on another machine and `/server/share/repo` is a local directory, so a
// checkout root recorded as the first and a claim cleaned to the second
// are no longer prefix and path. Neither collision rule fires, and two
// hosts working one file in clones of one repository each get an
// exclusive claim on it. Round forty-three of the pre-release review.
//
// EXPORTED BECAUSE THE EDGE NEEDS THE SAME SENTENCE. `paths.Portable`
// held a hand-copy of this function with a comment on each saying the
// two must stay identical, on the reasoning that core may not import a
// package that touches the filesystem. That is true and it is the wrong
// direction: core imports nothing, from internal or anywhere else with
// state, so everything can import core and does not have to copy it.
// One sentence, one implementation, and no guard needed to keep two of
// them agreeing.
func CleanPath(p string) string {
	unc := strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///")
	p = path.Clean(p)
	if unc && !strings.HasPrefix(p, "//") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// pathsOverlap reports whether one path is equal to or an ancestor of the other.
func pathsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// repoPathOf names a path the way every checkout of its repository names it:
// relative to the agent's own worktree root. Empty when the agent is not in a
// checkout, or when the path is outside it, both of which are absences of
// evidence rather than answers.
//
// Pure string work on values the server recorded, because the fold cannot call
// Git. The trailing separator matters: without it a root of /a/wt would swallow
// the unrelated /a/wt2, which is the same prefix bug pathsOverlap exists to
// avoid one level down.
func repoPathOf(l *Agent, path string) string {
	if l == nil || l.Agent == nil {
		return ""
	}
	root := l.Agent.RepoRoot
	if root == "" || root == "/" {
		return ""
	}
	if path == root {
		return "."
	}
	rel, found := strings.CutPrefix(path, root+"/")
	if !found {
		return ""
	}
	return rel
}

// sameProject is positive evidence that two agents are in ONE repository.
//
// Not the negation of differentProjects, and the difference is the whole point:
// that one reports evidence of SEPARATION, so its false covers "the same" and
// "no idea" together. A rule that widens what counts as a collision has to rest
// on the first of those alone. The evidence is the same three facts, ranked as
// differentProjects ranks them: a shared Git common directory, then an equal
// configured remote, then equal root commits.
func sameProject(a, b *Agent) bool {
	if a == nil || b == nil {
		return false
	}
	return SameProject(a.Agent, b.Agent)
}

// SameProject is sameProject on the recorded identities themselves, exported
// because the engine asks the same question of an INDEX: whether the tree an
// index was mined from is the project a declaring agent is in, which decides
// whether that index is a second coordinate system for its declaration
// (issue #39). One rule in one place, so the two answers cannot drift.
func SameProject(x, y *AgentInfo) bool {
	if x == nil || y == nil {
		return false
	}
	return sameRepoIdentity(
		&RepoIdentity{HostID: x.HostID, RepoDir: x.RepoDir, RepoRemote: x.RepoRemote, RepoRoots: x.RepoRoots},
		&RepoIdentity{HostID: y.HostID, RepoDir: y.RepoDir, RepoRemote: y.RepoRemote, RepoRoots: y.RepoRoots},
	)
}

// sameRepoIdentity is the one comparison behind SameProject and the claim rule.
//
// A Git common directory is a PATH, and a path is only evidence on one
// computer: /workspace/repo/.git on two machines is two unrelated
// repositories, and comparing the strings made exclusive claims and the
// write guard block work in a project the other machine has never seen.
// With positive evidence of two hosts, only the machine-independent facts
// count, the remote and the root commits. Found by the pre-release review.
func sameRepoIdentity(x, y *RepoIdentity) bool {
	if x == nil || y == nil {
		return false
	}
	twoHosts := x.HostID != "" && y.HostID != "" && x.HostID != y.HostID
	switch {
	case !twoHosts && x.RepoDir != "" && x.RepoDir == y.RepoDir:
		return true
	case x.RepoRemote != "" && x.RepoRemote == y.RepoRemote &&
		(!twoHosts || !localRemote(x.RepoRemote)):
		return true
	case x.RepoRoots != "" && x.RepoRoots == y.RepoRoots:
		return true
	}
	return false
}

// localRemote reports a remote that names a path on ONE computer rather
// than a server two computers can both reach.
//
// A repository cloned from a directory has a remote like
// `/srv/source.git`, and paths.normalizeLocalRemote records that as
// `file:/srv/source`. That is exactly as machine-bound as RepoDir, which
// this comparison has scoped to one host since the review found it, and
// the remote was left machine-independent beside it: two unrelated
// repositories cloned from the same path on two computers matched, so an
// exclusive claim on one blocked claims and guarded writes in the other,
// in a project that machine has never seen. The root commits, which
// really are machine-independent, still decide it when they are known.
// Round sixty-two of the pre-release review.
//
// The scheme, not a slash: a `file:` remote is the one shape Git gives a
// local path here, and an ssh or https remote reaching a host by name is
// the thing this must NOT scope, since agreeing about it across machines
// is the whole point.
func localRemote(remote string) bool {
	return strings.HasPrefix(remote, "file:")
}

// differentHosts is positive evidence that two agents are on DIFFERENT
// computers. Like differentProjects, absence of evidence is not difference: an
// agent that never supplied a host id, and every agent on every board written
// before the field existed, answers false and keeps colliding exactly as it did.
//
// Three-valued for the same reason SameRepo is. This rule REMOVES collisions,
// so getting it wrong hides a real one, and the conservative answer to "no idea"
// is to go on reporting. That is also what makes an asserted host id tolerable
// here: the worst a wrong value can do to a board on one machine is nothing,
// because on one machine every id is the daemon's own and derived from the
// connection rather than claimed.
func differentHosts(a, b *Agent) bool {
	if a == nil || b == nil || a.Agent == nil || b.Agent == nil {
		return false
	}
	x, y := a.Agent.HostID, b.Agent.HostID
	return x != "" && y != "" && x != y
}

// claimOnAnotherHost is differentHosts for a claim: the machine the claim was
// TAKEN on, as recorded, against the claimant's. A claim written before the
// host was recorded falls back to its holder's current identity, which is
// what it was compared with when it was granted.
func claimOnAnotherHost(me, them *Agent, c *Claim) bool {
	if c == nil || c.Host == "" {
		return differentHosts(me, them)
	}
	if me == nil || me.Agent == nil || me.Agent.HostID == "" {
		return false
	}
	return me.Agent.HostID != c.Host
}

// hostOf is the host id an agent stated, or "".
func hostOf(l *Agent) string {
	if l == nil || l.Agent == nil {
		return ""
	}
	return l.Agent.HostID
}

// The two rules an overlap can fire under, reported so a person can act on the
// right one. "Held by api-2 at /Users/kim/src/api" and "held by api-2 in
// another worktree of this repository" send a reader to different places.
const (
	OverlapByPath = "path" // the same absolute path on this filesystem
	OverlapByRepo = "repo" // the same file of the same repository, named differently
)

// claimOverlap decides whether one existing claim covers the path an agent is
// asking about, and by which rule.
//
// TWO RULES, UNIONED, because one absolute path is not one file.
//
// The absolute rule is what shipped, and it is right whenever both agents are
// looking at the same filesystem through the same names. It misses the case
// this repository is worked in every day: two LINKED WORKTREES of one
// repository. /a/wt1/x.go and /a/wt2/x.go are the same tracked file, edited by
// two agents, and the strings do not overlap, so nothing was reported. The
// declare-time signal already scopes by repository and has since it was
// written; claims never did, so the weaker signal knew about the collision and
// the stronger one did not.
//
// The repository rule closes that, and it is the same rule that will carry
// claims across machines when agents stop sharing a filesystem: a clone on
// another computer names the file the same way once its own root is subtracted.
// See docs/NETWORK.md.
//
// Both halves demand positive evidence. Absolute paths must genuinely overlap;
// the repository must be positively the same, and both relative paths must be
// known. Anything short of that is silence, because a claim conflict that fires
// on an absence of evidence teaches agents to ignore claim conflicts.
func (s *State) claimOverlap(me *Agent, path, repoPath string, c *Claim) (rule string, ok bool) {
	them := s.Agents[c.Agent]
	// AN ABSOLUTE PATH IS ONLY ABSOLUTE ON ONE COMPUTER.
	//
	// One daemon serves agents on other machines (SPEC §16), and their paths
	// arrive in the same namespace as everyone else's. /Users/kim/src/api on two
	// laptops is two unrelated trees, and this rule refused the second agent's
	// exclusive claim over files the first has never seen. Only positive
	// evidence of two machines suppresses it: an agent that supplied no host id
	// collides exactly as it always did, which is every agent on every board
	// written before the field existed.
	//
	// The repository rule below is untouched by this and is what carries a real
	// collision across the gap: two clones of one project on two computers name
	// the same file identically once each checkout root is subtracted.
	if !claimOnAnotherHost(me, them, c) && pathsOverlap(c.Path, path) {
		return OverlapByPath, true
	}
	if repoPath == "" || c.RepoPath == "" {
		return "", false
	}
	// The claim's repository as RECORDED when it was taken, not the holder's
	// repository now: a holder that moved projects keeps the claim it holds.
	// A claim written before the field was recorded falls back to the
	// holder's current identity, which is what every such claim was compared
	// with when it was granted.
	if held := c.Repo; held != nil {
		if !sameRepoIdentity(repoIdentityOf(me), held) {
			return "", false
		}
	} else if !sameProject(me, them) {
		return "", false
	}
	if repoPathsOverlap(c.RepoPath, repoPath) {
		return OverlapByRepo, true
	}
	return "", false
}

// repoPathsOverlap is pathsOverlap in repository coordinates, where "." is
// the checkout itself and therefore an ancestor of every path in it.
//
// pathsOverlap compares "." and "pkg/x.go" as strings and finds no prefix,
// so an exclusive claim over a whole checkout (repo path ".") covered nothing
// in any other worktree of the repository, and the guard, which uses the
// same comparison, let the write through. Found by the pre-release review.
func repoPathsOverlap(a, b string) bool {
	if a == "." || b == "." {
		return true
	}
	return pathsOverlap(a, b)
}

// overlapping returns all live claims overlapping path, excluding an agent's own.
func (s *State) overlapping(me *Agent, path, repoPath, excludeAgent string) []*Claim {
	var out []*Claim
	for _, c := range s.Claims {
		if c.Agent == excludeAgent {
			continue
		}
		if _, ok := s.claimOverlap(me, path, repoPath, c); ok {
			out = append(out, c)
		}
	}
	return out
}

// Signal strengths for an overlap. The distinction is the whole point: two
// agents editing the same file is NORMAL (version control solved that, and
// suppressing it would destroy fleet parallelism). Two agents pursuing the same
// OBJECTIVE is the actual waste: a measured collision burned ~3,900 diff lines
// across three PRs chasing one goal, in files that only incidentally overlapped.
const (
	SignalUnconfirmedRef = "repository-unconfirmed" // quiet: same number, repository unknown
	SignalSameObjective  = "same-objective"         // strong: probable duplicated effort
	SignalCoordination   = "shared-coordination"    // a request relationship or shared waiting
	SignalSamePaths      = "same-paths"             // weak: concurrent work, usually fine
	SignalClaim          = "claim"                  // someone asked to be left alone here
)

// SlotOverlap is another agent's activity that relates to what you just declared.
// Informational in every case: declaring work never fails.
type SlotOverlap struct {
	Agent         string   `json:"agent"`
	Signal        string   `json:"signal"`
	Kind          string   `json:"kind"`                    // "slot" | "claim"
	Text          string   `json:"text,omitempty"`          // their slot text / claim note
	Refs          []string `json:"refs,omitempty"`          // the shared objective ids, if any
	Path          string   `json:"path,omitempty"`          // the overlapping path, if any
	Mode          string   `json:"mode,omitempty"`          // claims only
	Activity      string   `json:"activity,omitempty"`      // the peer slot's role; presentation only
	Complementary bool     `json:"complementary,omitempty"` // same item, different roles
}

// Strong reports whether this overlap likely means duplicated effort.
func (o SlotOverlap) Strong() bool { return o.Signal == SignalSameObjective && !o.Complementary }

// differentProjects reports POSITIVE evidence that two agents are in different
// repositories. Absence of evidence is not difference: it returns false when it
// cannot tell, so an unidentifiable agent keeps reporting exactly as before.
//
// This gates shared REFS, and only refs. A ref is repository-scoped by nature:
// "issue:42" and "pr:7" name something inside one project and nothing at all
// outside it, so two agents in different repositories declaring "issue:42" are
// not duplicating effort, they are using the same number. Reporting that as
// same-objective, the STRONGEST signal Dibs emits, tells an agent to stop work
// that nothing else is doing.
//
// Paths need no such gate in this direction: two projects cannot collide on one
// absolute path, so an absolute overlap is never a false alarm about strangers.
// They need the OPPOSITE one, which is sameProject below: two agents in linked
// worktrees of one repository hold different absolute paths for the same file,
// and the absolute rule alone reports nothing at all.
//
// Three facts are consulted, in order, because two of them leave a case the
// third settles.
//
//  1. **The Git common directory.** Every linked worktree of one repository
//     shares it.
//  2. **The remote**, canonicalised. It is what the user configured as the
//     upstream, so an equal one is the strongest statement available that two
//     checkouts are the same project. It outranks history because history can
//     legitimately differ inside one repository: a `--single-branch` clone of an
//     orphan branch, or a history rewritten by filter-repo, shares no commit
//     with its sibling and is still the same project.
//  3. **Equal root sets.** Clones share their roots however the remote has been
//     renamed, recased or deleted since.
//
// Difference needs positive evidence too, and the absence of any of the above is
// not it:
//
//  4. Root sets that are known on both sides and NOT equal mean different
//     projects, whether they are disjoint or merely overlapping. Overlapping
//     matters: `git subtree add` imports a vendor's whole history, so two
//     unrelated projects that vendored the same dependency each carry their own
//     root plus the shared one. Treating any commit in common as proof fused
//     them and fired the strongest signal Dibs has between strangers.
//
// Anything else is unknown, and unknown warns. That covers a shallow clone,
// which does not have its roots, paired with a remote that cannot be compared
// because one side renamed. A warning somebody dismisses costs less than a
// collision nobody hears about.
//
// Two forks still count as one project: same remote, no; equal roots, yes. That
// is deliberate. A fork normally has its tracker disabled and its references
// name the upstream one, so both agents usually do mean the same issue 42.
func differentProjects(a, b *Agent) bool {
	if a == nil || b == nil || a.Agent == nil || b.Agent == nil {
		return false
	}
	x, y := a.Agent, b.Agent
	if x.RepoDir == "" || y.RepoDir == "" {
		return false // one of them is not in a checkout, or never said where
	}
	// A Git directory is a path, and a path is evidence on one computer
	// only: /workspace/repo/.git on two machines is two repositories, and
	// the equality read them as one, so two strangers declaring issue:42 on
	// two hosts were told they shared an objective. The claim rule and the
	// declared-paths rule already draw this line (sameRepoIdentity); round
	// eight of the pre-release review found this shortcut still without it.
	if x.RepoDir == y.RepoDir && !differentHosts(a, b) {
		return false // one repository, possibly through two linked worktrees
	}
	// AND THE SAME LINE FOR A REMOTE THAT IS A PATH. A repository cloned
	// from a directory has a remote like `file:/srv/source`, which names
	// somewhere on ONE computer exactly as RepoDir does. Two strangers
	// cloned from the same path on two machines were "configured against
	// the same upstream", so `issue:42` in each was reported as one
	// objective: the strongest signal Dibs has, between agents who have
	// never shared a line of code. Round sixty-two gave sameRepoIdentity
	// this rule and round sixty-four found this call site still without
	// it, which is the shape AGENTS.md says to expect: when a rule is
	// found missing, sweep every call site rather than fixing the one
	// named. These two are now the only places that compare a remote.
	if x.RepoRemote != "" && x.RepoRemote == y.RepoRemote &&
		(!differentHosts(a, b) || !localRemote(x.RepoRemote)) {
		return false // configured against the same upstream
	}
	if x.RepoRoots != "" && y.RepoRoots != "" {
		return x.RepoRoots != y.RepoRoots
	}
	return false // no evidence either way
}

// Root sets are compared for EQUALITY, not intersection, and both sides are
// produced by the same sorted, space-joined resolver, so a plain string compare
// is the whole of it. Intersection was tried and was wrong: see the subtree case
// above, where sharing one imported root does not make two projects one.

// overlapsFor finds other agents related to a declaration. Objectives (shared
// refs like "pr:1186", "gate:typos", "issue:1140") are the primary key; paths
// are a weak secondary hint; claims are surfaced because someone asked.
func (s *State) overlapsFor(refs, dirs []string, excludeAgent string) []SlotOverlap {
	return s.overlapsForSlot(Slot{Refs: refs, Dirs: dirs}, excludeAgent)
}

func (s *State) overlapsForSlot(mine Slot, excludeAgent string) []SlotOverlap {
	refs, dirs := mine.Refs, mine.Dirs
	me := s.Agents[excludeAgent]
	var out []SlotOverlap
	seen := map[string]bool{}
	add := func(o SlotOverlap) {
		k := o.Agent + "\x00" + o.Signal + "\x00" + o.Path + "\x00" + strings.Join(o.Refs, ",") + "\x00" + o.Activity
		if !seen[k] {
			seen[k] = true
			out = append(out, o)
		}
	}
	want := map[string]bool{}
	for _, r := range refs {
		if r = normRef(r); r != "" {
			want[r] = true
		}
	}
	for _, l := range s.Agents {
		if l.ID == excludeAgent || l.Status == StatusClosed || l.Status == StatusArchived {
			continue
		}
		for _, o := range s.slotOverlaps(me, l, want, mine) {
			add(o)
		}
	}
	for _, d := range dirs {
		p := CleanPath(d)
		for _, c := range s.overlapping(me, p, repoPathOf(me, p), excludeAgent) {
			add(SlotOverlap{
				Agent: c.Agent, Signal: SignalClaim, Kind: "claim",
				Text: c.Note, Path: c.Path, Mode: c.Mode,
			})
		}
	}
	sortOverlaps(out)
	return out
}

// slotOverlaps reports each peer slot: confirmed objectives, quiet unconfirmed
// refs, and independent path awareness. Each carries its own evidence.
func (s *State) slotOverlaps(me, them *Agent, want map[string]bool, mine Slot) []SlotOverlap {
	var out []SlotOverlap
	for _, sl := range them.Slots {
		shared, unknown := scopeSharedRefs(me, them, sharedRefs(want, sl.Refs))
		if len(unknown) > 0 {
			out = append(out, SlotOverlap{
				Agent: them.ID, Signal: SignalUnconfirmedRef, Kind: "slot",
				Text: sl.Text, Refs: unknown, Activity: sl.Activity,
			})
		}
		if len(shared) > 0 {
			coordinated := me != nil && s.coordinationRefs(me.ID, them.ID, shared, mine.Waiting, sl.Waiting)
			signal := SignalSameObjective
			if coordinated {
				signal = SignalCoordination
			}
			handoff := ReviewerAndAuthor(mine.Activity, mine.Waiting, sl.Activity, sl.Waiting)
			out = append(out, SlotOverlap{
				Agent: them.ID, Signal: signal, Kind: "slot", Complementary: coordinated || handoff,
				Text: sl.Text, Refs: shared, Activity: sl.Activity,
			})
			continue // strong signal already reported for this slot
		}
		if p := firstOverlappingPath(me, them, mine.Dirs, sl.Dirs); p != "" {
			out = append(out, SlotOverlap{
				Agent: them.ID, Signal: SignalSamePaths, Kind: "slot",
				Text: sl.Text, Refs: sl.Refs, Path: p, Activity: sl.Activity,
			})
		}
	}
	return out
}

// Built once: a replacer sets up its tables on first use.
var refReplacer = strings.NewReplacer(" ", "", "#", "", "/", ":")

// normRef canonicalizes an objective id so "PR #101" and "pr:1186" match.
func normRef(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	r = refReplacer.Replace(r)
	return strings.Trim(r, ":")
}

func sharedRefs(want map[string]bool, theirs []string) []string {
	var out []string
	for _, r := range theirs {
		if want[normRef(r)] {
			out = append(out, r)
		}
	}
	return out
}

// firstOverlappingPath names the other agent's directory that meets one of
// mine, by absolute path or, inside one repository, by the name the file has in
// every checkout of it.
//
// The repository half is the same rule claimOverlap uses and exists for the
// same case: two linked worktrees of one repository hold different absolute
// paths for one tracked file. Without it the weak path signal is silent exactly
// where two agents are editing the same file through separate checkouts, which
// is not an exotic arrangement here: it is how this project reviews its own
// work.
//
// The path REPORTED is always theirs as they declared it, absolute, because
// that is the directory the reader has to go and look at.
func firstOverlappingPath(me, them *Agent, mine, theirs []string) string {
	for _, a := range mine {
		ca := CleanPath(a)
		ra := repoPathOf(me, ca)
		crossMachine := differentHosts(me, them)
		for _, b := range theirs {
			cb := CleanPath(b)
			// Same reasoning as claimOverlap: two computers, two namespaces.
			if !crossMachine && pathsOverlap(ca, cb) {
				return b
			}
			if ra == "" || !sameProject(me, them) {
				continue
			}
			// repoPathsOverlap, not pathsOverlap: "." is the checkout, and an
			// ancestor of every path in it. Round three of the pre-release
			// review found this half still comparing "." as a string.
			if rb := repoPathOf(them, cb); rb != "" && repoPathsOverlap(ra, rb) {
				return b
			}
		}
	}
	return ""
}

func sortOverlaps(o []SlotOverlap) {
	for i := 1; i < len(o); i++ {
		for j := i; j > 0 && overlapLess(o[j], o[j-1]); j-- {
			o[j-1], o[j] = o[j], o[j-1]
		}
	}
}

// overlapLess sorts strong signals first: the agent should read those.
func overlapLess(a, b SlotOverlap) bool {
	if a.Strong() != b.Strong() {
		return a.Strong()
	}
	if a.Agent != b.Agent {
		return a.Agent < b.Agent
	}
	return a.Path < b.Path
}

// releaseClaims drops all claims held by agent, returning the released paths.
func (s *State) releaseClaims(agent string) []string {
	var kept []*Claim
	var released []string
	for _, c := range s.Claims {
		if c.Agent == agent {
			released = append(released, c.Path)
		} else {
			kept = append(kept, c)
		}
	}
	s.Claims = kept
	return released
}

// ActiveAgentIDsOn is ActiveAgentIDsIn narrowed to one machine.
//
// A directory is a path and a path is evidence on one computer:
// /workspace/repo on two machines is two directories, and the plain
// version answered with both machines' agents. Its one caller is the
// hook-health diagnostic, which asks "could any active agent here still
// be the caller of this unresolved hook": an agent on ANOTHER machine
// could not, and counting it turned a correctly routed fleet red in
// `dibs doctor`. Hook RESOLUTION has narrowed by host since round
// thirty-six (AgentForHookOn); the diagnostic beside it kept the
// machine and threw it away.
//
// Unknown on either side is not difference, the rule the rest of this
// file follows: an agent that never said where it is, and every board
// written before the field, answers as it always did.
func (s *State) ActiveAgentIDsOn(cwd, host string) []string {
	if cwd == "" {
		return nil
	}
	want := CleanPath(cwd)
	var ids []string
	for _, l := range s.Agents {
		if l.Status != StatusActive || l.Agent == nil {
			continue
		}
		if !hookOnHost(l, host) {
			continue
		}
		if CleanPath(l.Agent.CWD) == want {
			ids = append(ids, l.ID)
		}
	}
	return ids
}

// AgentsOn is AgentsIn narrowed to one machine, for the same reason
// ActiveAgentIDsOn is: /workspace/repo on two computers is two
// directories, and its caller is deciding whether a hook that resolved
// to nobody landed somewhere that coordinates AT ALL. A peer machine's
// agent says nothing about that, and counting it turned "this directory
// has no agents" into "the wake path is reaching no one" in the log.
func (s *State) AgentsOn(cwd, host string) bool {
	if cwd == "" {
		return false
	}
	want := CleanPath(cwd)
	for _, l := range s.Agents {
		if l.Gone() || l.Agent == nil || !hookOnHost(l, host) {
			continue
		}
		if CleanPath(l.Agent.CWD) == want {
			return true
		}
	}
	return false
}

// ReattachableOn is ReattachableIn narrowed to one machine, and this one
// is not a diagnostic.
//
// It answers an unregistered session with the names of idle agents that
// worked in its directory and the advice "if that is you, register with
// the SAME name and the nonce you kept". A directory is a path, so a
// dormant agent at /workspace/repo on ANOTHER computer was offered to a
// session here: an invitation to adopt a different machine's identity,
// which is the fork the whole session-identity rule exists to prevent.
// The nonce still stands between the invitation and the act, so nothing
// was taken; being told to try is wrong on its own. Round sixty-five of
// the pre-release review, in the sweep after the third round in a row
// found this same sentence missing somewhere new.
func (s *State) ReattachableOn(cwd, host string) []string {
	if cwd == "" {
		return nil
	}
	want := CleanPath(cwd)
	var out []string
	for _, l := range s.Agents {
		switch {
		case l.Status == StatusArchived || l.Status == StatusClosed || l.Status == StatusActive:
			continue
		case l.Agent == nil || CleanPath(l.Agent.CWD) != want || !hookOnHost(l, host):
			continue
		case l.Nonce == "":
			continue // nobody can reattach to it, so saying so would be cruel
		}
		out = append(out, l.ID)
	}
	sort.Strings(out)
	return out
}
