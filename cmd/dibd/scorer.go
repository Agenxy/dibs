// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy
// This identifier applies only to Agenxy-authored portions.
// Outside contributions retain their original licences; see NOTICE.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/overlap"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

// Work-overlap scoring, installed at boot. See SPEC-CHANNELS.md.
//
// OFF unless a repository is named, and notify-only unless thresholds are given.
// Both defaults are deliberate:
//
//   - No repo means no index, and an index built from the wrong repository is
//     worse than none: it would match agents into agents on the strength of a
//     codebase they are not working in.
//   - Thresholds are unitless and scorer-relative. SPEC-CHANNELS.md originally
//     proposed 0.75; `dibs calibrate` on the Dibs repository itself returned
//     0.327. A shipped guess is wrong by a factor of two in one direction or the
//     other, and both failures are silent: everyone in one agent, or nobody in
//     any. So Dibs will suggest without being told a bar, and will not act.
//
// Mining runs in the background: it shells out to git over potentially thousands
// of commits, and the daemon must be answering agents long before that finishes.
type scorerFlags struct {
	// indexed is the set of repository ROOTS already mined; rootOf memoises the
	// cwd-to-root resolution so a registration from a known subdirectory costs
	// no subprocess. Keyed by cwd, one checkout was mined once per subdirectory
	// an agent happened to register from, and sixteen of those exhausted the
	// ceiling so no other project could be indexed at all.
	discoverMu sync.Mutex
	indexed    map[string]bool
	rootOf     map[string]string
	// supplied maps a root to the agent that shipped its index, for trees the
	// daemon could not read (issue #19). Its entries are evicted with the rest.
	supplied map[string]string
	// suppliedAt is the fingerprint each supplied root was built from, so a
	// repeated shipment of the same history is acknowledged, not rebuilt.
	suppliedAt map[string]string
	// suppliedHost is the shipper's host id per supplied root, "" for this
	// machine: a path holds one tree, and a second machine's tree at the
	// same path is refused rather than swapped in underneath the first.
	suppliedHost map[string]string
	// touched is the eviction epoch each root was last claimed or found
	// already indexed in, and epoch counts eviction passes: a pass evicts
	// only roots untouched since it took its snapshot of the board. The
	// snapshot and the deletion are two steps, and an agent that resumed
	// into a tree between them found it indexed, returned, and lost it to
	// the deletion that followed. Round ten of the pre-release review.
	touched map[string]uint64
	epoch   uint64
	// claimGen is the generation of the claim each indexed root is held
	// under, and claimSeq mints them. A build publishes only under the
	// claim it took: mining takes minutes, and a root evicted (or claimed
	// again) meanwhile would otherwise be published by a goroutine whose
	// bookkeeping is gone, leaving an index outside the ceiling and
	// overwriting whatever replaced it. Round thirty-five of the
	// pre-release review.
	claimGen map[string]uint64
	claimSeq uint64
	// afterSnapshot runs between eviction's snapshot and its deletion; a
	// test seam for the window above, nil in the daemon.
	afterSnapshot func()
	// beforePublish runs just before a finished index is published, at the
	// point an eviction or a competing shipment could last get in; a test
	// seam for publishUnderClaim, nil in the daemon.
	beforePublish func()
	// buildMu serialises index construction from shipped payloads.
	buildMu          sync.Mutex
	repo             string
	join             float64
	notify           float64
	history          int
	deadline         time.Duration
	director         bool
	autoJoin         string
	embedURL         string
	embedModel       string
	embedQueryPrefix string
	embedDocPrefix   string
	embedKey         string
	requested        bool
	// set records which knobs were given EXPLICITLY, by flag or environment.
	//
	// Without it, precedence was implemented as "is the value still its zero
	// value?", which silently makes 0 mean "unset". For a threshold, 0 is a
	// real setting: the -match-join help says so itself ("0 = suggest only,
	// never join"). So `-match-join 0` lost to a file's 0.5 and the daemon
	// auto-joined against an explicit instruction not to.
	set map[string]bool
	// degraded records that a configured embedding service could not be reached,
	// so the status can say results are weaker rather than letting a tier-0
	// answer pass for a tier-2 one.
	degraded bool
}

// defaultScorerFlags is the zero configuration, separated from flag
// registration so it can be constructed more than once: registerScorerFlags
// writes to the global flag set and panics if called twice.
func defaultScorerFlags() *scorerFlags {
	return &scorerFlags{history: 2000, deadline: 1500 * time.Millisecond, set: map[string]bool{}}
}

// markSetFlags records which match flags actually appeared on the command line.
// flag.Visit walks only those, which is the one way to tell `-match-join 0`
// from an absent -match-join.
func (f *scorerFlags) markSetFlags() {
	if f.set == nil {
		// A scorerFlags built as a struct literal (tests, and any future caller
		// that skips the constructor) has a nil map, and writing to one panics.
		f.set = map[string]bool{}
	}
	flag.Visit(func(fl *flag.Flag) {
		if name, ok := strings.CutPrefix(fl.Name, "match-"); ok {
			f.set[name] = true
		}
	})
}

func registerScorerFlags() *scorerFlags { return registerScorerFlagsOn(flag.CommandLine) }

// registerScorerFlagsOn declares the matching flags on a given set, so the
// daemon's manual can walk the same declarations the daemon parses rather than
// a second copy of them.
func registerScorerFlagsOn(fs *flag.FlagSet) *scorerFlags {
	f := defaultScorerFlags()
	fs.StringVar(&f.repo, "match-repo", "",
		"repository to mine for work-overlap matching (enables agent auto-matching; run `dibs calibrate` first)")
	fs.Float64Var(&f.join, "match-join", 0,
		"auto-join agents at or above this overlap score (0 = suggest only, never join)")
	fs.Float64Var(&f.notify, "match-notify", 0,
		"mention agents at or above this overlap score")
	fs.IntVar(&f.history, "match-history", 2000, "commits to mine for co-change history")
	fs.DurationVar(&f.deadline, "match-deadline", 1500*time.Millisecond,
		"give up on scoring after this long; declaring work never blocks on it")
	fs.StringVar(&f.embedURL, "match-embed-url", "",
		"OpenAI-compatible embeddings service for tier 2/3. Ollama, vLLM, TEI, "+
			"LM Studio, llama.cpp's server, or a hosted provider. Dibs owns the index "+
			"and only asks it to POST /v1/embeddings. Unreachable or slow degrades to "+
			"the built-in scorer and says so")
	fs.StringVar(&f.embedModel, "match-embed-model", "",
		"model name to request from that service (e.g. codefuse-ai/F2LLM-v2-4B)")
	fs.StringVar(&f.embedQueryPrefix, "match-embed-query-prefix", "",
		"marker prepended to a QUERY before embedding (default: inferred from the model name. "+
			"qwen3-embedding, nomic-embed, e5, arctic-embed and each BGE generation are "+
			"known). Retrieval "+
			"models are asymmetric; addressing one without its markers roughly halves how well "+
			"it separates related work from unrelated")
	fs.StringVar(&f.embedDocPrefix, "match-embed-doc-prefix", "",
		"marker prepended to a DOCUMENT before embedding (see -match-embed-query-prefix)")
	fs.StringVar(&f.embedKey, "match-embed-key", "",
		"bearer token for a hosted embeddings endpoint")
	fs.StringVar(&f.autoJoin, "match-auto-join", engine.AutoJoinDeclared,
		"who decides a match becomes a membership: declared (default: join only on a shared "+
			"ref, which both agents wrote down; everything else is proposed for the agent to "+
			"judge), always, or never")
	fs.BoolVar(&f.director, "match-director-required", false,
		"gate every matched join on a coordinator admitting it (admit). "+
			"Off by default: it serialises the fleet behind one agent")
	return f
}

