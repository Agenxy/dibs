// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "strings"

// Ingress validation, kept apart from the fold on purpose.
//
// Admit and Apply were in one file, and the distinction between them is the
// single most expensive thing to get wrong in this package: Apply is also what
// replays the ledger, so a rule added there is retroactive and the daemon
// refuses to boot on data it wrote itself. AGENTS.md lists it first among the
// recurring bug classes. A reader who has to notice a function boundary to see
// which half they are editing is one edit away from that, and the file was at
// its length limit besides.

// MaxFingerprintBytes bounds an index fingerprint and a footprint's root
// path. A fingerprint is a digest (`sha256:…`, seventy-odd bytes) and a
// root is a path; three hundred is three orders of magnitude above real
// use and only ever catches a mistake or an abuse. See the check in
// Admit for what an unbounded one did to the ledger.
const MaxFingerprintBytes = 300

// Admit checks both shape and current-state constraints at production ingress.
// Replay calls Apply directly and never reaches this method.
func (s *State) Admit(op *Op) error {
	return s.admit(op, false)
}

// AdmitBeforeCapacity validates ingress before the writer resolves registration
// displacement and modern mailbox policy. It defers only those capacity checks;
// the writer must run their final admission before Apply. Replay calls neither.
func (s *State) AdmitBeforeCapacity(op *Op) error {
	return s.admit(op, true)
}

func (s *State) admit(op *Op, capacityPending bool) error {
	if op.Kind == OpBindBoardHuman {
		return s.admitHumanBinding(op)
	}
	if op.Kind == OpRecordIncidentFloor {
		return s.admitIncidentFloor(op)
	}
	if err := Admit(op, s.Limits); err != nil {
		return err
	}
	if err := admitReservedIdentityNonces(op); err != nil {
		return err
	}
	if err := s.admitReservedMailboxEffects(op); err != nil {
		return err
	}
	if err := s.admitServiceSender(op); err != nil {
		return err
	}
	if err := s.admitServiceAddresses(op); err != nil {
		return err
	}
	if err := s.admitLinkMail(op); err != nil {
		return err
	}
	if err := s.admitBoardLink(op); err != nil {
		return err
	}
	if err := s.admitHostCredential(op); err != nil {
		return err
	}
	if op.Kind == OpRotateAgentCredentials {
		return s.admitAgentCredentialRotation(op)
	}
	if op.Kind == OpRefreshSessionProcess && op.Token == "" {
		return s.admitObservedSessionRefresh(op)
	}
	if err := s.admitMergeActor(op); err != nil {
		return err
	}
	if err := s.admitMergeAdoptions(op); err != nil {
		return err
	}
	if err := s.admitPriorAdoption(op); err != nil {
		return err
	}
	if op.Kind == OpRegister || op.Kind == OpResume {
		if err := s.MergedNonceError(op.Nonce); err != nil {
			return err
		}
	}
	if err := s.admitRecovery(op); err != nil {
		return err
	}
	if !capacityPending || op.Kind != OpRegister {
		if err := s.admitFullBoard(op); err != nil {
			return err
		}
	}
	if err := s.admitWithdrawal(op); err != nil {
		return err
	}
	if err := s.admitSupersedes(op); err != nil {
		return err
	}
	if err := s.admitContact(op); err != nil {
		return err
	}
	if err := s.admitClaudeCold(op); err != nil {
		return err
	}
	if err := s.admitClaudeRelay(op); err != nil {
		return err
	}
	if err := s.admitContactNoticeRead(op); err != nil {
		return err
	}
	if err := s.admitStallNotice(op); err != nil {
		return err
	}
	if err := s.admitStalledWorkNotice(op); err != nil {
		return err
	}
	if op.Kind == OpCodexTurnObserved {
		return s.admitCodexTurnObserved(op)
	}
	if err := s.admitFinishedWakeNotice(op); err != nil {
		return err
	}
	if err := s.admitRegistrationName(op); err != nil {
		return err
	}
	if err := s.admitReportedMilestone(op); err != nil {
		return err
	}
	if err := s.admitOutcomeRead(op); err != nil {
		return err
	}
	if err := s.admitProject(op); err != nil {
		return err
	}
	if err := s.admitMailboxBudget(op); err != nil {
		return err
	}
	if err := s.admitBulkFYI(op); err != nil {
		return err
	}
	if err := s.admitMailboxPage(op); err != nil {
		return err
	}
	if err := s.admitResourceLimits(op, capacityPending); err != nil {
		return err
	}
	if err := s.admitBlobLimits(op); err != nil {
		return err
	}
	if err := s.admitSeatRouteClosure(op); err != nil {
		return err
	}
	if op.Kind != OpUpdate || op.Name == "" {
		return nil
	}
	l := s.AgentByToken(op.Token)
	if l == nil || l.Gone() || op.Name == l.Name {
		// Preserve the fold's authentication error, and don't retroactively
		// refuse an unchanged label a historical rename already published.
		return nil
	}
	return s.nameIsAnotherAddress(op, l)
}

