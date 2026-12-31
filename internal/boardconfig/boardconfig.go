// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package boardconfig is dibs.toml: the one type, and the one loader.
//
// It exists because there were two. The daemon decoded the file into its own
// struct and refused any key it did not recognise; `dibs mcp-config`, which has
// to describe the daemon an agent will connect to, decoded a four-field
// projection and checked the rest against a hand-kept list of key NAMES. That
// list could only ever validate spelling, so `[limits] agent_ttl = 10` passed
// the CLI and produced a configuration while `dibd -check` refused the same
// file: the daemon would not start, and the command telling an operator how to
// connect to it reported success.
//
// A file that two programs must agree about belongs to neither of them.
package boardconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/liveness"
)

// Config is everything dibd can be told. Every field is optional: running
// `dibd` with no arguments and no config file must always do the right thing.
// Written as <dir>/dibs.toml for people who want to get their hands dirty.
type Config struct {
	Addr              string            `toml:"addr"`               // listen address
	ClientTransport   string            `toml:"client_transport"`   // local IPC or remote verified HTTPS
	Name              string            `toml:"name"`               // a hostname Remap routes to this board
	TLSCert           string            `toml:"tls_cert"`           // explicit cert (else auto)
	TLSKey            string            `toml:"tls_key"`            //
	InsecurePlaintext bool              `toml:"insecure_plaintext"` // force plaintext off-loopback
	Match             MatchConfig       `toml:"match"`              // work-overlap matching
	Limits            LimitsConfig      `toml:"limits"`             // coordination timings
	Supervise         liveness.Settings `toml:"supervise"`          // stalled-subagent detection
	Invites           InvitesConfig     `toml:"invites"`            // autonomous child invitations
	Public            PublicConfig      `toml:"public"`             // optional invitation-only listener
	Link              LinkConfig        `toml:"link"`               // optional board-link listener
	Clock             ClockConfig       `toml:"clock"`              // Linux UTC trust policy
	Join              JoinConfig        `toml:"join"`               // optional joined-host TLS listener

	// set reports whether a key was written in the file, as opposed to holding
	// its zero value because nobody mentioned it. Unexported, so it is not a
	// setting; nil for a zero Config, which reads as "nothing was written".
	set      func(key ...string) bool
	Roles    RolesConfig    `toml:"roles"`    // standing coordinator/admin agents
	Wake     WakeConfig     `toml:"wake"`     // which news may extend an agent's turn
	Hooks    HooksConfig    `toml:"hooks"`    // what a lifecycle-hook delivery carries
	Identity IdentityConfig `toml:"identity"` // who an unidentified session is taken to be
	Ledger   LedgerConfig   `toml:"ledger"`   // how much ledger history is kept
	// Relocate is where an agent can be MOVED on purpose: see RelocateExec.
	Relocate map[string]RelocateExec `toml:"relocate"`
	// RetiredWakeCooldowns records obsolete keys for startup and doctor diagnostics.
	RetiredWakeCooldowns []RetiredWakeCooldown `toml:"-"`
	// RetiredWakeSettings includes every removed wake key, for boot and doctor.
	RetiredWakeSettings []RetiredWakeSetting `toml:"-"`
}

// InvitesConfig is the operator's once-only issuance policy. Human proofs
// always permit issuance; coordinator/any widen which existing agents may act.
type InvitesConfig struct {
	Who     string `toml:"who"`       // human, coordinator or any (default)
	MaxLive int    `toml:"max_live"`  // per agent issuer; default 4
	MaxTTLS int64  `toml:"max_ttl_s"` // per agent issuer; default 7 days
}

// IssuancePolicy supplies defaults without overwriting what the file states.
func (c InvitesConfig) IssuancePolicy() (who string, maxLive int, maxTTLS int64) {
	who, maxLive, maxTTLS = c.Who, c.MaxLive, c.MaxTTLS
	if who == "" {
		who = "any"
	}
	if maxLive == 0 {
		maxLive = 4
	}
	if maxTTLS == 0 {
		maxTTLS = 7 * 24 * 3600
	}
	return
}

func (c Config) validateInvites() error {
	if c.set != nil && ((c.set("invites", "max_live") && c.Invites.MaxLive == 0) ||
		(c.set("invites", "max_ttl_s") && c.Invites.MaxTTLS == 0)) {
		return errors.New("[invites] max_live and max_ttl_s must be positive; omit them for defaults")
	}
	who, live, ttl := c.Invites.IssuancePolicy()
	if who != "human" && who != "coordinator" && who != "any" {
		return errors.New("[invites] who must be human, coordinator or any")
	}
	if live < 1 || live > 1024 || ttl < 1 || ttl > 365*24*3600 {
		return errors.New("[invites] max_live must be 1..1024 and max_ttl_s must be 1s..365d (omit for 4 and 7d)")
	}
	return nil
}

// RelocateExec is one environment an agent can be moved to on purpose.
//
// NOT A WAKE ROUTE, and the difference is the whole design. A wake delivers
// into the harness an agent already runs in and never hosts one (hosting.go).
// A relocation runs the agent's thread somewhere else, which is exactly what
// a wake must never do, so it is a separate act: an agent or a person holding
// the relocate permission asks for it by name, it is ledgered with who did it,
// and these commands are the only ones Dibs will run that host an agent.
//
//	[relocate.headless]
//	argv = ["codex", "exec", "resume", "{thread}", "{message}"]
//
// Placeholders as for a wake, whole elements only: {thread}, {agent},
// {message}. The ChatGPT app is built in as `chatgpt-app` and needs no entry.
type RelocateExec struct {
	Argv []string `toml:"argv"`
}

// IdentityConfig is the [identity] table: what to do when a lifecycle hook
// arrives and cannot say which agent it belongs to.
//
// WHEN THAT HAPPENS, measured rather than imagined. A hook carries a session
// id when its harness can interpolate one: Claude Code and Codex both do.
// Gemini CLI's hooks are plain commands with no template variables, so it has
// nothing to pass, and matching the one agent working in that directory is the
// only reason a Gemini agent can be woken at all. The fallback is a feature
// before it is anything else.
//
// It is also a guess, and whose guess it should be depends on how somebody
// works. An operator running one agent per checkout wants the guess taken. One
// running several agents in a monorepo may want a new session to prove who it
// is. A third would rather be asked. So it is a setting, and `directory` is
// the default because it is what the shipped harnesses need.
type IdentityConfig struct {
	// Unidentified is "directory" (default), "strict", "ask" or "coordinator".
	//
	//   directory   - the single live agent working there, as before
	//   strict      - nobody; the session registers or goes without
	//   ask         - nobody, and the operator is notified so they can bind it
	//   coordinator - nobody, and the coordinator agent is told so it can
	//
	// The three that resolve to nobody all leave the mail on the board: it is
	// delivered the moment the session identifies itself, and nothing is lost
	// except the immediacy that a guess would have bought.
	Unidentified string `toml:"unidentified"`
}

// HooksConfig is the [hooks] table: what a delivery through a harness
// lifecycle hook actually contains.
//
// THE DECISION THIS SETTING EXISTS FOR, stated because it was got wrong in
// both directions. A hook delivery used to carry 240 characters of the message
// body. That was removed after a measured finding: hook_poll is authenticated
// by nothing, so any process holding this machine's coordination secret could
// name a peer's working directory and be handed that peer's private mail.
//
// The removal was right about the mechanism and wrong about the threat. Every
// agent on a Dibs board is the SAME PERSON'S agent, already holding that
// secret, already able to call every tool. A confidentiality boundary between
// them costs a round trip on every delivery and buys almost nothing against an
// adversary who is, by construction, the operator. What it cost was the
// product: an agent was woken to be told that something had arrived, and then
// had to spend check_in, read_mail and ack to find out what, with a warning
// preamble in front of it, when the text could have been in the first frame.
//
// So the body travels by default and the operator may turn it off. Off is the
// right answer for a machine where the accounts are not all yours, and that is
// the only situation where it is.
type HooksConfig struct {
	// MailBodies puts the message text in the hook delivery instead of a
	// pointer to it. On unless set false. Long bodies are still trimmed, with
	// read_mail named for the rest.
	MailBodies *bool `toml:"mail_bodies"`
}