// applyConfig folds the [match] table in, under the flags.
//
// Precedence is flag > environment > file > default, matching how `addr` already
// resolves. A flag has to win: overriding one setting for one run must never
// require editing the file everything else reads from.
func (f *scorerFlags) applyConfig(c MatchConfig) {
	// Environment FIRST, so the file fills only what is still unset.
	//
	// This comment claimed flag > environment > file while the code did flag >
	// file > environment: every env read happened later, by which point the file
	// value had already filled the slot and the guard `if x == "" ` could not
	// fire. So a dibs.toml naming a repository that no longer exists silently
	// beat a correct DIBS_MATCH_REPO, and matching stayed off with the
	// environment looking like it had been ignored, which it had.
	f.markSetFlags()
	f.applyEnv()

	for _, fill := range []struct {
		key string
		dst *string
		src string
	}{
		{"repo", &f.repo, c.Repo},
		{"embed-url", &f.embedURL, c.EmbedURL},
		{"embed-model", &f.embedModel, c.EmbedModel},
		// An EMPTY prefix is a real setting, not an absent one: a model that
		// documents no marker (bge-m3) is configured by passing "", and
		// Embed.SetAffixes treats both-empty as "disable markers" rather than
		// "restore detection". `-match-embed-query-prefix ""` must therefore beat a
		// file that names one, which `if x == ""` got exactly backwards.
		{"embed-query-prefix", &f.embedQueryPrefix, c.EmbedQueryPrefix},
		{"embed-doc-prefix", &f.embedDocPrefix, c.EmbedDocPrefix},
	} {
		if !f.set[fill.key] {
			*fill.dst = fill.src
		}
	}
	if !f.set["join"] {
		f.join = c.Join
	}
	if !f.set["notify"] {
		f.notify = c.Notify
	}
	if !f.set["history"] && c.History > 0 {
		f.history = c.History
	}
	// An EMPTY prefix is a real setting, not an absent one: a model that
	// documents no marker (bge-m3) is configured by passing "", and
	// Embed.SetAffixes treats both-empty as "disable markers" rather than
	// "restore detection". `-match-embed-query-prefix ""` must therefore beat a
	// file that names one, which `if x == ""` got exactly backwards.
	// Same for a bool: `-match-director-required=false` is an instruction, and
	// `if !f.director` let a file's `true` overrule it.
	if !f.set["director-required"] {
		f.director = c.DirectorRequired
	}
	if !f.set["auto-join"] && c.AutoJoin != "" {
		f.autoJoin = c.AutoJoin
	}
	if c.Deadline != "" {
		if d, err := time.ParseDuration(c.Deadline); err == nil {
			// `f.set`, not "does it still look like the default". Passing
			// `-match-deadline 1500ms` explicitly, which is a reasonable thing
			// to type when pinning behaviour: was indistinguishable from not
			// passing it, so a file's `deadline = "9s"` silently won and a
			// request that should have timed out at 1.5s ran for 2.2.
			if !f.set["deadline"] {
				f.deadline = d
			}
		} else {
			slog.Warn("ignoring unparseable match.deadline in dibs.toml",
				"value", c.Deadline, "err", err)
		}
	}
}

// applyEnv folds the environment in, under the flags and above the file.
//
// The environment is where a per-invocation override belongs, and where the
// embedding bearer token MUST live, since a file gets pasted into issues.
func (f *scorerFlags) applyEnv() {
	str := func(knob, env string, dst *string) {
		if f.set[knob] {
			return
		}
		if v, ok := os.LookupEnv(env); ok {
			*dst, f.set[knob] = v, true
		}
	}
	num := func(knob, env string, dst *float64) {
		if f.set[knob] {
			return
		}
		// LookupEnv, not Getenv: an explicit 0 is a setting, and a value that
		// does not parse is a mistake worth leaving to the lower tier rather
		// than silently becoming 0.
		if raw, ok := os.LookupEnv(env); ok {
			if v, err := strconv.ParseFloat(raw, 64); err == nil {
				*dst, f.set[knob] = v, true
			}
		}
	}
	str("repo", "DIBS_MATCH_REPO", &f.repo)
	num("join", "DIBS_MATCH_JOIN", &f.join)
	num("notify", "DIBS_MATCH_NOTIFY", &f.notify)
	str("embed-url", "DIBS_MATCH_EMBED_URL", &f.embedURL)
	str("embed-model", "DIBS_MATCH_EMBED_MODEL", &f.embedModel)
	str("embed-key", "DIBS_MATCH_EMBED_KEY", &f.embedKey)
}

// install builds the scorer and hands it to the engine. Never fatal: a
// coordination board that refuses to start because it could not read a git log
// is a broken board, not a careful one.
func (f *scorerFlags) install(ctx context.Context, eng *engine.Engine) {
	// Matching is always on. It used to be gated on -match-repo, so the feature
	// this product exists for was silent on every install that did not know to
	// set a flag, and there was no constant to default that flag to: the daemon
	// serves agents across every project open on the machine, so any baked-in
	// path is wrong for most of them.
	//
	// The fleet already knows the answer. Every agent registers with a cwd, and
	// the tree containing it is exactly the history worth mining, so each
	// repository is indexed the first time an agent turns up in it. -match-repo
	// survives only as a pre-warm: it indexes a tree before anybody registers,
	// which is worth it for a daemon started by launchd at login and worth
	// nothing otherwise.
	eng.OnRepoSeen(func(cwd string) { f.indexDiscovered(ctx, eng, cwd) })

	// And the trees the fleet ALREADY works in, because a restart is not a
	// registration. Indexes live in memory, and this daemon rebuilt none of
	// them at boot: every `dibs upgrade` switched matching off for the whole
	// board until some agent happened to register, and on a board of
	// long-lived agents that could be days. See Engine.WorkingDirectories.
	// A restart rebuilds several trees concurrently. Advice is one batch only
	// after ALL of that work, including the independent pre-warm, finishes.
	finishAdvice := eng.BeginAdvisoryBatch()
	go func() {
		defer finishAdvice()
		var builds sync.WaitGroup
		builds.Go(func() { f.indexKnownTrees(ctx, eng) })
		if repo := f.repo; repo != "" {
			if gen, ok := f.claimIndexSlot(repo); ok {
				f.buildAndInstall(ctx, eng, repo, gen)
			}
		}
		builds.Wait()
	}()

	if repo := f.repo; repo != "" {
		eng.SetMatchStatus(engine.MatchStatus{Phase: engine.MatchIndexing, Repo: repo})
		return
	}
	eng.SetMatchStatus(engine.MatchStatus{
		Phase: engine.MatchOff,
		Hint: "no repository indexed yet: each one is indexed when an agent first " +
			"registers from it, so this turns itself on. -match-repo only pre-warms a tree",
	})
	slog.Info("work-overlap matching indexes each repository an agent registers from",
		"pre-warm", "-match-repo <path>, or [match] repo = \"…\" in dibs.toml")
}