func (s *State) admitContact(op *Op) error {
	if op.ContactOnce {
		switch op.Kind {
		case OpClaudeColdObserved, OpClaudeColdNotified, OpAntigravityApprovalContact, OpClaudeRelayNotified:
		default:
			return errf("E_BAD_CONTACT", "use the once-only policy on a specialized contact",
				"invalid once-only contact carrier")
		}
	}
	if op.ContactBinding != nil &&
		(op.ContactMailboxFull || op.Kind != OpContactEscalate && op.Kind != OpContactDiagnosed) {
		return errf("E_BAD_CONTACT", "record a binding only for a delivery-unconfirmed contact",
			"invalid contact binding carrier")
	}
	switch op.Kind {
	case OpAntigravityApprovalContact, OpAntigravityApprovalCleared:
		return s.admitAntigravityApprovalContact(op)
	case OpAntigravityQuotaContact:
		return s.admitAntigravityQuotaContact(op)
	case OpAntigravityQuotaRetry:
		return s.admitAntigravityQuotaRetry(op)
	case OpMailboxFullEpisode:
		return s.admitMailboxFullEpisode(op)
	case OpContactJoin:
		return s.admitContactJoin(op)
	case OpContactEscalate, OpContactDiagnosed, OpContactHosted:
		if err := admitContactReason(op); err != nil {
			return err
		}
		m := s.Messages[op.MsgSerial]
		if op.ContactMailboxFull {
			if !s.validMailboxContactSource(op, m) {
				return errf("E_BAD_CONTACT", "record mailbox contact only for a full recipient and its blocking ask",
					"invalid full-mailbox contact")
			}
			return nil
		}
		if m == nil || m.Terminal() || m.State != MsgStatePending || !m.ContactEligible() {
			return errf("E_BAD_CONTACT",
				"escalate only unread, open questions, requests, handoffs or high-priority notifies",
				"message %d is not eligible", op.MsgSerial)
		}
		l := s.Agents[m.To]
		if l.Retired() {
			return errf("E_BAD_CONTACT", "the recipient must still be recoverable", "recipient of %d is retired", op.MsgSerial)
		}
		if op.ContactBinding != nil {
			return s.admitBindingContact(op, m, l)
		}
		if op.Kind == OpContactHosted {
			host := s.Agents[op.To]
			if !s.validContactHost(l, host, op.ContactReason) {
				return errf("E_BAD_CONTACT", "check the recipient's recorded hosting agent",
					"hosting agent for %d changed", op.MsgSerial)
			}
		}
	case OpContactNotified, OpContactResolved:
		if s.Contacts[op.ContactSerial] == nil {
			return errf("E_NO_CONTACT", "read the outstanding contact notices", "contact %d is gone", op.ContactSerial)
		}
	}
	return nil
}

func (s *State) validContactHost(child, host *Agent, reason ContactReason) bool {
	if host.Retired() || host == child {
		return false
	}
	if reason == ContactVouchedParentHosted {
		return s.OpenVouchedParent(child) == host
	}
	return child.Agent != nil && child.Agent.HostedBy == host.ID && child.Agent.HostedByCreated == host.CreatedSerial
}