// WakeConfig is the [wake] table.
//
// One key, because there is one real decision: does an agent hear about mail
// when it arrives, or when somebody next types at it.
//
// The default is when it arrives. A fleet that waits for a human to kickstart
// its responsiveness is not agentic, and a time-sensitive request sitting
// unseen because nobody was at the keyboard is the failure this product exists
// to prevent. Waking is not driving: what arrives is coordination data the
// agent may act on or decline, which the register result and dibs://skills say
// once. What Dibs must not do is instruct.
//
// `urgent` is for an operator who would rather an FYI never cost a turn, and
// `none` for one who wants Dibs strictly pull-shaped. Neither is the default,
// because both trade away awareness for tokens and that is a trade only the
// person paying should make deliberately.
type WakeConfig struct {
	// SenderWakeAlertAfter waits this long before an idle, still-pending
	// queue observation alerts the sender.
	SenderWakeAlertAfter string `toml:"sender_wake_alert_after"`

	// ExtendTurnFor is "all" (default), "urgent", or "none".
	ExtendTurnFor string `toml:"extend_turn_for"`

	// NoticesWake decides whether situational awareness alone may extend a turn.
	//
	// A notice is something that happened TO an agent and that it could not
	// infer: it was evicted, its request was approved, somebody joined the space
	// it is working in. Useful, and not all of it is worth resuming a session
	// for, which is the cost this setting exists to control.
	//
	// Waking an agent means extending a turn on a thread that may be long and
	// whose prompt cache is cold, and on a fleet of idle sessions that is a real
	// bill to pay for "somebody joined your space".
	//
	// ON by default even so, because "an agent is told what happened to it" is a
	// guarantee this project already makes, in SPEC and in the browser suite,
	// and quietly making a guarantee conditional to save tokens is the wrong way
	// round: an operator who cares about the tokens can say so, and one who
	// never reads this file keeps the behaviour the documentation promises.
	//
	// Set it false to make notices pull-only. Nothing is lost when you do: they
	// queue, they ride along on any wake that happens for another reason, and
	// they arrive in full at the agent's own check_in, which it makes once per
	// activation anyway. What changes is latency, not delivery.
	//
	// Mail is unaffected either way: a peer waiting on an answer still wakes its
	// recipient, because somebody is blocked on that and nobody is blocked on
	// knowing who joined a space.
	NoticesWake *bool `toml:"notices_wake"`
	// Sockets decides whether the session-socket routes run at all: the
	// daemon's peer-socket wake and the bridge's self-wake. On by default.
	// The guide promised an operator a configuration with no unsolicited
	// activations and named only the turn-extension setting and the absence
	// of [wake.exec] entries, while both socket routes stayed on. A pointer,
	// so absent reads as true. Found by the pre-release review, round
	// twenty-seven.
	Sockets *bool `toml:"sockets"`
	// ResumeAfterAppRestart is the eligible Dibs-activity window for a ChatGPT
	// app process replacement. Zero (the default) disables the sweep.
	ResumeAfterAppRestart string `toml:"resume_after_app_restart"`
	// RestartOpenInterval paces global ChatGPT thread opens; default 2s.
	RestartOpenInterval string `toml:"restart_open_interval"`
	// RemindStaleAfter is how long a live session may go without coordinating
	// before its hook digest says so: "1h" by default, "off" to disable.
	//
	// An agent that registers, declares and then works for hours without
	// calling Dibs again reads as dormant while it is busy, and peers writing
	// to it are told so. The reminder names the corrective call (check_in,
	// then update or declare). It never extends a turn: it rides on a digest
	// delivered for another reason and on the ambient line to the person, and
	// it repeats no more often than this interval. Issue #53.
	RemindStaleAfter string `toml:"remind_stale_after"`

	// Exec is how to REACH an agent that is not running, per harness. See
	// WakeExec. Absent means the board cannot start anything, which is the
	// default and was the only behaviour before this existed.
	Exec map[string]WakeExec `toml:"exec"`
}

// LimitsConfig is the [limits] table: the timings an operator's fleet actually
// changes. Everything else in core.Limits is a safety bound rather than a
// preference, and is deliberately not exposed.
type LimitsConfig struct {
	// FullBoard selects idle-seat displacement (the default) or strict refusal.
	FullBoard string `toml:"full_board"`
	// AgentTTL is how long an agent may go silent before it is treated as
	// crashed. It matters more than it looks: a stale owner YIELDS its
	// exclusive agents, so an agent that is merely busy: a long build, a slow
	// tool call, a big test run makes no Dibs calls for its duration: can be
	// declared dead and lose an agent it is still working in.
	//
	// The default of 5m suits chatty agents. Fleets that run long silent steps
	// want more; fleets that want fast crash detection want less. There is no
	// value that is right for both, which is why this is a knob and not a
	// better constant.
	AgentTTL string `toml:"agent_ttl"`

	// IdleTTL is agent_ttl's counterpart for agents that gave no PID, where
	// silence is the only evidence available.
	//
	// It needs its own knob because it governs the configuration Dibs itself
	// tells people to use: `dibs mcp-config` prints a plain HTTP client, which
	// registers without a pid, so an operator who sets agent_ttl and points that
	// client at the daemon changes nothing and waits 45 minutes for a lapse
	// they thought they had configured to 5.
	IdleTTL string `toml:"idle_ttl"`

	// MaxPersistentAgents caps standing identities, and needs a knob because a
	// fleet's size is not a constant Dibs can guess.
	//
	// A persistent agent holds its slot while dormant. That is the point of one:
	// its mailbox and memberships survive the harness restarting. The
	// consequence is that the ceiling is reached by ACCUMULATION rather than by
	// concurrency, and on a real board it was: sixteen standing roles against a
	// default of sixteen, so registration was refused while the board held
	// sixteen agents of a possible sixty-four.
	//
	// Exposed as configuration and not raised as a default, because the default
	// being reached is usually a signal worth reading: siblings accumulate when
	// agents cannot prove they are themselves, and the fix for that is to
	// reclaim them rather than to make more room. A fleet that genuinely runs
	// forty standing roles should say so here.
	MaxPersistentAgents int `toml:"max_persistent_agents"`
	// MaxAcceptedDebt limits open accepted work independently of unread mail.
	MaxAcceptedDebt int `toml:"max_accepted_debt"`

	// MaxAgents caps live agents of every kind. Its counterpart above is the one
	// usually hit first, since ephemeral agents leave when they finish.
	MaxAgents int `toml:"max_agents"`

	// BlobStoreBytes caps the attachment store. It is a HARD bound: when the
	// store is over it, eviction drops referenced content rather than exceed
	// it, so a recipient can end up holding a message that names a blob which
	// is gone. Fleets that exchange large artifacts want this bigger; a machine
	// with little disk to spare wants it smaller. Accepts a plain byte count.
	BlobStoreBytes int64 `toml:"blob_store_bytes"`

	// BlobMaxAge is the longest any attachment is kept, attached to a message
	// or not: screenshots, designs and files agents send the person, and files
	// the person sends back. The message keeps its line about the attachment
	// and says it expired. Default 168h (seven days); at least one hour.
	BlobMaxAge string `toml:"blob_max_age"`
}