// bringUp indexes the repository and publishes the scorer.
//
// Separated from install so that one function is lifecycle (is this configured,
// when does it run) and this one is the work. Every early return here records a
// STATUS as well as logging, because a feature that switched itself off quietly
// is indistinguishable from one that is working and found nothing.
func (f *scorerFlags) bringUp(ctx context.Context, eng *engine.Engine, held *claim) (installed bool) {
	repo := held.root
	start := time.Now()
	topCtx, cancelTop := context.WithTimeout(ctx, gitDeadline)
	defer cancelTop()
	// #nosec G204,G702 -- no shell is involved: exec.Command passes argv directly,
	// so a path cannot inject arguments however it arrived. It now can arrive
	// from an agent's own registration rather than only an operator flag, which
	// is why that matters: -C takes the value as a working directory, never as
	// part of a command line.
	root, err := procexec.Command(topCtx, "git", "-C", repo, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		// Every failure below sets a status as well as logging. A feature
		// that silently switched itself off is indistinguishable from one
		// that is working and found nothing.
		eng.SetMatchStatus(engine.MatchStatus{
			Phase: engine.MatchOff, Repo: repo,
			Hint: "matching is off: " + repo + " is not a git repository. " +
				"Point -match-repo at a checkout with history. Dibs mines co-change " +
				"from git log, and cannot match without it",
		})
		slog.Warn("work-overlap matching disabled: not a git repository", "repo", repo, "err", err)
		return false
	}
	dir := strings.TrimSpace(string(root))
	// THE CLAIM FOLLOWS THE RESOLVED ROOT. The discovery path claims the
	// root it already resolved; the pre-warm (-match-repo) claims the path
	// the operator typed, and git answers with the real one: on macOS
	// /var/... against /private/var/..., which is two keys for one tree.
	// Publishing then checked a claim nobody held and installed nothing:
	// matching was off for the whole board, which the space e2e caught in
	// the round that introduced the claim.
	gen, ok := f.rekeyClaim(repo, dir, held.gen)
	if !ok {
		slog.Info("work-overlap index: this tree is already claimed by another build",
			"repo", dir)
		return false
	}
	held.root, held.gen = dir, gen

	offBecause := func(what string, err error) {
		// Every failure sets a STATUS as well as logging: a feature that
		// switched itself off silently is indistinguishable from one that is
		// working and found nothing, and only the log knew the difference.
		eng.SetMatchStatus(engine.MatchStatus{
			Phase: engine.MatchOff, Repo: dir,
			Hint: "matching is off: " + what + " (" + err.Error() + ")",
		})
		slog.Warn("work-overlap matching disabled: "+what, "repo", dir, "err", err)
	}

	// Bounded like the rev-parse above. These were left on the daemon's own
	// context, so the hang this deadline exists to stop was still reachable one
	// call later: git log against a folder the daemon may not read blocks rather
	// than failing, and a blocked mine holds the tree latched forever. The
	// commit that added the deadline claimed every git was bounded; these two
	// were not.
	workCtx, cancelWork := context.WithTimeout(ctx, gitDeadline)
	defer cancelWork()

	// A repository with no commits is NORMAL, not a fault.
	//
	// `git init` and then start working is the most ordinary first hour of a
	// project, and git answers an unborn branch with exit status 128, the same
	// code it uses for a genuine read failure. Reported as one, it took matching
	// OFF for every agent on the board, with the hint "could not read git
	// history (exit status 128)" sending the reader after a permissions problem
	// that did not exist. Measured: one test agent registered from a fresh
	// `git init` and the whole fleet lost the feature.
	//
	// So this is separated from failure before mining, and reported as the tree
	// having nothing to mine yet rather than as the board being broken. An agent
	// reported exactly this distinction as missing, and was right.
	cc, err := overlap.MineCoChange(workCtx, dir, overlap.CoChangeOptions{MaxCommits: f.history})
	if err != nil {
		// A FRESH deadline for the diagnosis, never the one mining just spent.
		//
		// topCtx was created before the first git command, so if mining used up
		// its four minutes the diagnostic context is already dead, `unborn`
		// necessarily errors, and every timeout was reported as "a repository
		// with no commits. Nothing is broken and nothing needs fixing": the one
		// sentence that tells the operator not to look. Found by a pre-release
		// review.
		diagCtx, cancelDiag := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancelDiag()
		historyUnreadable(diagCtx, eng, dir, err, offBecause)
		return false
	}
	lex, err := overlap.NewLexical(workCtx, dir, cc)
	if err != nil {
		offBecause("could not list files", err)
		return false
	}
	scorer := f.withSidecar(ctx, lex)

	// Calibrate the notify bar unless the operator set one.
	//
	// Nothing else in Dibs asks a human to measure something it can measure
	// itself. The daemon already finds the repository, indexes it unprompted and
	// holds the scorer and the corpus; it then stopped one step short and asked
	// for two numbers to be read off `dibs calibrate` and typed into a TOML.
	//
	// The reason that mattered more than it looks: an unset notify threshold is
	// ZERO, and a zero bar mentions every scored match, related or not. So the
	// untouched default was not "off pending calibration", it was the loudest
	// possible setting, and the feature's first impression was noise. Measuring
	// is strictly safer than that, not riskier.
	//
	// Only notify. join stays at 0 unless asked for, because auto-JOINING on a
	// measured-but-unreviewed number is a different risk: a wrong mention costs
	// a glance, a wrong join costs an agent's membership.
	notify := f.notifyFor(workCtx, dir, cc, scorer, true)

	// WHICH project this tree is, and WHICH history it was mined from. Two
	// clones of one project are two indexes, and a declaration in either is
	// scored in the other so the two can be compared in one coordinate
	// system (issue #39). Identify is cached and has already been paid for
	// by this tree's first registration.
	repoDir, remote, roots, _ := paths.Identify(dir).Identity()
	published := f.publishUnderClaim(dir, held.gen, func() {
		eng.SetIndex(dir, scorer, engine.MatchConfig{
			JoinThreshold: f.join, NotifyThreshold: notify, Deadline: f.deadline,
			DirectorRequired: f.director,
			AutoJoin:         f.autoJoin,
			// The tree the index was built from, so auto-join can ask whether
			// the declaring agent is even in it.
			Repo: dir,
		}, engine.IndexInfo{
			Fingerprint: lex.Fingerprint(),
			Identity:    core.AgentInfo{RepoDir: repoDir, RepoRemote: remote, RepoRoots: roots},
		})
	})
	if !published {
		return false
	}
	// A failed or evicted build has no installed configuration to recommend
	// against. Use the actual deployed scorer and calibrated threshold.
	f.recommendSidecar(eng, dir, lex.Files(), scorer.ID(), notify)
	mode, phase := f.matchMode()
	eng.SetMatchStatus(engine.MatchStatus{
		Phase: phase, Scorer: scorer.ID(), Repo: dir,
		Files: lex.Files(), Commits: cc.Commits(),
	})
	slog.Info("work-overlap matching ready",
		"repo", dir, "files", lex.Files(), "commits", cc.Commits(),
		"scorer", scorer.ID(), "mode", mode,
		"took", time.Since(start).Round(time.Millisecond))
	// A retrieval model addressed symmetrically still works, still ranks, and
	// separates related from unrelated work about half as well. That is
	// invisible from the outside: nothing errors, matching just gets quietly
	// worse, so it is said once, at the moment it becomes true.
	// An index quietly smaller than the repository reports READY and then fails
	// to match work touching the files it never saw.
	if em, ok := scorer.(*overlap.Embed); ok {
		if missing := em.Unreadable(); len(missing) > 0 {
			slog.Warn("some tracked files are not in the embedding index",
				"count", len(missing), "first", missing[0],
				"consequence", "work touching them can never be matched",
				"cause", "unreadable at index time: a broken symlink, a permission, "+
					"or a file removed between `git ls-files` and reading it")
		}
	}
	if em, ok := scorer.(*overlap.Embed); ok && !em.Recognised() {
		q, d := em.Affixes()
		if q == "" && d == "" {
			slog.Warn("embedding model is being addressed symmetrically",
				"model", f.embedModel,
				"why", "its name matches no retrieval convention Dibs knows",
				"cost", "roughly half the separation between related and unrelated work",
				"fix", "pass -match-embed-query-prefix (and -match-embed-doc-prefix if the "+
					"family uses one), or run `dibs calibrate` to measure the difference")
		}
	}
	if f.join == 0 {
		// Said once, at boot, because a silently-suggest-only board looks
		// identical to a broken one from the outside.
		slog.Info("no join threshold set: matches on wording are suggested, never joined; " +
			"a declared ref that names a space still joins it unless auto_join = never. " +
			"run `dibs calibrate` and pass -match-join")
	}
	return true
}