// Admit validates a caller op's shape. State.Admit adds current-state checks.
// Neither is called during replay.
//
// The distinction is the whole point, and it cost a daemon its own history to
// learn: this check first went into Apply, and Apply is also the fold that
// replays the ledger. A ledger holding ops that were legal when they were
// written then failed to replay under the stricter rule, and the daemon refused
// to start ("replay apply serial 12: E_EMPTY_BODY") on data it had itself
// written and acknowledged.
//
// So Apply must accept everything it has ever accepted, forever. Anything that
// tightens what callers may DO belongs here, at ingress, where it binds new ops
// and leaves history alone. Configurable metadata bounds follow this rule too.
// Future blob puts record admission/eviction; older puts retain their old fold.
func Admit(op *Op, lim Limits) error {
	if err := admitResourceShape(op, lim); err != nil {
		return err
	}
	if err := admitReaderFeatures(op); err != nil {
		return err
	}
	if err := admitDesktopApprovalSetting(op); err != nil {
		return err
	}
	if err := admitBridgeSurface(op); err != nil {
		return err
	}
	if err := admitMergeRequest(op, lim); err != nil {
		return err
	}
	if err := admitRestart(op, lim); err != nil {
		return err
	}
	if err := admitRecoveryNonces(op, lim); err != nil {
		return err
	}
	if err := admitReleaseNames(op, lim); err != nil {
		return err
	}
	if err := checkWithdrawal(op, lim); err != nil {
		return err
	}
	if err := checkSupersedes(op); err != nil {
		return err
	}
	// Bounds on replayed metadata, applied at ingress for the reason above: the
	// same strings are already in ledgers on disk, and rejecting them in Apply
	// would stop those daemons booting.
	//
	// Everything here ends up in State and is therefore re-read into memory on
	// every start, forever. The count of dirs and refs was bounded and the
	// SIZE of each was not, which bounds nothing: sixteen refs of two megabytes
	// each is thirty-two megabytes of permanent ledger, accepted silently. The
	// probe that found this pushed a 2 MiB session_id and a slot holding
	// 100,000 holds, and the board took both.
	//
	// A hold is a host resource name ("port:8080"), a ref a file path, an
	// AgentInfo field a harness name: the honest values are tens of bytes, so
	// these ceilings are three orders of magnitude above real use and only ever
	// catch a mistake or an abuse.
	if err := boundStrings(lim.MaxPathBytes, "dirs", op.Dirs); err != nil {
		return err
	}
	if err := boundStrings(lim.MaxPathBytes, "refs", op.Refs); err != nil {
		return err
	}
	// merge_agents names two rows, and the two ways of naming them wrong are
	// worth their own message: shape here, state in Apply where the State is.
	if op.Kind == OpMergeAgents {
		if op.To == "" || op.MergeInto == "" {
			return errf("E_BAD_REQUEST", "name both: the forked agent and the seat "+
				"it belongs to", "merge_agents needs an agent to absorb and one to keep")
		}
		if op.To == op.MergeInto {
			return errf("E_BAD_REQUEST", "name two different agents",
				"cannot merge %q into itself", op.To)
		}
	}
	if len(op.Holds) > lim.MaxDirs {
		return errTooLarge("holds", lim.MaxDirs)
	}
	if err := boundStrings(lim.MaxPathBytes, "holds", op.Holds); err != nil {
		return err
	}
	// AN INDEX FINGERPRINT IS A DIGEST, and was bounded only by "not
	// empty". It travels from an agent's shipped index onto every
	// declaration scored in it, so a 3 MiB one of `<` characters was
	// accepted, escaped past 18 MiB in the ledger line, and put the
	// ledger beyond what `dibs verify` can read back: append succeeded
	// and verification then failed with a scanner error, on every later
	// declaration too. The honest values are seventy-odd bytes. Round
	// fifty-four of the pre-release review.
	fps := make([]string, 0, len(op.Footprints)+1)
	fps = append(fps, op.Index)
	// A ROOT IS A PATH AND A FINGERPRINT IS A DIGEST, and round
	// fifty-four bounded both at the digest's size: peerFootprints fills
	// these roots in by itself, so one indexed clone at a path longer
	// than three hundred bytes made every declaration on the board fail
	// with E_TOO_LARGE. Paths are bounded like paths. Round fifty-six of
	// the pre-release review.
	paths := make([]string, 0, len(op.Footprints)+len(op.Predicted))
	for _, f := range op.Footprints {
		fps = append(fps, f.Index)
		paths = append(paths, f.Root)
		for _, p := range f.Files {
			paths = append(paths, p.Path)
		}
	}
	// AND EVERY PREDICTED PATH, which is the other way the same
	// unbounded string reaches the ledger: a shipped index whose file
	// list holds a three-megabyte name produced a prediction that was
	// accepted and written, and the line escaped past what `dibs verify`
	// can read back. Bounding the fingerprint alone left the hole open
	// through filenames. Round fifty-six.
	for _, p := range op.Predicted {
		paths = append(paths, p.Path)
	}
	if err := boundStrings(MaxFingerprintBytes, "index fingerprint", fps); err != nil {
		return err
	}
	if err := boundStrings(lim.MaxPathBytes, "predicted path", paths); err != nil {
		return err
	}
	// Every session id the caller can supply, not only the primary: the alias
	// arrives from `_meta` on every call, and registered_from is copied from
	// it. Round twenty of the pre-release review.
	for field, v := range map[string]string{
		"session_id": op.SessionID, "session_alias": op.SessionAlias,
		"registered_from": op.RegisteredFrom,
	} {
		if len(v) > lim.MaxNameBytes {
			return errTooLarge(field, lim.MaxNameBytes)
		}
	}
	// A choice is a button label, so it is bounded as a name and there are few of
	// them. Bounded here rather than in Apply for the reason at the top of this
	// function: these strings are already in ledgers on disk, and a rule added to
	// the fold is retroactive.
	if err := checkGrantRequest(op); err != nil {
		return err
	}
	if err := checkGrantRole(op); err != nil {
		return err
	}
	if err := checkPermissionOp(op, lim); err != nil {
		return err
	}
	if err := checkWaiting(op, lim); err != nil {
		return err
	}
	if err := checkTask(op); err != nil {
		return err
	}
	if err := checkQueue(op, lim); err != nil {
		return err
	}
	// Choices only mean something on a QUESTION.
	//
	// Admit bounded them and never asked what they were attached to, and Apply
	// stores them on any message, so send(type:"notify", choices:[...]) reported
	// success and wrote an option set nothing will ever render: a request uses
	// fixed approve and deny, and a notify or a handoff cannot be answered at
	// all. The sender is told it offered a choice and no reader will ever see
	// one. Found by a pre-release review.
	if len(op.Choices) > 0 && op.MsgType != MsgQuestion {
		return errf("E_BAD_TYPE",
			`send it as type "question": a request is approved or denied, and a notify `+
				"or a handoff is not answered at all, so choices on those would be "+
				"recorded and never shown to anybody",
			"a %s cannot carry choices", op.MsgType)
	}
	if len(op.Choices) > MaxChoices {
		return errTooLarge("choices", MaxChoices)
	}
	if err := boundStrings(lim.MaxNameBytes, "choices", op.Choices); err != nil {
		return err
	}
	// "Later" is the daemon's own way out, and cannot also be an answer.
	//
	// Up to three choices become the notification's buttons verbatim, and the
	// engine treats a press equal to its deferral label as "no answer yet". So
	// a question offering ["Now", "Later"] rendered both, and pressing the
	// stated answer recorded nothing: the operator answered, the asker went on
	// waiting, and no layer reported anything wrong. Found by a pre-release
	// review.
	//
	// Refused at ingress rather than renamed at the button, because the sender
	// chose that word and showing them something else is its own quiet lie. The
	// hint says what to write instead. Case-insensitive: the collision is what
	// the person reads, not what the byte comparison happens to match.
	for _, c := range op.Choices {
		// A blank choice becomes a blank BUTTON, and pressing it returns "",
		// which the engine reads as a dismissal. So the send succeeded, the
		// person pressed the option they were offered, and the asker went on
		// waiting with nothing reported wrong anywhere. The notifier uses each
		// value as both the visible title and the identifier, so there is not
		// even anything to render. Found by a pre-release review.
		if strings.TrimSpace(c) == "" {
			return errf("E_BAD_ARG",
				"give every choice a label: a blank one renders as an empty button, "+
					"and pressing it is indistinguishable from dismissing the question",
				"a choice is empty")
		}
		if strings.EqualFold(strings.TrimSpace(c), "later") {
			return errf("E_BAD_ARG",
				`pick another word: "Defer", "Not now", "Ask again" all work. `+
					`"Later" is the button Dibs adds itself for "no answer yet", so an `+
					`answer with that label would be recorded as no answer at all`,
				`"Later" is reserved: it is the deferral Dibs offers on every question`)
		}
	}
	if a := op.Agent; a != nil {
		for field, v := range map[string]string{
			"agent.harness": a.Harness, "agent.version": a.Version,
			"agent.surface": a.Surface, "agent.model": a.Model,
			"agent.provider": a.Provider, "agent.effort": a.Effort,
			"agent.title": a.Title, "agent.project": a.Project,
			"agent.branch": a.Branch, "agent.host": a.Host,
			// A host id is a key the bridge asserts (docs/NETWORK.md §2), and
			// an asserted field with no ceiling let a 17 MiB one through to
			// the ledger, past the reader's line cap. Round twenty.
			"agent.host_id": a.HostID,
		} {
			if len(v) > lim.MaxNameBytes {
				return errTooLarge(field, lim.MaxNameBytes)
			}
		}
		// A cwd is a PATH, and was bounded as if it were a name. 128 bytes is
		// generous for a model or a branch and ordinary for a working
		// directory: a macOS temp directory alone reaches ninety, and any
		// checkout a few levels inside a home directory passes it. The whole
		// register was then refused, so the agent could not coordinate AT
		// ALL, over a descriptive field. Relaxing an admission bound is safe in
		// the direction that matters: Admit runs only on ingress, so nothing
		// already in a ledger becomes inadmissible.
		for field, v := range map[string]string{
			"agent.cwd": a.CWD, "agent.repo_dir": a.RepoDir,
			"agent.repo_remote": a.RepoRemote, "agent.repo_roots": a.RepoRoots,
			"agent.repo_root": a.RepoRoot,
		} {
			if len(v) > lim.MaxPathBytes {
				return errTooLarge(field, lim.MaxPathBytes)
			}
		}
	}
	switch op.Kind {
	case OpSpaceAnnounce:
		// An announcement with nothing in it obliges every member to
		// acknowledge nothing, and re-pings them until they do. The UPPER bound
		// on a body was checked and the lower one was not.
		//
		// Not hypothetical: a whole coordination space between two agents ran
		// on empty announcements, because the caller sent the text under the
		// wrong key and the missing value became "". Each returned a serial and
		// a must_ack count, so it looked delivered from the sending side, while
		// the receiving agent saw an agent full of obligations that said nothing
		// and had to ask a human what was going on.
		if strings.TrimSpace(op.Body) == "" {
			return errf("E_EMPTY_BODY",
				"pass the announcement text as `body`",
				"`body` is empty: an announcement needs something to say, because it "+
					"obliges every member to acknowledge it, and an empty one obliges "+
					"them to acknowledge nothing")
		}
	case OpSpacePost:
		// A post obliges nobody, so an empty one is noise rather than a false
		// obligation, but it is still an event delivered to every member, and
		// the cause is the same slip.
		if strings.TrimSpace(op.Body) == "" {
			return errf("E_EMPTY_BODY", "pass the text as `body`",
				"`body` is empty: a post needs something to say")
		}
	case OpSendMessage:
		if op.DeliveryStart && op.MsgType != MsgQuestion && op.MsgType != MsgRequest {
			return errf("E_BAD_ARG", "delivery-start timing applies to questions and requests only",
				"delivery_start on a %s", op.MsgType)
		}
		// `adopt` is copied permanently into the message and therefore into the
		// ledger, before anything looks up whether that agent exists. It was
		// checked for message TYPE and never for length, so one authenticated
		// request could put most of the 96 MiB request cap of nonsense into the
		// encrypted ledger and into every replay of it, forever. An agent id is
		// a name; it is bounded like one. Found by a pre-release review.
		if len(op.Adopt) > lim.MaxNameBytes {
			return errTooLarge("adopt", lim.MaxNameBytes)
		}
	case OpUpdate:
		// Both of these were added to Apply, which is the mistake this file
		// exists to stop.
		//
		// Apply is also the fold. A bound enforced there is retroactive: lower
		// the limit in a later build and an op this release accepted and
		// ledgered makes that daemon refuse its own history at boot. The bounds
		// that predate this are left where they are rather than moved blind, and
		// the rule written at the top of this file is that NEW ones come here.
		// These two are new, and they went to the wrong place; a pre-release
		// review found them.
		//
		// Removing them from the fold is safe in the one direction that matters:
		// a fold can only break replay by getting STRICTER, never by getting
		// more permissive. Every op already on disk was admitted under these
		// same numbers.
		if len(op.Name) > lim.MaxNameBytes {
			return errTooLarge("name", lim.MaxNameBytes)
		}
		if len(op.Description) > lim.MaxDescBytes {
			return errTooLarge("description", lim.MaxDescBytes)
		}
	case OpSpaceRetitle:
		if len(op.Text) > lim.MaxNameBytes {
			return errTooLarge("topic", lim.MaxNameBytes)
		}
	}
	// Run cheap field checks first: an obviously oversized body should not
	// allocate a second JSON copy before its ordinary size refusal.
	return AdmitRecordSize(op)
}

// RemovedRecheckHint is shared by typed ingress and the MCP presence check.
const RemovedRecheckHint = "recheck_after was removed: Dibs no longer runs timers; " +
	"set your own (a shell sleep works) and declare waiting without it."

// checkWaiting bounds a declaration's wait. Admit, for the reason at the top
// of this file.
func checkWaiting(op *Op, lim Limits) error {
	if len(op.Waiting) > lim.MaxNameBytes {
		return errTooLarge("waiting", lim.MaxNameBytes)
	}
	if op.RecheckSec != 0 {
		return errf("E_BAD_ARG", RemovedRecheckHint, "recheck_after was removed")
	}
	return nil
}