// MatchConfig is the [match] table (SPEC-CHANNELS.md §7).
//
// It belongs in a file rather than only in flags because the two numbers that
// matter are MEASURED, not chosen: `dibs calibrate` prints thresholds for a
// specific repository, and retyping them onto a command line every restart is
// how a carefully calibrated bar quietly becomes a guess again.
//
// Every field is optional and a flag always wins, so an operator can override
// one setting for one run without editing anything.
type MatchConfig struct {
	// Repo enables matching. Empty means off: an index built from the wrong
	// repository is worse than none, so this is never inferred.
	Repo string `toml:"repo"`
	// Join is the auto-join threshold. 0 means suggest only. There is no safe
	// default: it is unitless and scorer-relative, so run `dibs calibrate`.
	Join float64 `toml:"join_threshold"`
	// Notify is the mention threshold.
	Notify float64 `toml:"notify_threshold"`
	// History bounds the co-change mining.
	History int `toml:"history"`
	// Deadline bounds the scorer; declaring work never blocks on it.
	Deadline string `toml:"deadline"`
	// EmbedURL points at a tier-2/3 embedding service (contrib/embed-sidecar).
	EmbedURL string `toml:"embed_url"`
	// EmbedModel is the model to request from it.
	//
	// Every other match setting could live here and this one could not, so an
	// operator using an embedding service had to retype `-match-embed-model` on
	// every restart while the URL beside it sat in the file. That is precisely
	// what this table exists to stop.
	//
	// There is deliberately no embed_key: a bearer token belongs in the
	// environment (DIBS_MATCH_EMBED_KEY), not in a file people paste into
	// issues and commit by accident.
	EmbedModel string `toml:"embed_model"`
	// EmbedQueryPrefix / EmbedDocPrefix override the retrieval markers Dibs
	// infers from the model name.
	//
	// Retrieval models are asymmetric and every family marks its two sides
	// differently. Dibs knows the common conventions, but a model it has not
	// heard of gets none, and measured on this repository, a model addressed
	// without its markers separates related from unrelated work about half as
	// well. Set these when you know the convention Dibs does not.
	EmbedQueryPrefix string `toml:"embed_query_prefix"`
	EmbedDocPrefix   string `toml:"embed_doc_prefix"`
	// DirectorRequired gates joins on a coordinator admitting them. Off by
	// default: it serialises the fleet behind one agent.
	DirectorRequired bool `toml:"director_required"`

	// AutoJoin: "declared" (default), "always", or "never".
	//
	// Who decides whether a match becomes a membership. The default lets Dibs
	// join you only on DECLARED overlap: both agents named the same ref, which is
	// a fact rather than a similarity score, and offers everything else as a
	// proposal for the agent to judge. See engine.MatchConfig.AutoJoin for why
	// that turned out to be the right split.
	AutoJoin string `toml:"auto_join"`
}

// WakeExec is how the board reaches an agent that is not running.
//
// Dibs is meant to be a phone, and a phone that only rings while you are
// already holding it is not one. Until this existed, an agent had to be
// executing for mail to arrive: hooks fire on an agent's own turn boundary, and
// an idle session has no boundary coming. That made the delivery guarantee
// conditional on the recipient already being awake, which is the opposite of
// what a message service is for.
//
// ARGV, NEVER A SHELL STRING, and never anything an agent said. The command is
// the operator's, out of their own config file, and the only substitutions are
// whole argv elements. An agent that could contribute any part of this would
// have arbitrary code execution on the machine through the message it sends,
// which is the one failure that would be worse than not delivering at all.
//
//	[wake.exec.codex]
//	argv = ["codex", "queue", "--thread", "{thread}", "--message", "{message}"]
//
// Placeholders, each replaced as a COMPLETE element: {thread}, {agent},
// {from}, {type}, {message}. Anything else is left alone.
//
// A COMMAND DELIVERS INTO A HARNESS, IT NEVER STARTS THE AGENT. This example
// used to be `codex exec resume`, with `codex queue` as a fallback for a
// thread the app held open. `exec resume` delivers to nobody: it runs the
// thread itself in a headless Codex Dibs started, which is Dibs hosting an
// agent, and the operator rejected it on finding their ChatGPT threads running
// that way. HostsAnAgent refuses it and DeliveringWakeRoutes keeps only the
// delivering half of the old recipe. Fallback remains for a harness with two
// delivering commands; it is not how to reach a thread nobody holds open.
type WakeExec struct {
	// Argv is the command and its arguments. Empty means this harness has no
	// wake command, which is the default and is not an error.
	Argv []string `toml:"argv"`
	// Fallback is tried only when Argv exits non-zero. Same rules, same
	// substitutions, same confirmation by exit status. Optional.
	Fallback []string `toml:"fallback"`
	// Cooldown is refused in new typed configurations. Existing TOML keys are
	// ignored and reported through RetiredWakeCooldowns, so upgrades still boot.
	Cooldown time.Duration `toml:"-"`
}

// RolesConfig is the [roles] table.
type RolesConfig struct {
	// Coordinator gets breadth with ONE narrow reach into private content:
	// broadcast, force-release, merge and evict, plus adopting a peer that is
	// not active, which moves that agent's messages into a live mailbox so they
	// can be read. That last one is the point of adoption and it is ledgered.
	//
	// This said "never another agent's mail", which is the flat claim
	// internal/core/roles.go records as already found wrong once. Repeating it
	// in the newly centralised config type would have reintroduced a false
	// authorisation contract in the file an operator reads to decide who gets
	// this. Admin is still the difference in kind: it reads every mailbox,
	// without adopting anything.
	Coordinator []string `toml:"coordinator"`
	// Admin adds the god view, mail included. Grant it only to an agent trusted
	// as the operator trusts themselves.
	Admin []string `toml:"admin"`
	// Identity binds a declared name to the FINGERPRINT of the agent that may
	// hold it, and it is what makes a standing role safe on a board with no
	// history.
	//
	// A name on its own authenticates nobody. The pin file records whoever
	// registered under a declared name first and holds them to it afterwards,
	// which stops a later impostor and does nothing about the first one: an
	// agent that read dibs.toml, or guessed that `admin = ["fleet-lead"]` is a
	// likely line, could register under that name before the operator's own
	// agent came up and be handed the god view with every mailbox in it.
	//
	// A FINGERPRINT, and never the nonce itself. The first version of this
	// asked for the raw nonce, which was worse than the hole it closed: a nonce
	// is the whole recovery credential, so an agent under the same account that
	// read dibs.toml could reattach AS the admin, rotate its token and take its
	// mailbox at any time, rather than merely winning a two-minute race. Found
	// by the pre-release review round after the one that added it.
	//
	// The daemon prints the fingerprint of any agent that registers under a
	// declared name it cannot yet verify, so the way to fill this in is to
	// start the agent and copy the line out of the log. Nothing secret is
	// typed, stored or transmitted.
	//
	//	[roles]
	//	admin = ["fleet-lead"]
	//	[roles.identity]
	//	fleet-lead = "9f2b...64 hex characters, from the daemon's log"
	Identity map[string]string `toml:"identity"`
}

// Load reads <dir>/dibs.toml if present. A missing file is not an error: zero
// config is the supported default, not a degraded mode.
//
// Both dibd and `dibs mcp-config` call this, which is the point of the package:
// a file the daemon refuses must not be one the command describing that daemon
// accepts.
func Load(dir string) (Config, error) {
	return LoadWithPublicOverrides(dir, nil)
}