// withSidecar wraps the built-in scorer in an embedding service when one is
// configured (tiers 2 and 3).
//
// markersGiven reports whether the operator stated a retrieval convention,
// including the empty one.
//
// Split out because it is the whole decision, and because testing it through
// withSidecar would need a live embeddings endpoint: the probe failing returns
// the fallback scorer, so the assertion would never reach the thing it means to
// check. A test that cannot fail for the right reason is not a test.
func (f *scorerFlags) markersGiven() bool {
	return f.set["embed-query-prefix"] || f.set["embed-doc-prefix"] ||
		f.embedQueryPrefix != "" || f.embedDocPrefix != ""
}

// An absent or unreachable sidecar is a DOWNGRADE, never an outage: matching
// keeps working on paths and co-change, and the recorded provenance says which
// tier actually answered. Returned even when the probe fails, because Remote
// falls back per call: a sidecar that starts late still gets used.
func (f *scorerFlags) withSidecar(ctx context.Context, base overlap.Scorer) overlap.Scorer {
	url, model, key := f.embedURL, f.embedModel, f.embedKey // resolved in applyConfig
	if url == "" {
		return base
	}
	em := overlap.NewEmbed(url, model, key, 2*time.Minute)
	// An explicit convention beats an inferred one: a model family Dibs has
	// never heard of still has one, and its operator knows it.
	//
	// Including an explicitly EMPTY one. This tested the VALUES rather than
	// whether they were given, so `-match-embed-query-prefix ""` resolved
	// correctly through precedence and was then dropped here, and the inferred
	// marker came back on the wire. SetAffixes documents both-empty as "disable
	// markers, do not detect again": a real configuration for a model whose
	// card states it needs none, which is exactly when an operator reaches for
	// it. Same zero-is-a-value fault, one layer down from the config.
	if f.markersGiven() {
		em.SetAffixes(f.embedQueryPrefix, f.embedDocPrefix)
	}
	if err := em.Probe(ctx); err != nil {
		f.degraded = true
		slog.Warn("embeddings service unreachable: matching continues on the built-in scorer",
			"url", url, "err", err, "fix", "start the service, or drop -match-embed-url")
		return base
	}
	// Indexing embeds every chunk in the repository, so it happens here, once,
	// before the scorer is published: never on an agent's request path.
	if err := em.Build(ctx, f.repo); err != nil {
		f.degraded = true
		// Say what to DO about it. The overwhelmingly common cause is scale:
		// a 7,400-file repository produced 58,710 chunks and the service gave
		// out partway through, which reads as "embeddings are broken" when it
		// means "this repository is larger than this service can index".
		//
		// It matters more than a normal warning because tier 0 cannot relate
		// work that shares neither words nor file history, which is the case
		// tier 2 exists for. Falling back is honest and it is not equivalent.
		slog.Warn("could not index with the embeddings service: continuing on the built-in scorer",
			"url", url, "err", err,
			"likely", "the repository is larger than this service can index in one pass",
			"fix", "point -match-repo at the subtree your agents actually work in, "+
				"or serve a faster embeddings backend; matching still works on file "+
				"names and commit history, but cannot relate work that shares neither")
		return base
	}
	slog.Info("embeddings service ready", "url", url, "model", model, "chunks", em.Chunks())
	return em
}

// indexKnownTrees indexes, at boot, the repositories this machine's agents
// were already working in when the previous daemon stopped.
//
// Roots are resolved here, one git call at a time, and deduplicated BEFORE
// anything is indexed: thirty agents in subdirectories of one checkout are one
// tree, and handing every cwd to indexDiscovered would have started thirty
// concurrent resolutions of it (the Codex review of this change). What is left
// is one indexDiscovered per distinct repository, which is the same work a
// registration from each would have done.
func (f *scorerFlags) indexKnownTrees(ctx context.Context, eng *engine.Engine) {
	seen := map[string]bool{}
	var builds []<-chan struct{}
	for _, cwd := range eng.WorkingDirectories(ctx) {
		root, err := repoRootOf(ctx, cwd)
		if err != nil && notACheckout(cwd, err) {
			eng.NoteOrdinaryTree(cwd)
			continue
		}
		if err != nil {
			// The same verdict a registration would have produced, so doctor
			// and the bridge's shipment path see this tree the same way.
			eng.NoteUnreadableTree(cwd,
				"an agent works in "+cwd+" but the daemon cannot read it ("+
					err.Error()+"). "+tccHint(cwd, err))
			continue
		}
		// Recorded here, synchronously: a later registration from this cwd
		// then takes indexDiscovered's cheap path instead of another git call.
		f.discoverMu.Lock()
		if f.rootOf == nil {
			f.rootOf = map[string]string{}
		}
		f.rootOf[cwd] = root
		f.discoverMu.Unlock()
		if seen[root] {
			continue
		}
		seen[root] = true
		builds = append(builds, f.indexDiscovered(ctx, eng, root))
	}
	for _, done := range builds {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

// indexDiscovered indexes a repository an agent turned up in.
//
// Every distinct tree, not the first one: the daemon serves agents across every
// project open on the machine, and an index built from project A answers
// confident nonsense about project B's sentences. One scorer per repository is
// the only shape that is correct for a fleet, and it is what removes the need
// for anybody to name a repository at all.
//
// Bounded, because indexing is git log mining and a machine could in principle
// have an agent registered from anywhere. Past the bound the tree is named in
// the log rather than silently ignored.
func (f *scorerFlags) indexDiscovered(ctx context.Context, eng *engine.Engine, cwd string) <-chan struct{} {
	done := make(chan struct{})
	// Cheap path first: a cwd already resolved to an indexed tree needs no git
	// at all, so a busy fleet does not spawn a subprocess per registration.
	f.discoverMu.Lock()
	if root, known := f.rootOf[cwd]; known && f.indexed[root] {
		// FOUND, and said so for the eviction pass: this is the path a
		// returning agent takes, and round eleven of the pre-release review
		// found the epoch stamp on the slow path only, with the test calling
		// the stamp by hand instead of this.
		f.touchLocked(root)
		f.discoverMu.Unlock()
		close(done)
		return done
	}
	f.discoverMu.Unlock()

	go func() {
		defer close(done)
		// Say that work has STARTED, before any of it happens.
		//
		// Indexing begins when an agent first registers from a repository, and
		// the daemon serves `declare` immediately, so a declaration in the first
		// moments used to be answered `matching: "off"` with a hint reading "no
		// repository indexed yet". Both are literally true and together they
		// read as "you have not configured this", so the honest response is to
		// go and configure something. The correct response was to wait a second.
		//
		// An operator evaluating Dibs lost real time to exactly this and said
		// so: they went looking for a configuration error that did not exist.
		// The state to report it with already existed and nothing ever entered
		// it, which is the worst arrangement of the two.
		// Progress on ONE tree, which is not the board's phase: a fleet that has
		// been matching for an hour must not report itself as starting up
		// because a sixteenth agent joined from somewhere new.
		eng.NoteIndexingTree(cwd)

		// Resolved BEFORE the dedup, because the unit of work is a repository
		// and cwd is not one. Keyed by cwd, agents in three subdirectories of
		// one checkout mined the same history three times, and sixteen such
		// agents exhausted the ceiling so no other project could ever be
		// indexed at all.
		root, err := repoRootOf(ctx, cwd)
		if err != nil && notACheckout(cwd, err) {
			slog.Debug("work-overlap matching has nothing to index outside a git checkout", "cwd", cwd)
			eng.NoteOrdinaryTree(cwd)
			return
		}
		if err != nil {
			slog.Info("work-overlap matching skipped a tree it cannot read",
				"cwd", cwd, "err", err, "likely", tccHint(cwd, err))
			// That AGENT's tree, not the board's feature.
			//
			// This set the global phase to Off, so one agent starting in a
			// directory macOS would not let the daemon read replaced a working
			// index for every other repository with "matching is off". Reported
			// by an agent that had lost the feature fleet-wide and traced it to
			// here correctly.
			eng.NoteUnreadableTree(cwd,
				"an agent registered from "+cwd+" but the daemon cannot read it ("+
					err.Error()+"). "+tccHint(cwd, err))
			return
		}

		f.discoverMu.Lock()
		if f.rootOf == nil {
			f.rootOf = map[string]string{}
		}
		f.rootOf[cwd] = root
		if f.indexed == nil {
			f.indexed = map[string]bool{}
		}
		if f.indexed[root] {
			f.touchLocked(root)
			f.discoverMu.Unlock()
			return
		}
		atCeiling := len(f.indexed) >= maxIndexedRepos
		f.discoverMu.Unlock()

		// AT THE CEILING, LOOK FOR AN INDEX NOBODY IS IN ANY MORE.
		//
		// The count was a LIFETIME one: every tree an agent ever registered
		// from held its slot until the daemon restarted, so a machine that had
		// seen sixteen repositories stopped matching for the seventeenth
		// forever, including one it was actively working in. Issue #40.
		//
		// Only here, and only synchronously. This whole discovery path already
		// runs in its own goroutine, so evicting in another would be a
		// goroutine per registration, each querying the engine, on the path
		// that exists to stay cheap while a fleet is busy. Asking only when the
		// ceiling is actually reached costs nothing on every ordinary
		// registration.
		if atCeiling {
			if !f.evictIdleIndexes(ctx, eng) {
				slog.Info("work-overlap matching is at its repository ceiling and every index "+
					"still has an agent in it; this tree is not indexed",
					"repo", root, "ceiling", maxIndexedRepos)
				return
			}
		}

		gen, ok := f.claimIndexSlot(root)
		if !ok {
			return
		}
		f.buildAndInstall(ctx, eng, root, gen)
	}()
	return done
}

// buildAndInstall runs one index build under the claim it was given and
// releases that claim if nothing came of it.
//
// Split from indexDiscovered, which had reached its complexity budget: the
// release is a decision of its own (a temporary failure must not leave the
// slot latched, and a build whose claim was taken meanwhile must not free
// somebody else's).
func (f *scorerFlags) buildAndInstall(ctx context.Context, eng *engine.Engine, root string, gen uint64) {
	// The claim this build holds, which bringUp may move onto the root git
	// resolves: releasing the ORIGINAL key then left the resolved one
	// reserved forever, so a tree whose first build failed (an empty
	// repository, a git that timed out) could never be indexed again
	// without an eviction or a restart. Round thirty-six of the
	// pre-release review.
	held := claim{root: root, gen: gen}
	// RELEASED if the bring-up does not produce a scorer.
	//
	// The tree was marked indexed before any of the work, so a temporary
	// failure (a git that timed out, a permissions error, a directory
	// briefly unreadable) left the flag set with nothing behind it: matching
	// for that repository stayed off until the daemon restarted, and every
	// later registration from it was deduplicated against a tree that was
	// never actually indexed. The mark is a "somebody is doing this" latch
	// and it has to be dropped when nobody is. Found by a pre-release
	// review.
	if !f.bringUp(ctx, eng, &held) {
		f.discoverMu.Lock()
		if f.claimGen[held.root] == held.gen {
			delete(f.indexed, held.root)
			delete(f.claimGen, held.root)
		}
		f.discoverMu.Unlock()
	}
}

// claim is the index slot a build holds: the root it is keyed by and the
// generation that says it is still this build's. bringUp moves it onto the
// root git resolves.
type claim struct {
	root string
	gen  uint64
}

// claimIndexSlot marks root as being indexed by this goroutine, or reports
// that it must not be. Split out because the discovery path re-reads this
// state after releasing the lock for an eviction, and the two reads read
// better as one named decision than as a second inline copy of it.
func (f *scorerFlags) claimIndexSlot(root string) (uint64, bool) {
	f.discoverMu.Lock()
	defer f.discoverMu.Unlock()
	// The discovery path fills these in on its way here; the pre-warm
	// (-match-repo) reaches this before any registration has, and wrote
	// into a nil map. A daemon started with -match-repo panicked on boot,
	// which the space e2e caught within the round that introduced it.
	if f.indexed == nil {
		f.indexed = map[string]bool{}
	}
	// RE-READ AFTER THE EVICTION, which released the lock: another
	// registration may have taken the slot just freed, or indexed this very
	// tree while this goroutine was asking the board.
	if f.indexed[root] {
		return 0, false
	}
	if len(f.indexed) >= maxIndexedRepos {
		slog.Info("work-overlap matching is at its repository ceiling; this tree is not indexed",
			"repo", root, "ceiling", maxIndexedRepos)
		return 0, false
	}
	f.indexed[root] = true
	f.touchLocked(root)
	return f.markClaimLocked(root), true
}

// matchMode is how this daemon's matching is configured, for the log line
// and for the status an agent reads: what a score does (suggest, join,
// wait for a coordinator) and which phase that is.
func (f *scorerFlags) matchMode() (mode string, phase engine.MatchPhase) {
	mode = "suggest only"
	if f.join > 0 {
		mode = "auto-join at " + strconv.FormatFloat(f.join, 'f', 3, 64)
		if f.director {
			mode = "director-gated at " + strconv.FormatFloat(f.join, 'f', 3, 64)
		}
	}
	phase = engine.MatchReady
	switch {
	case f.degraded:
		phase = engine.MatchDegraded
	case f.join == 0:
		phase = engine.MatchNoThreshold
	}
	return mode, phase
}

// rekeyClaim moves a claim taken under one spelling of a tree onto the
// resolved root git reports for it, and reports the generation to publish
// under. Nothing to do when the two agree. False when the resolved root is
// already held by another build, which is the same tree reached twice.
func (f *scorerFlags) rekeyClaim(from, to string, gen uint64) (uint64, bool) {
	if from == to || to == "" {
		return gen, true
	}
	f.discoverMu.Lock()
	defer f.discoverMu.Unlock()
	if f.claimGen[from] != gen {
		return 0, false // ours was taken while git answered
	}
	if f.indexed[to] {
		return 0, false // somebody else has the resolved root
	}
	delete(f.indexed, from)
	delete(f.claimGen, from)
	f.indexed[to] = true
	f.touchLocked(to)
	return f.markClaimLocked(to), true
}

// publishUnderClaim installs a finished index for root, and does it under
// the same hold of discoverMu that checks the claim is still this build's.
// It reports whether the index was published.
//
// Mining takes minutes, and the last agent leaving during it evicts this
// root: publishing anyway leaves an index the ceiling does not know about,
// over the top of whatever claimed the root since. Round thirty-five of the
// pre-release review saw that and made it two steps: check, then install.
//
// TWO STEPS IS NOT A CHECK. Round thirty-seven: eviction takes discoverMu,
// deletes the bookkeeping and removes the scorer, all under that lock
// precisely so nothing can see the half-done state; a check that releases
// the lock before installing steps straight into the gap it was added to
// close, and the build then reinstalls an orphan index over the top and
// reports success. Holding the lock across the install is what makes the
// two operations one, and it is safe in the same direction eviction
// already relies on: discoverMu is taken first, the engine's locks second,
// and never the reverse.
func (f *scorerFlags) publishUnderClaim(root string, gen uint64, install func()) bool {
	if f.beforePublish != nil {
		f.beforePublish()
	}
	f.discoverMu.Lock()
	defer f.discoverMu.Unlock()
	if gen == 0 || f.claimGen[root] != gen {
		slog.Info("work-overlap index finished after its tree was evicted or claimed again; "+
			"not installing it", "repo", root)
		return false
	}
	install()
	return true
}

// markClaimLocked gives root a fresh claim generation. Caller holds discoverMu.
func (f *scorerFlags) markClaimLocked(root string) uint64 {
	if f.claimGen == nil {
		f.claimGen = map[string]uint64{}
	}
	f.claimSeq++
	f.claimGen[root] = f.claimSeq
	return f.claimSeq
}

// touchLocked records that root was claimed or found in the current
// eviction epoch. Caller holds discoverMu.
func (f *scorerFlags) touchLocked(root string) {
	if f.touched == nil {
		f.touched = map[string]uint64{}
	}
	f.touched[root] = f.epoch
}

// evictIdleIndexes drops every indexed tree that no agent on the board is
// working in any more, and reports whether it freed anything.
//
// The board is the authority on who is still here, read as one snapshot on the
// writer loop so this cannot race a registration, a reclaim or a replay. Stale
// and dormant agents COUNT AS PRESENT: both can resume without registering
// again, and evicting the index under a dormant agent would take matching away
// from the case the board exists to serve. Only terminal records release one.
//
// It maps an agent's directory to a tree through the rootOf map this file
// already keeps, and never shells out to git. Resolving an unknown directory
// here would be a subprocess per unknown agent per pass, with the four-minute
// deadline gitDeadline documents, and it would buy nothing: a directory this
// process has never resolved cannot be holding one of the indexes it holds.
func (f *scorerFlags) evictIdleIndexes(ctx context.Context, eng *engine.Engine) bool {
	// A new epoch BEFORE the snapshot: anything that claims or finds a root
	// from here on stamps this epoch, and is kept below whatever the
	// snapshot said about it.
	f.discoverMu.Lock()
	f.epoch++
	started := f.epoch
	f.discoverMu.Unlock()
	places, err := eng.ActiveAgentCWDs(ctx)
	if err != nil {
		slog.Debug("work-overlap eviction could not read the board; keeping every index", "err", err)
		return false
	}
	if f.afterSnapshot != nil {
		f.afterSnapshot()
	}

	f.discoverMu.Lock()
	live := f.liveRootsLocked(places)
	var idle []string
	for root := range f.indexed {
		if !live[root] && f.touched[root] < started {
			idle = append(idle, root)
		}
	}
	for _, root := range idle {
		delete(f.indexed, root)
		delete(f.claimGen, root)
		delete(f.supplied, root)
		delete(f.suppliedAt, root)
		delete(f.suppliedHost, root)
		for cwd, r := range f.rootOf {
			if r == root {
				delete(f.rootOf, cwd)
			}
		}
		// THE SCORER GOES WITH THE BOOKKEEPING, under the same lock. This
		// released discoverMu first and removed the scorer after, and a
		// discovery or a shipment in that gap claimed the slot and installed
		// a replacement which the removal then deleted, leaving bookkeeping
		// that said indexed over a scorer that was gone: later discovery
		// skipped the rebuild and a repeated shipment said "already
		// installed". RemoveScorerForRepo takes the engine's match lock and
		// the status lock, neither of which is ever held while discoverMu
		// is taken, so the order is safe. Round thirteen of the pre-release
		// review.
		eng.RemoveScorerForRepo(root)
		slog.Info("work-overlap matching released a repository index whose agents have all gone",
			"repo", root)
	}
	f.discoverMu.Unlock()
	return len(idle) > 0
}

// liveRootsLocked maps the board's working directories to the indexed roots
// they are in. Caller holds discoverMu.
func (f *scorerFlags) liveRootsLocked(places []engine.AgentPlace) map[string]bool {
	live := make(map[string]bool, len(places))
	for _, p := range places {
		cwd := p.CWD
		// ON THE MACHINE THE INDEX SERVES. An index is served to the
		// machine it was shipped from (or to this one, when the daemon
		// mined it), so only an agent on that machine can be keeping it
		// alive: an agent elsewhere at the same path is in a different
		// tree, is refused the index, and was holding the slot its own
		// shipment needed. Round fifty-seven of the pre-release review.
		keeps := func(root string) bool { return f.suppliedHost[root] == p.Host }
		if root := f.rootOf[cwd]; root != "" {
			if keeps(root) {
				live[root] = true
			}
			continue
		}
		// No resolved root for this directory: discovery failed there, which
		// is exactly the tree an agent ships an index for, and the shipment
		// records the root under itself. A directory under an indexed root
		// is that root's, and saying so needs no git. Without this the pass
		// at the repository ceiling evicted a supplied index under an agent
		// registered from a subdirectory of it. Pre-release review, round
		// three.
		for root := range f.indexed {
			if underDir(cwd, root) && keeps(root) {
				live[root] = true
			}
		}
	}
	return live
}

// maxIndexedRepos bounds the number of trees mined. High enough for any real
// fleet, low enough that a stray registration cannot start unbounded work.
const maxIndexedRepos = 16

// repoReadable reports why a tree cannot be indexed, or nil if it can.
//
// Returns the error rather than a bool because the two reasons are completely
// different problems for the operator: "not a git checkout" is nothing to fix,
// while "operation not permitted" is a daemon that has been denied access to a
// directory it was pointed at, and only the second deserves an explanation.
func repoRootOf(ctx context.Context, cwd string) (string, error) {
	// BOUNDED, because git does not always fail: it hangs.
	//
	// On macOS /usr/bin/git is a shim that dispatches into the selected Xcode.
	// Run from a launchd agent against a TCC-protected folder (Desktop,
	// Documents, Downloads) it blocks on an access prompt that can never be
	// shown to a background process, so it waits forever. Found on a real
	// machine: a rev-parse child of the daemon sat there for four minutes, the
	// indexing goroutine never returned, and every later registration was
	// deduplicated against a tree that was still "in progress".
	//
	// Unbounded work behind a deduplicating latch is a permanent silent
	// failure, which is the shape this file exists to avoid.
	ctx, cancel := context.WithTimeout(ctx, gitDeadline)
	defer cancel()
	// #nosec G204 -- argv is passed directly, no shell; cwd comes from an
	// agent's own registration and is only ever used as a working directory.
	cmd := procexec.Command(ctx, "git", "-C", cwd, "rev-parse", "--show-toplevel")
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("incomplete output from git; repository identity is unknown: %w", err)
	}
	if err == nil {
		return repositoryOf(strings.TrimSpace(string(out))), nil
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("git did not answer within %s (if a permission dialog is "+
			"on screen, answering it and registering again is all that is needed)", gitDeadline)
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return "", errors.New(msg)
	}
	return "", err
}

// notACheckout reports whether git's refusal for cwd is the ordinary answer,
// that the directory is not a checkout or no longer exists, rather than a tree
// the daemon cannot read.
//
// Production `dibs doctor` listed ~/Desktop, project folders that HOLD
// checkouts, `/` and a deleted worktree as "cannot be read by the daemon",
// with a hint about macOS folder access, and every one of them was readable.
// Matching has nothing to index there, which is neither a fault nor worth a
// warning, and the hint sent the operator after a grant they had given.
//
// git's words alone do not settle it: refused a protected folder, git cannot
// see .git, walks upward and also says "not a git repository". So the daemon
// confirms with its own bounded read, and only a read that completes clears
// the directory.
func notACheckout(cwd string, err error) bool {
	if _, statErr := os.Stat(cwd); errors.Is(statErr, fs.ErrNotExist) {
		return true
	}
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		return false
	}
	return readsWithin(cwd, readCheckDeadline)
}