// LoadWithPublicOverrides lets explicit daemon flags override public file
// settings before the same validation runs. Unknown keys still refuse first.
// Other readers use Load: they have no command-line override to apply.
func LoadWithPublicOverrides(dir string, override func(*PublicConfig)) (Config, error) {
	var c Config
	// #nosec G304 -- a path inside the daemon's own data directory, or one the
	// operator pointed the CLI at. Same-user access only; refusing it would mean
	// refusing to run.
	path := filepath.Join(dir, "dibs.toml")
	b, err := os.ReadFile(path) // #nosec G304 -- the board's own data directory
	if os.IsNotExist(err) {
		// ABSENT MEANS ABSENT. ReadFile follows a symlink, so a dibs.toml
		// that is a link to nothing read as no configuration at all, the
		// defaults replaced the configured address, and the CLI's own
		// readability guard passed: this directory's secret went to whatever
		// answered at the default. Found by the pre-release review, round
		// twenty-three.
		if _, lerr := os.Lstat(path); lerr == nil {
			return c, fmt.Errorf("%s is a symlink to nothing: fix or remove the link "+
				"rather than run on defaults that are not what this board was configured "+
				"with", path)
		}
		if override != nil {
			override(&c.Public)
		}
		return c, c.validatePublic()
	}
	if err != nil {
		return c, err
	}
	retired, err := FindWakeCooldowns(b)
	if err != nil {
		return c, err
	}
	c.RetiredWakeCooldowns = retired
	c.RetiredWakeSettings, err = FindRetiredWakeSettings(b)
	if err != nil {
		return c, err
	}
	md, err := toml.Decode(string(b), &c)
	if err != nil {
		return c, err
	}
	// A key TOML did not recognise is a key that did nothing.
	//
	// Silently ignoring it is the worst outcome available: `[limit]` for
	// `[limits]`, or `agent_ttl` under `[match]`, parses cleanly, changes
	// nothing, and leaves the operator certain they configured something. They
	// then debug the behaviour they were trying to change. Decode reports what
	// it could not place, so say so and name it.
	if un := md.Undecoded(); len(un) > 0 {
		keys := make([]string, 0, len(un))
		for _, k := range un {
			if isWakeCooldown(k) || isWakeIdle(k) {
				continue
			}
			keys = append(keys, k.String())
		}
		// TYPED, because two readers of this file need opposite answers.
		// The daemon must refuse: an operator who misspelled a key has to be
		// told nothing took effect. A client that only needs the address out
		// of the file must not, because a key this build does not know may be
		// one a newer daemon does; see UnknownSettingsError.
		if len(keys) > 0 {
			return c, &UnknownSettingsError{Keys: keys}
		}
	}

	// WHICH KEYS WERE ACTUALLY WRITTEN, carried into validation.
	//
	// An unset duration and an explicit `every = "0s"` are the same zero in the
	// struct, and they mean opposite things: one is "use the default" and the
	// other is a setting the daemon then ignores, because Settings.Apply
	// overlays only values above zero. Refusing every zero would refuse the
	// default; refusing none of them let `min_age = "0s"` read as configured
	// and do nothing. Only the decoder knows the difference. Found by the
	// pre-release review, which noted this list claimed to cover ignored
	// settings and had no zero case at all.
	c.set = md.IsDefined
	if override != nil {
		override(&c.Public)
	}
	return c, c.Validate()
}

// MinAgentTTL is the floor for any lease duration in [limits].
//
// Agents renew at half the TTL, so anything shorter marks healthy agents
// crashed between their own keepalives.
const MinAgentTTL = 5 * time.Second

// AutoJoinPolicies is every value [match] auto_join accepts.
//
// Taken from the engine's own constants by TestConfigVocabulariesMatchTheEngine,
// because inventing one was worse than not checking at all: a validator built
// on "declared", "predicted" and "off" refused the working configurations
// `always` and `never`, and recommended two values that silently behave as
// declared. A vocabulary check has to be against the vocabulary that exists.
var AutoJoinPolicies = map[string]bool{"declared": true, "always": true, "never": true}

// WakePhases is every value [wake] extend_turn_for accepts.
//
// String literals rather than the engine's constants, because this package must
// not import the engine: `dibs` reads this file and has no business linking the
// daemon's internals. TestWakePhasesMatchTheEngine holds the two together.
var WakePhases = []string{"all", "urgent", "none"}

// CheckDuration parses a duration setting and enforces the floor.
func CheckDuration(table, key, raw string) (time.Duration, error) {
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("[%s] %s = %q is not a duration: write it like \"5m\", "+
			"\"90s\" or \"1h\": %w", table, key, raw, err)
	}
	if d < MinAgentTTL {
		return 0, fmt.Errorf("[%s] %s = %q is below the %s floor: agents renew their "+
			"lease at half the TTL, so anything shorter marks healthy agents crashed "+
			"between their own keepalives", table, key, raw, MinAgentTTL)
	}
	return d, nil
}

// MinBlobMaxAge keeps an attachment alive long enough to be attached and
// read: the put→send grace window is ten minutes.
const MinBlobMaxAge = time.Hour

// CheckBlobMaxAge parses [limits] blob_max_age; "" means the default.
func CheckBlobMaxAge(raw string) (time.Duration, error) {
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("[limits] blob_max_age = %q is not a duration: write it "+
			"in hours, like \"168h\" for seven days: %w", raw, err)
	}
	if d < MinBlobMaxAge {
		return 0, fmt.Errorf("[limits] blob_max_age = %q is below %s: an attachment "+
			"could expire before its recipient opened it", raw, MinBlobMaxAge)
	}
	return d, nil
}

// CheckCount refuses a negative ceiling.
func CheckCount(table, key string, raw int) error {
	if raw < 0 {
		return fmt.Errorf("[%s] %s = %d: a ceiling cannot be negative", table, key, raw)
	}
	return nil
}