// readCheckDeadline bounds notACheckout's read. git has already answered by
// then, so a protected folder that would block has normally made git time out
// instead; this is the backstop, not the common path.
const readCheckDeadline = 5 * time.Second

// readsWithin reads one entry of dir and reports whether that completed in
// time. A read blocked on a consent prompt is left behind rather than
// abandoned with its prompt, for the reason gitDeadline gives.
func readsWithin(dir string, limit time.Duration) bool {
	done := make(chan error, 1)
	go func() {
		// #nosec G304 -- an agent's registered working directory, listed and never read
		f, err := os.Open(dir)
		if err == nil {
			_, err = f.ReadDir(1)
			_ = f.Close()
			if errors.Is(err, io.EOF) {
				err = nil // an empty directory was read
			}
		}
		done <- err
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err == nil
	case <-timer.C:
		return false
	}
}

// gitDeadline bounds any git the daemon runs against a tree it was told about.
//
// Generous on purpose. The first call against a protected folder on macOS puts
// a permission dialog on the user's screen, and that is a PERSON deciding, not
// a hang. A 20-second bound killed the git while the dialog was still up, which
// left the prompt with no process to grant to: the permission could never be
// given, and the daemon had made the thing it was diagnosing impossible to fix.
//
// So the deadline is long enough to read and answer a dialog, and a genuinely
// hung git costs this once per repository and is then reported. Waiting a few
// minutes once beats making the grant unobtainable.
const gitDeadline = 4 * time.Minute