// Validate refuses what this file can be wrong about on its own.
//
// Decoding and unknown keys are not the whole of what makes a configuration
// unusable: `agent_ttl = "10"` is a string, decodes cleanly, and is not a
// duration, and `extend_turn_for = "everything"` is a perfectly good string that
// names no policy. Both stopped the daemon while `dibs mcp-config` printed a
// complete configuration around them and exited 0. Raised by the pre-release
// review, one round after the shared type was supposed to have ended this.
//
// What stays with the daemon is the part that needs the daemon's own defaults:
// whether a ceiling set here exceeds one that is not, and whether a blob cap
// clears a maximum blob size this package does not know. Those are checked
// where those values live, and this does not claim otherwise.
func (c Config) Validate() error {
	for _, check := range []func() error{
		c.validateAddr, c.validateClientTransport, c.ValidateName, c.validateTLS, c.validateLimits, c.validateMatch,
		c.validateSupervise, c.validateWake, c.validateRoles, c.validateIdentity,
		c.validateRelocate, c.validateInvites, c.validateLedger, c.validatePublic, c.Join.Validate, c.Link.Validate,
		c.Clock.validate,
	} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

// ClockConfig records a local operator's Linux UTC trust policy.
type ClockConfig struct {
	Trust string `toml:"trust"`
}

// TrustsSystem reports whether the operator explicitly vouches for host UTC.
func (c ClockConfig) TrustsSystem() bool { return c.Trust == "system" }

func (c ClockConfig) validate() error {
	switch c.Trust {
	case "", "kernel", "system":
		return nil
	default:
		return errors.New(`[clock] trust must be "kernel" (the default) or "system" for an independently managed clock`)
	}
}

// LedgerConfig is how much ledger history a start keeps.
type LedgerConfig struct {
	// History is a duration ("24h", the default) or "all". Lines older than
	// it are folded into the snapshot at start and removed from the ledger;
	// read_mail_history reaches back this far. The person chose 24 hours on
	// 2026-10-12, after a full replay kept the board down for eleven minutes.
	History string `toml:"history"`
}

// DefaultLedgerHistory is how much history is kept with no [ledger] history.
const DefaultLedgerHistory = 24 * time.Hour

// LedgerHistory is the window to keep; zero means keep everything.
func (c Config) LedgerHistory() time.Duration {
	h := strings.TrimSpace(c.Ledger.History)
	if h == "" {
		return DefaultLedgerHistory
	}
	if h == "all" {
		return 0
	}
	d, _ := time.ParseDuration(h) // validated
	return d
}

func (c Config) validateLedger() error {
	h := strings.TrimSpace(c.Ledger.History)
	if h == "" || h == "all" {
		return nil
	}
	d, err := time.ParseDuration(h)
	if err != nil || d < time.Hour {
		return fmt.Errorf("[ledger] history = %q: give a duration of at least 1h (for example \"24h\" "+
			"or \"168h\"), or \"all\" to keep every line. History older than it is folded into "+
			"the snapshot and deleted at the next start", c.Ledger.History)
	}
	return nil
}

// Unidentified is every value [identity] unidentified accepts.
var Unidentified = []string{"directory", "strict", "ask", "coordinator"}

// validateIdentity refuses a policy nobody implements, for the reason the
// wake validator exists: a misspelled setting that decodes fine reads as
// applied and silently is not, and this one decides who gets somebody's mail.
func (c Config) validateIdentity() error {
	u := c.Identity.Unidentified
	if u == "" {
		return nil
	}
	for _, p := range Unidentified {
		if u == p {
			return nil
		}
	}
	return fmt.Errorf("[identity] unidentified = %q: use \"directory\" (default: "+
		"the one agent working there, which is how a harness with no session id "+
		"is reached at all), \"strict\" (nobody; the session registers or goes "+
		"without), \"ask\" (nobody, and you are notified so you can bind it) or "+
		"\"coordinator\" (nobody, and the coordinator agent is told)", u)
}

// validateRoles catches the two ways a standing role reads as configured and
// is not.
func (c Config) validateRoles() error {
	// A NAME HAS TO BE ONE. An empty or whitespace-only entry is never granted
	// to anybody, and with a fingerprint beside it the daemon reads the
	// declaration as "the operator has chosen a coordinator" and withholds the
	// launch claim. The board then gets neither the standing role nor the
	// bootstrap path that exists for its absence: a fresh install with no
	// coordinator and no way to take one, from a typo.
	for _, names := range []struct {
		key  string
		list []string
	}{{"coordinator", c.Roles.Coordinator}, {"admin", c.Roles.Admin}} {
		for _, n := range names.list {
			if strings.TrimSpace(n) == "" {
				return fmt.Errorf("[roles] %s contains an empty name. No agent can "+
					"register under it, so the role is granted to nobody, and a "+
					"declared coordinator also withholds the launch claim: the board "+
					"would come up with no coordinator and no way to take one",
					names.key)
			}
			if n != strings.TrimSpace(n) {
				return fmt.Errorf("[roles] %s names %q, which has leading or trailing "+
					"space. Agents register the trimmed name, so this matches nobody "+
					"and waits forever", names.key, n)
			}
		}
	}
	declared := map[string]int{}
	for _, n := range c.Roles.Coordinator {
		declared[n] |= 1
	}
	for _, n := range c.Roles.Admin {
		declared[n] |= 2
	}
	// One agent, one role string. Naming the same agent in both lists made the
	// reconciler grant coordinator and then admin on every pass through the
	// startup window: admin, coordinator, admin, fifteen seconds apart, two
	// ledger entries each time and a window in between where admin-only calls
	// fail. Not a race the operator could see, and not something they meant.
	// Found by the pre-release review.
	for name, in := range declared {
		if in == 3 {
			return fmt.Errorf("[roles]: %q is named as both coordinator and admin, "+
				"and an agent holds ONE role: the reconciler would grant one and then "+
				"the other on every pass. Admin already includes what coordinator can "+
				"do, so name it in admin alone", name)
		}
	}
	for name, fp := range c.Roles.Identity {
		if declared[name] == 0 {
			return fmt.Errorf("[roles.identity]: %q is not named in [roles] coordinator "+
				"or admin, so this line grants nothing and reads as though it does", name)
		}
		if !isFingerprint(fp) {
			// The likeliest wrong value is the NONCE itself, which is what the
			// first version of this feature asked for and is a credential: a
			// nonce in a file another same-user agent can read is that agent's
			// route to reattaching AS the role holder.
			return fmt.Errorf("[roles.identity] %s: expected a 64-character hex "+
				"fingerprint, not %d characters. If you put the agent's NONCE here, "+
				"take it out: it is that agent's whole recovery credential, and this "+
				"file is readable by everything running as you. Start the agent and "+
				"copy the fingerprint the daemon logs for it", name, len(fp))
		}
	}
	return nil
}

// isFingerprint reports whether s is the shape RolePinFingerprint produces.
func isFingerprint(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// validateAddr: the daemon BINDS this one, so it may not carry a scheme.
// net.Listen takes host:port and cannot bind a URL. A client's DIBS_ADDR is a
// different grammar and is checked where it is used.
func (c Config) validateAddr() error {
	if c.Addr == "" {
		return nil
	}
	if _, _, found := strings.Cut(c.Addr, "://"); found {
		return fmt.Errorf("[addr] %q carries a scheme, and the address a daemon "+
			"listens on cannot: write it as host:port. dibd hands this to net.Listen "+
			"verbatim, so it would fail at bind rather than here", c.Addr)
	}
	_, port, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("[addr] %q is not a host:port address: %w", c.Addr, err)
	}
	// AND THE PORT HAS TO BE ONE.
	//
	// SplitHostPort is a parse, not a check: it takes "not-a-port" and "99999"
	// happily, and `dibd -check` returns after replay without ever attempting
	// the bind. So the check an operator runs BEFORE stopping the daemon they
	// are replacing reported success for a configuration that cannot start.
	// A stronger version of this rule already existed in the CLI and had no
	// callers at all, which is the shape of a rule that was written and never
	// wired up.
	n, perr := strconv.Atoi(port)
	if perr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("[addr] %q is not a port number in %q: net.Listen refuses "+
			"it, so the daemon would fail at bind. Ports run from 1 to 65535",
			port, c.Addr)
	}
	return nil
}

// validateTLS: HALF a pair is a mistake, and it looked like an absence. The
// daemon started and served plaintext, or an unrelated self-signed certificate,
// while the operator's explicit setting did nothing.
func (c Config) validateTLS() error {
	cert, key := c.TLSCert, c.TLSKey
	if cert == "" && key == "" {
		return nil
	}
	if cert == "" || key == "" {
		return fmt.Errorf("tls_cert and tls_key must be set together: one without " +
			"the other describes half a transport, and the daemon would start on " +
			"whichever one the resolver picked instead")
	}
	// AND THE PAIR HAS TO LOAD.
	//
	// This checked only that both strings were present, so `dibd -check`
	// reported a good configuration for paths that do not exist, and the test
	// blessed /c.pem and /k.pem as a "complete certificate pair". The check is
	// what an operator runs before stopping the old daemon during a takeover:
	// it said yes, the old daemon stopped, and the replacement failed inside
	// ServeTLS with the port already released. `mcp-config` emitted a
	// complete-looking https configuration for the same board.
	//
	// Loading it is the same question ServeTLS asks, moved to the one moment
	// where the answer is still cheap.
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("tls_cert %q and tls_key %q cannot be loaded as a pair "+
			"(%w), so this daemon would report itself configured and then fail every "+
			"connection. Check that both exist, are readable, and belong together",
			cert, key, err)
	}
	// AND IT HAS TO BE VALID TODAY.
	//
	// Loading proves the pair belongs together, not that anybody will accept
	// it. An expired certificate serves perfectly and every client refuses the
	// connection, which is the same total, silent, all-at-once failure the
	// auto-managed path already renews to avoid; the explicitly configured path
	// had no such check at all, so `dibd -check` blessed a board nobody could
	// reach.
	leaf, perr := x509.ParseCertificate(pair.Certificate[0])
	if perr != nil {
		return fmt.Errorf("tls_cert %q does not parse (%w)", cert, perr)
	}
	now := time.Now()
	switch {
	case now.After(leaf.NotAfter):
		return fmt.Errorf("tls_cert %q expired on %s. It will serve, and every client "+
			"will refuse the connection", cert, leaf.NotAfter.Format("2006-01-02"))
	case now.Before(leaf.NotBefore):
		return fmt.Errorf("tls_cert %q is not valid until %s. Until then every client "+
			"refuses the connection", cert, leaf.NotBefore.Format("2006-01-02"))
	}
	// AND IT HAS TO NAME THIS BOARD.
	//
	// Valid dates and a matching key say the pair is coherent, not that it is
	// for us: a certificate for wrong.example loads, parses, is in date, serves
	// perfectly, and every client refuses on hostname verification. That is the
	// same silent, total, all-at-once failure the auto-managed path renews and
	// re-issues to avoid, and the configured path accepted it.
	//
	// THE HOSTNAME IS NOT ASKED HERE, and the reason is precedence.
	//
	// This layer sees `addr` in dibs.toml, and `-addr` and DIBS_ADDR both
	// outrank it. Checking against the file therefore refused a certificate
	// that is CORRECT for the address the daemon was told to bind: a board
	// configured for one address and started on another failed to load at all,
	// which is worse than the hole it was closing, and it happened at the layer
	// that cannot see the answer. The check belongs where the address is
	// settled, and cmd/dibd does it there for both startup and `-check`.
	//
	// What stays here is what this layer CAN answer: the pair loads, they match
	// each other, and the certificate is inside its validity window.
	return nil
}