// tccHint explains the macOS case, which is the one that looks like a bug.
//
// A launchd agent does not inherit the Full Disk Access granted to the app that
// installed it, so a daemon started at login is refused ~/Desktop, ~/Documents
// and ~/Downloads while the same binary run from a terminal reads them fine.
// Every git call against such a path blocks, which empties the project label
// and leaves matching with nothing to index, and none of that names the cause.
//
// IT ALSO HAS TO MATCH THE FAILURE, not just the location. This chose the
// advice by path alone, so a directory under ~/Desktop that simply has no .git
// was told to move the checkout or grant the daemon Full Disk Access, with the
// real answer, "not a git repository", sitting in the error text underneath.
// Both remedies are heavier than the fix and one of them moves a working tree
// for nothing. Reported by an agent that followed it.
//
// The distinguishing symptom is in the comment above: TCC makes git BLOCK, so
// the failure is a deadline, not a fast refusal. A clean answer from git means
// git ran, which means this is not the permission case.
func tccHint(cwd string, err error) string {
	blocked := errors.Is(err, context.DeadlineExceeded) ||
		(err != nil && strings.Contains(err.Error(), "signal: killed"))
	if runtime.GOOS != "darwin" || !protectedOnMacOS(cwd) || !blocked {
		return "check the path exists and is a git checkout"
	}
	return "this is inside a macOS protected folder (Desktop, Documents, Downloads). " +
		"A daemon started by launchd is not granted access to those, and /usr/bin/git " +
		"BLOCKS rather than failing, so the call times out. Nothing needs granting: an " +
		"agent registering from inside the tree through the stdio bridge ships the " +
		"index itself (file paths and commit subjects, never contents), and matching " +
		"works there once it has. Full Disk Access would also work, and a coordination " +
		"daemon should not hold it; a checkout outside those folders needs nothing at all"
}