// HostToVerify is the host an explicit certificate has to name, or "".
//
// Empty for a wildcard bind: 0.0.0.0 and :: serve whatever the client dialled,
// so nothing can be verified in advance. Empty for an empty address, because
// this package cannot see `-addr` or `DIBS_ADDR`, both of which outrank the
// config: assuming loopback here would refuse an explicit certificate that is
// correct for the address the daemon was actually told to bind, and `dibs
// upgrade` always passes `-addr`, so that refusal would land mid-cutover with
// the previous daemon already stopped.
//
// The daemon calls this again with its RESOLVED address, which is the one that
// closes the gap: a board with an explicit pair, no `addr` in dibs.toml and a
// certificate naming neither loopback nor anything else it serves used to reach
// ServeTLS and be refused by every client. Exported for that caller.
func HostToVerify(addr string) string {
	if addr == "" {
		return ""
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	switch strings.Trim(host, "[]") {
	case "", "0.0.0.0", "::":
		return ""
	}
	return strings.Trim(host, "[]")
}

func (c Config) validateLimits() error {
	if c.Limits.FullBoard != "" && !core.ValidFullBoardPolicy(c.Limits.FullBoard) {
		return fmt.Errorf("[limits] full_board: use displace_idle or refuse")
	}
	for _, d := range []struct{ key, raw string }{
		{"agent_ttl", c.Limits.AgentTTL},
		{"idle_ttl", c.Limits.IdleTTL},
	} {
		if _, err := CheckDuration("limits", d.key, d.raw); err != nil {
			return err
		}
	}
	for _, n := range []struct {
		key string
		raw int
	}{
		{"max_persistent_agents", c.Limits.MaxPersistentAgents},
		{"max_accepted_debt", c.Limits.MaxAcceptedDebt},
		{"max_agents", c.Limits.MaxAgents},
	} {
		if err := CheckCount("limits", n.key, n.raw); err != nil {
			return err
		}
	}
	if _, err := CheckBlobMaxAge(c.Limits.BlobMaxAge); err != nil {
		return err
	}
	if c.Limits.BlobStoreBytes < 0 {
		return fmt.Errorf("[limits] blob_store_bytes = %d: a store cannot hold a "+
			"negative number of bytes", c.Limits.BlobStoreBytes)
	}
	// AGAINST THE DEFAULT WHEN THE FILE OMITS THE OTHER SIDE.
	//
	// This compared the two only when the file set BOTH, on the reasoning that
	// the daemon's default "is not ours to know". It is: core.DefaultLimits is
	// the same value the daemon folds these over, and refusing to look at it
	// left exactly the hole this loader exists to close. With max_agents
	// omitted, `max_persistent_agents = 65` passed here and was refused by the
	// daemon at startup, so `dibs mcp-config` printed a complete configuration
	// and exited zero for a board that cannot boot. A shared loader that
	// accepts what the daemon rejects is worse than two loaders, because it
	// reads as a guarantee.
	limits := core.DefaultLimits()
	maxAgents := c.Limits.MaxAgents
	if maxAgents == 0 {
		maxAgents = limits.MaxAgents
	}
	if c.Limits.MaxPersistentAgents > maxAgents {
		how := fmt.Sprintf("max_agents = %d", maxAgents)
		if c.Limits.MaxAgents == 0 {
			how = fmt.Sprintf("the default max_agents of %d", maxAgents)
		}
		return fmt.Errorf("[limits] max_persistent_agents = %d exceeds %s, "+
			"so the lower ceiling is the one that binds and this setting would do "+
			"nothing: raise max_agents too, or lower this",
			c.Limits.MaxPersistentAgents, how)
	}
	// A store that cannot hold one maximum-sized blob evicts everything the
	// moment it is used, which looks like attachments not working rather than
	// like a setting. The daemon refuses it; so must anything describing the
	// daemon.
	if min := int64(limits.MaxBlobSize); c.Limits.BlobStoreBytes > 0 && c.Limits.BlobStoreBytes < min {
		return fmt.Errorf("[limits] blob_store_bytes = %d is smaller than one "+
			"maximum-sized blob (%d): the store would evict every attachment as "+
			"soon as it held one, and the daemon refuses to start on it",
			c.Limits.BlobStoreBytes, min)
	}
	return nil
}

// validateMatch covers the settings the daemon silently ignores rather than
// refusing, each of which produced a complete-looking configuration around a
// setting that never took effect.
func (c Config) validateMatch() error {
	if c.Match.History < 0 {
		return fmt.Errorf("[match] history = %d: a window cannot be negative, and a "+
			"negative one is ignored rather than refused", c.Match.History)
	}
	if c.set("match", "history") && c.Match.History == 0 {
		return fmt.Errorf("[match] history = 0 is ignored and the default window is " +
			"kept, so this reads as \"look at no history\" and does the opposite. " +
			"Remove the line for the default, or give it a real number of commits")
	}
	if d := c.Match.Deadline; d != "" {
		parsed, err := time.ParseDuration(d)
		if err != nil {
			return fmt.Errorf("[match] deadline = %q is not a duration: write it like "+
				"\"5m\" or \"90s\". An unparseable one is replaced with the default, so "+
				"the setting reads as applied and is not: %w", d, err)
		}
		// A deadline of zero or less reaches context.WithTimeout and has already
		// expired, so every match is cancelled before it starts and the board
		// goes on reporting matching as ready. Turning matching off is a real
		// thing to want and `auto_join = "never"` is how you say it.
		if parsed <= 0 {
			return fmt.Errorf("[match] deadline = %q gives every match no time at "+
				"all: the context is already expired when it is created, so nothing "+
				"is ever compared while the board reports matching as ready. To turn "+
				"matching off, set auto_join = \"never\"", d)
		}
	}
	// A threshold is a SCORE, and scores live in [0,1]. Negative or NaN reads
	// as "configured" and is not: a negative join threshold takes the setting
	// out of the explicit no-threshold state without replacing it, a negative
	// notify threshold clears every candidate for notification, and NaN also
	// defeats the "am I already coordinating this" comparison, which is what
	// stops two spaces opening for one piece of work.
	for _, th := range []struct {
		key string
		val float64
	}{
		{"join_threshold", c.Match.Join},
		{"notify_threshold", c.Match.Notify},
	} {
		if math.IsNaN(th.val) {
			return fmt.Errorf("[match] %s = nan: no comparison against nan is ever "+
				"true, so every score test it takes part in silently answers no, "+
				"including the one that stops a second space opening for work "+
				"somebody is already doing", th.key)
		}
		if th.val < 0 || th.val > 1 {
			return fmt.Errorf("[match] %s = %v: a score is between 0 and 1. Outside "+
				"that range the comparison is decided before any work is looked at, "+
				"and the setting reads as a threshold while being a constant answer",
				th.key, th.val)
		}
	}
	if j := c.Match.AutoJoin; j != "" && !AutoJoinPolicies[j] {
		return fmt.Errorf("[match] auto_join = %q: use \"declared\" (default: certainty "+
			"joins, guesses are proposed), \"always\" or \"never\". An unknown value "+
			"behaves as \"declared\" rather than being refused", j)
	}
	return nil
}

func (c Config) validateSupervise() error {
	for _, d := range []struct{ key, raw string }{
		{"every", c.Supervise.Every.String()},
		{"quiet", c.Supervise.Quiet.String()},
		{"frozen", c.Supervise.Frozen.String()},
		{"min_age", c.Supervise.MinAge.String()},
	} {
		if strings.HasPrefix(d.raw, "-") {
			return fmt.Errorf("[supervise] %s = %s: a negative interval is ignored "+
				"rather than refused, so it reads as configured and does nothing",
				d.key, d.raw)
		}
	}
	// min_duty is a FRACTION of a process's life, and neither end of it was
	// checked. Settings.Apply takes the value only when it is above zero, so a
	// negative one reads as configured and silently keeps the default: the
	// thing this validation exists to stop. Above 1 is worse than ignored.
	// convictedByDutyCycle ACQUITS a process whose duty exceeds the threshold,
	// so a threshold no duty can reach acquits nobody, and every process past
	// min_age becomes eligible for a stuck verdict. Found by the pre-release
	// review, which also noted the test claiming to cover ignored settings had
	// no case for either end.
	// An explicit zero is a setting that does not take. Settings.Apply overlays
	// only values above zero, so every one of these reads as configured and
	// silently keeps the default.
	if c.set != nil {
		for _, key := range []string{"every", "quiet", "frozen", "min_age", "min_duty"} {
			if !c.set("supervise", key) {
				continue
			}
			zero := c.Supervise.MinDuty == 0
			switch key {
			case "every":
				zero = c.Supervise.Every == 0
			case "quiet":
				zero = c.Supervise.Quiet == 0
			case "frozen":
				zero = c.Supervise.Frozen == 0
			case "min_age":
				zero = c.Supervise.MinAge == 0
			}
			if zero {
				return fmt.Errorf("[supervise] %s is set to zero, which is not "+
					"\"no limit\": the daemon takes this setting only when it is "+
					"above zero, so it keeps the default and nothing says so. "+
					"Remove the line to mean the default", key)
			}
		}
	}
	// NaN passes every comparison below, because no comparison against NaN is
	// true, and is then ignored by the same `> 0` test. TOML has NaN.
	if math.IsNaN(c.Supervise.MinDuty) {
		return errors.New("[supervise] min_duty = nan: no comparison against nan is " +
			"true, so it passes every range check and is then ignored. It is a " +
			"fraction in [0, 1]")
	}
	if d := c.Supervise.MinDuty; d < 0 || d > 1 {
		return fmt.Errorf("[supervise] min_duty = %v: it is the FRACTION of its life "+
			"a process must have spent running, so it lives in [0, 1]. A negative "+
			"value is ignored and the default is kept; above 1 no process can clear "+
			"it, so every process old enough is convicted of being stuck", d)
	}
	return nil
}

// SenderAlertDelay returns zero for the default, or a positive duration.
func (w WakeConfig) SenderAlertDelay() (time.Duration, error) {
	if w.SenderWakeAlertAfter == "" {
		return 0, nil
	}
	delay, err := time.ParseDuration(w.SenderWakeAlertAfter)
	if err != nil || delay <= 0 {
		return 0, fmt.Errorf("[wake] sender_wake_alert_after = %q: use a positive duration such as \"10m\"",
			w.SenderWakeAlertAfter)
	}
	return delay, nil
}

func (c Config) validateWake() error {
	if _, err := c.Wake.SenderAlertDelay(); err != nil {
		return err
	}
	// Load diagnoses the retired key by presence; nonzero typed values from
	// other callers must not silently survive validation either.
	for harness, x := range c.Wake.Exec {
		if err := validateWakeEntry(harness, x, c.Wake.Exec); err != nil {
			return err
		}
	}
	if _, _, err := c.Wake.AppRestart(); err != nil {
		return err
	}
	w := c.Wake.ExtendTurnFor
	if w == "" {
		return nil
	}
	for _, p := range WakePhases {
		if w == p {
			return nil
		}
	}
	return fmt.Errorf("[wake] extend_turn_for = %q: use \"all\" (default route policy; "+
		"Stop and sockets require actionable news), \"urgent\" (only work somebody is blocked on) "+
		"or \"none\" (never extend a turn)", w)
}

// validateWakeEntry checks one [wake.exec.<harness>] block.
//
// Split out because validateWake outgrew the complexity budget once every way
// a wake entry can look configured and do nothing had its own refusal. Each of
// those was found by a review round rather than imagined, which is why there
// are so many of them.
func validateWakeEntry(harness string, x WakeExec, all map[string]WakeExec) error {
	// The KEY is matched against the harness an agent reports, lowercased.
	// A blank one matches nothing that will ever register, so the entry is
	// unreachable while still counting towards "harnesses configured".
	if strings.TrimSpace(harness) == "" {
		return fmt.Errorf("[wake.exec] has an entry with a blank harness name. " +
			"The key is matched against the harness an agent reports, so this " +
			"one can never match anybody, and it still counts as a configured " +
			"harness at startup")
	}
	// The waker lowercases the key and does NOT trim it, so `" codex "`
	// validates, is announced as configured, and never matches a `Codex`
	// agent. Refused rather than trimmed here: silently accepting a
	// different string than the operator wrote is how a setting reads as
	// applied while meaning something else.
	if harness != strings.TrimSpace(harness) {
		return fmt.Errorf("[wake.exec.%q] has leading or trailing space. The key "+
			"is matched against the harness an agent reports, lowercased and not "+
			"trimmed, so this matches nobody while still counting as configured",
			harness)
	}
	// Two keys differing only in case collapse onto one lowercase entry, and
	// which executable survives is Go map iteration order: a configuration
	// whose behaviour changes between restarts.
	//
	// ANY pair that lowercases alike. This looked only for the exact lowercase
	// spelling, so `Codex` and `CODEX` both passed: the one collision it could
	// not see is the one where neither key is the canonical form.
	lower := strings.ToLower(harness)
	for other := range all {
		if other != harness && strings.ToLower(other) == lower {
			return fmt.Errorf("[wake.exec] has both %q and %q, which are the same "+
				"harness once lowercased. They collapse onto one entry and which "+
				"executable survives is map iteration order, so the board would "+
				"behave differently between restarts", harness, other)
		}
	}
	if x.Cooldown != 0 {
		return removedWakeCooldown(harness)
	}
	// An empty argv is the whole entry doing nothing. It loaded, startup
	// took the "there is a wake command" branch, skipped the entry for want
	// of an argv, and logged `harnesses=0` as though that were a capability:
	// success reported for a table that can start nobody. Refused with the
	// same words as the rest of this list, because it is the same mistake.
	if len(x.Argv) == 0 {
		return fmt.Errorf("[wake.exec.%s] has no argv, so nothing can be run for "+
			"that harness and the section does nothing at all. Give it the "+
			"command that resumes a thread, or remove the section", harness)
	}
	// TRIMMED, because " " is a perfectly good TOML string and a perfectly
	// useless program name. It passed `dibd -check`, startup logged "the
	// board can start an agent that is not running" with one harness
	// configured, and every wake then failed inside exec before starting
	// anything. Configuration approved, capability announced, nobody ever
	// woken: this list's own subject, in the section it was added for.
	if err := validateWakeArgv("wake.exec."+harness, "argv", x.Argv); err != nil {
		return err
	}
	// The fallback is a second command with the same power, so it gets the
	// same checks through the same function. Two copies of one rule is how this
	// repository's most expensive class of bug arrives.
	if len(x.Fallback) > 0 {
		if err := validateWakeArgv("wake.exec."+harness, "fallback", x.Fallback); err != nil {
			return err
		}
	}
	return nil
}

// validateWakeArgv is the rule every wake command obeys, whichever key it is
// under. Called on a non-empty argv.
// validateRelocate holds [relocate.*] to the rules a wake command keeps, and
// refuses the one name Dibs reserves.
func (c Config) validateRelocate() error {
	for name, x := range c.Relocate {
		lower := strings.ToLower(name)
		if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) {
			return fmt.Errorf("[relocate.%q] needs a plain name: it is what an agent "+
				"or a person types to move an agent there", name)
		}
		if lower == harnessenv.ChatGPTApp {
			return fmt.Errorf("[relocate.%s] is built in: Dibs opens a Codex thread in "+
				"the ChatGPT app itself. Remove the section, or give it another name", name)
		}
		for other := range c.Relocate {
			if other != name && strings.ToLower(other) == lower {
				return fmt.Errorf("[relocate] has both %q and %q, which are the same name "+
					"once lowercased", name, other)
			}
		}
		if len(x.Argv) == 0 {
			return fmt.Errorf("[relocate.%s] has no argv, so moving an agent there "+
				"would run nothing. Give it the command that runs a thread, or remove it", name)
		}
		if err := validateWakeArgv("relocate."+name, "argv", x.Argv); err != nil {
			return err
		}
	}
	return nil
}

func validateWakeArgv(section, key string, argv []string) error {
	// TRIMMED, because " " is a perfectly good TOML string and a perfectly
	// useless program name. It passed `dibd -check`, startup logged "the
	// board can start an agent that is not running" with one harness
	// configured, and every wake then failed inside exec before starting
	// anything. Configuration approved, capability announced, nobody ever
	// woken: this list's own subject, in the section it was added for.
	if strings.TrimSpace(argv[0]) == "" {
		return fmt.Errorf("[%s] %s starts with an empty string, so "+
			"there is no program to run. The first element is the executable, "+
			"and the rest are its arguments: there is no shell in this path "+
			"to work out what was meant", section, key)
	}
	// NOTHING AN AGENT SAID MAY CHOOSE THE PROGRAM.
	//
	// Whole-element substitution keeps a message body from being parsed as a
	// command, which is what makes the argv form safe. It does not make the
	// VALUES trustworthy: {agent}, {from} and {type} are derived from agents,
	// and argv[0] is handed straight to exec. A placeholder there would let a
	// peer's chosen name select the executable, which is a different rule
	// from quoting and the one this project actually states: the wake command
	// comes from the operator's file and nothing an agent said reaches it.
	if strings.HasPrefix(argv[0], "{") {
		return fmt.Errorf("[%s] %s[0] is %q: the program to run must "+
			"be named in this file and cannot be a placeholder. Substituted "+
			"values come from agents, and the one thing an agent must never "+
			"choose is which executable the board starts", section, key, argv[0])
	}
	return nil
}

// UnknownSettingsError is Load's report of keys it could not place. The config
// decoded; these keys did nothing.
//
// A type rather than a string because the same file is read by two programs
// with different authority over it. `dibd` owns the file and must refuse it,
// loudly, naming the keys: `[limit]` for `[limits]` parses cleanly and changes
// nothing, and an operator left to debug the behaviour they thought they had
// configured is the worst outcome available. The `dibs` bridge only needs the
// address out of the file, and it is often OLDER than the daemon: every
// `task install` leaves a running session's bridge on the previous build until
// that session restarts. A bridge that refused on a key it did not know, while
// claiming the daemon would refuse it too, blocked a live delivery on this
// machine on a key the daemon had already accepted and started on.
type UnknownSettingsError struct{ Keys []string }

func (e *UnknownSettingsError) Error() string {
	return fmt.Sprintf("unknown setting(s) in dibs.toml: %s: check the spelling and the "+
		"table they are under ([match], [limits]); nothing here took effect",
		strings.Join(e.Keys, ", "))
}

// ValidateName refuses a `name` that is not a hostname. Exported because the
// wizard checks an answer before handing it to Remap. The name is what
// Remap (the Agenxy name plane) routes to this board and what the daemon
// accepts as a browser origin, so it must be exactly a hostname: labels of
// letters, digits and hyphens, no scheme, no port, no path. Remap is the
// authority on what it will map; this only refuses what could never be one.
func (c Config) ValidateName() error {
	n := strings.TrimSpace(c.Name)
	if n == "" {
		return nil
	}
	malformed := n != c.Name || len(n) > 253 || strings.ContainsAny(n, "/:? ") ||
		strings.HasPrefix(n, ".") || strings.HasSuffix(n, ".")
	if malformed {
		return fmt.Errorf("name = %q: a board's name is a bare hostname such as \"dibs\" or \"board.lab\", "+
			"with no scheme, port or path; Remap routes it to this board", c.Name)
	}
	for _, label := range strings.Split(n, ".") {
		if !hostnameLabel(label) {
			return fmt.Errorf("name = %q: %q is not a hostname label", c.Name, label)
		}
	}
	return nil
}

// hostnameLabel is one dotted component of a hostname: 1 to 63 letters,
// digits and hyphens, not starting or ending with a hyphen.
func hostnameLabel(label string) bool {
	if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
		return false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// AppRestart returns the disabled-by-default activity window and paced-open
// interval. Both values are validated at config load, before any wake runs.
func (w WakeConfig) AppRestart() (time.Duration, time.Duration, error) {
	window, interval := time.Duration(0), 2*time.Second
	for _, item := range []struct {
		key, raw string
		out      *time.Duration
	}{
		{"resume_after_app_restart", w.ResumeAfterAppRestart, &window},
		{"restart_open_interval", w.RestartOpenInterval, &interval},
	} {
		if strings.TrimSpace(item.raw) == "" {
			continue
		}
		d, err := time.ParseDuration(item.raw)
		if err != nil || d < 0 || d > 24*time.Hour || (item.key == "restart_open_interval" && d == 0) {
			return 0, 0, fmt.Errorf("[wake] %s = %q: give a duration from 0 to 24h "+
				"(interval must be positive)", item.key, item.raw)
		}
		*item.out = d
	}
	return window, interval, nil
}