// protectedOnMacOS reports whether a path is inside a TCC-protected folder.
func protectedOnMacOS(cwd string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	for _, name := range []string{"Desktop", "Documents", "Downloads"} {
		guarded := filepath.Join(home, name)
		if cwd == guarded || strings.HasPrefix(cwd, guarded+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// notifyFor is the notify bar to run with: the operator's if they set one,
// otherwise a measured one.
// readable says whether the daemon may run git in dir. False for an index
// an agent SHIPPED, whose root names a directory on the shipper's machine.
func (f *scorerFlags) notifyFor(
	ctx context.Context, dir string, cc *overlap.CoChange, deployed overlap.Scorer, readable bool,
) float64 {
	if f.notify != 0 {
		return f.notify
	}
	// NOT AGAINST A TREE THIS MACHINE CANNOT READ. Calibration samples
	// commits and builds a held-out index by running git in the root, and
	// a shipped index's root is a path on the SHIPPER's machine: if some
	// unrelated checkout happens to sit at that path here, the threshold
	// that decides which suggestions an agent sees was measured on it,
	// and if nothing does, this retries the very access the shipment
	// exists to avoid. An uncalibrated threshold is the operator's
	// configured one, which is the honest answer when there is nothing
	// here to measure. Round forty-nine of the pre-release review.
	if !readable {
		slog.Debug("not calibrating against a tree this daemon cannot read; the shipped index "+
			"keeps the configured notify threshold", "repo", dir, "notify", f.notify)
		return f.notify
	}
	cal, ok := f.calibrateNotify(ctx, dir, cc, deployed)
	if !ok {
		return f.notify
	}
	slog.Info("work-overlap matching calibrated itself",
		"repo", dir, "notify", fmt.Sprintf("%.3f", cal.Notify),
		"unrelated_pairs_also_mentioned", fmt.Sprintf("%d of %d", cal.NegAboveNotify, cal.Pairs),
		"join", "0 (opt in with -match-join)",
		"override", "-match-notify, or [match] notify_threshold in dibs.toml")
	return cal.Notify
}

// calibrateNotify measures a notify threshold on the repository just indexed.
//
// The same measurement `dibs calibrate` performs, on the same corpus, at a cost
// the daemon has already paid for by indexing: milliseconds on a small
// repository, a couple of seconds on a large one, against the hundreds of
// milliseconds indexing itself took.
//
// A failure returns false and changes nothing. It is reported at INFO rather
// than swallowed, because "matching is loud" and "matching could not measure
// its own bar" are the same symptom from outside and only one of them is
// actionable.
func (f *scorerFlags) calibrateNotify(
	ctx context.Context, dir string, cc *overlap.CoChange, deployed overlap.Scorer,
) (overlap.Calibration, bool) {
	cases, err := overlap.SampleCommits(ctx, dir, 200, 25, 0)
	if err != nil || len(cases) == 0 {
		slog.Info("work-overlap matching could not calibrate itself; every scored match "+
			"will be mentioned until a notify threshold is set",
			"repo", dir, "err", err, "fix", "dibs calibrate, then -match-notify <value>")
		return overlap.Calibration{}, false
	}
	// Held out, for the same reason `dibs calibrate` holds out: scoring a
	// commit against an index that contains it measures memorisation.
	holdOut := make([]string, 0, len(cases))
	for _, c := range cases {
		holdOut = append(holdOut, c.Message)
	}
	heldOut, err := overlap.NewLexicalHolding(ctx, dir, cc, holdOut)
	if err != nil {
		return overlap.Calibration{}, false
	}
	cal, err := overlap.CalibrateWith(ctx, deployed, heldOut, cases)
	if err != nil || cal.Pairs == 0 {
		return overlap.Calibration{}, false
	}
	return cal, true
}

// historyUnreadable decides whether a failed mine is a fault or an ordinary
// empty repository, and reports it as whichever it is.
//
// Only reached when mining already failed, so the extra git call costs nothing
// on the path that works.
// historyUnreadable decides whether a tree with no mineable history is a tree
// with nothing IN it, or a tree this daemon could not read.
//
// The two want opposite things from the operator, which is why they are told
// apart: "no commits yet" ends with "nothing is broken", and saying that about
// a permissions failure or a timeout is telling somebody not to look at the
// thing that is wrong.
func historyUnreadable(ctx context.Context, eng *engine.Engine, dir string, err error, off func(string, error)) {
	if !unborn(ctx, dir) {
		off("could not read git history", err)
		return
	}
	eng.NoteUnreadableTree(dir,
		"no work-overlap matching for "+dir+" yet: it is a git repository with no "+
			"commits. Matching is mined from git log, so there is nothing to learn from "+
			"until the first commit. Nothing is broken and nothing needs fixing")
	slog.Info("work-overlap matching skipped a repository with no commits", "repo", dir)
}

// unborn reports whether a checkout has no commits yet.
//
// `git rev-parse --verify HEAD` is the cheapest question that distinguishes an
// unborn branch from a repository the daemon cannot read: both fail, and only
// this one is ordinary.
func unborn(ctx context.Context, dir string) bool {
	// #nosec G204 -- git is a literal and dir came from rev-parse --show-toplevel.
	err := procexec.Command(ctx, "git", "-C", dir, "rev-parse", "--verify", "HEAD").Run()
	return err != nil
}

// repositoryOf collapses a linked worktree onto the repository it belongs to.
//
// THE BUG THIS FIXES, and it is not an edge case. `git rev-parse
// --show-toplevel` answers with the WORKTREE, so two agents in two worktrees of
// one repository were indexed under two different roots, scored by two
// different models, and never compared with each other. They are editing the
// same code. Worktrees are how a fleet parallelises work on ONE repository
// precisely so its agents do not collide, so Dibs was blind exactly where it
// was most needed, and mined the identical history once per worktree while
// being so.
//
// The repository's own checkout is the natural key: every worktree shares its
// common directory, and any worktree sees the full history, so one index serves
// them all and their agents are scored against each other.
//
// Identify is the one that already knows this. The stdio bridge has resolved
// worktrees to their parent for `repo_dir` all along while this file did not,
// which is the disagreement issue #13 predicted, so this uses that
// implementation rather than adding a third opinion. It is cached, so the
// common case costs nothing.
//
// Falls back to the worktree whenever the answer is not a plain `<repo>/.git`:
// a separate git dir or a bare repository has no primary checkout to mine, and
// a wrong key is worse than an unshared one.
func repositoryOf(worktree string) string {
	if worktree == "" {
		return worktree
	}
	worktree = paths.Canonical(worktree)
	common, _, _, ok := paths.Identify(worktree).Identity()
	if !ok || filepath.Base(common) != ".git" {
		return worktree
	}
	primary := paths.Canonical(filepath.Dir(common))
	if primary == "" || primary == worktree {
		return worktree
	}
	if fi, err := os.Stat(primary); err != nil || !fi.IsDir() {
		return worktree // the repository has no checkout of its own to mine
	}
	return primary
}

// sidecarWorthIt is where the built-in scorer stops being enough.
//
// Not a guess. SPEC-CHANNELS.md records tier-0 recall@10 measured across five
// real repositories: 0.488 at 121 files, 0.229 at 1,142, and about 0.20 from
// 6,000 upward. Recall roughly halves as a repository grows, because shared
// vocabulary dilutes while the file count does not, and abstention stays near
// zero throughout: the scorer is not giving up, it is answering less precisely,
// which is worse. A thousand files is where the measurements first show it.
const sidecarWorthIt = 1000

// recommendSidecar tells the coordinator, and the operator when nobody holds
// that role, that this repository is past what the built-in scorer does well.
//
// Dibs measures this at index time and used to keep it to itself. A fleet whose
// matching is quietly at half its recall has no way to learn that: the board
// looks the same, declarations are answered, and the absence of a warning reads
// as "no overlap" rather than as "asked a scorer that is out of its depth". The
// operator asked for exactly this to be surfaced, and the machinery already
// existed for Dibs to report its own shortcomings as ordinary mail.
//
// Silent when a sidecar is configured. Standing advice is remembered outside
// the fold across restarts, and batched with other newly relevant repositories.
func (f *scorerFlags) recommendSidecar(eng *engine.Engine, dir string, files int, scorer string, notify float64) {
	if f.embedURL != "" || files < sidecarWorthIt {
		return
	}
	eng.QueueAdvisory(engine.Advisory{
		Key:      scorerAdviceKey(eng.HostID(), dir),
		Revision: f.scorerAdviceRevision(scorer),
		Remedy: "The built-in scorer is measured below its best at this size: tier-0 recall@10 " +
			"is 0.488 at 121 files and about 0.20 from 6,000 files upward. Matching still answers " +
			"less precisely; an absence of overlap warnings is weaker evidence than it looks.\n\n" +
			recommendationFor(f, dir, files),
		What: fmt.Sprintf("%s: %d tracked files, scorer %s, notify threshold %g, join threshold %g.",
			dir, files, scorer, notify, f.join),
	})
}

// recommendationFor is the remedy text, separated so a test can assert it names
// a command a reader can actually run. "Remedy is what to do. Required: a report
// without one is an alarm."
func recommendationFor(f *scorerFlags, dir string, files int) string {
	_ = dir
	_ = files
	_ = f
	return "Point Dibs at an embeddings service to raise it: `dibd -match-embed-url " +
		"<url> -match-embed-model <name>`. Measured head to head on identical cases, tier 2 " +
		"gains +68% recall@5 and +28% MRR, and the gain is at the TOP of the list, which is " +
		"the part that decides whether two agents meet. It runs on your own hardware: " +
		"contrib/embed-sidecar/ ships an MLX one, and Ollama, vLLM, TEI, LM Studio and " +
		"llama.cpp's server all speak the endpoint. Then re-run `dibs calibrate`: thresholds " +
		"are per-scorer as well as per-repository, so switching without recalibrating " +
		"silently changes who gets matched. Full numbers in SPEC-CHANNELS.md."
}
