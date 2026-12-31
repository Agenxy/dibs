// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// The command vocabulary: the Op type and nothing that folds it.
//
// Split out of apply.go, which reached the 2000-line limit. The division is
// not arbitrary. Op is the ON-DISK FORMAT: every json tag here is frozen the
// moment a release writes one, and renaming a tag is silent data loss rather
// than a rename (TestLedgerFieldNamesAreFrozen, and the fingerprint beside it
// that a find-and-replace cannot recompute). Keeping it in its own file means
// a change to the wire format is a change to THIS file, and shows up as one in
// a diff, instead of arriving as four lines in the middle of the fold.

// Op is the single command type. The ledger stores ops verbatim (command
// sourcing); all impure inputs are recorded in the op so replay applies
// decisions rather than recomputing them (SPEC §2, §4).
type Op struct {
	IncidentFloor    IncidentFloor    `json:"incident_floor,omitzero"`
	IncidentOffline  bool             `json:"-"`
	ServiceSender    *ServiceSender   `json:"service_sender,omitempty"`
	ServiceID        string           `json:"service_id,omitempty"`
	ServicePrincipal ServicePrincipal `json:"-"`
	ServiceAdmin     bool             `json:"-"`

	PublicMembers       *[]string     `json:"public_members,omitempty"`
	LinkID              string        `json:"link_id,omitempty"`
	LinkTransfer        *LinkTransfer `json:"link_transfer,omitempty"`
	LinkedReceipt       *LinkReceipt  `json:"link_receipt,omitempty"`
	LinkPeerPin         string        `json:"-"` // TLS proved this pin for the current request
	LinkHiddenRecipient bool          `json:"-"` // the writer protects local reserved seats
	BoardLink           *BoardLink    `json:"board_link,omitempty"`
	LinkObserved        time.Time     `json:"-"` // writer-supplied enrollment time for Admit
	LinkProofAccepted   bool          `json:"-"` // engine compared a one-use proof on the writer
	// Presence of FullBoardPolicy moves new registration capacity validation
	// to Admit. Old ops keep their original Apply-time limit checks.
	FullBoardPolicy string             `json:"full_board_policy,omitempty"`
	Displaced       *AgentDisplacement `json:"displaced,omitempty"`
	CapacityHuman   string             `json:"capacity_human,omitempty"` // writer-identified human, outside agent ceilings

	RequiredFeatures []string `json:"required_features,omitempty"`

	RecoverFrom              string                `json:"-"` // ingress-only offer selector; never replayed
	RecoveryDeclarationTimes map[string]time.Time  `json:"recovery_declaration_times,omitempty"`
	Recovery                 *RecoveryRequest      `json:"recovery,omitempty"`
	RecoveryActor            *MergeActor           `json:"recovery_actor,omitempty"`
	SharedRecoveryWindow     *SharedRecoveryWindow `json:"shared_recovery_window,omitempty"`

	Kind string `json:"kind"`

	ProjectID         string            `json:"project_id,omitempty"`
	ProjectManagers   []string          `json:"project_managers,omitempty"`
	ProjectVersion    uint64            `json:"project_version,omitempty"`
	ProjectCharter    map[string]string `json:"project_charter,omitempty"`
	ProjectMailHuman  bool              `json:"-"` // ingress resolves the minted human identity
	ProjectActorHuman bool              `json:"-"` // writer authority, used by Admit only
	ProjectAssignment string            `json:"project_assignment,omitempty"`
	ProjectPower      bool              `json:"project_power,omitempty"` // writer admitted scope for force_release

	HostCredential *HostCredential `json:"host_credential,omitempty"`
	HostPrincipal  HostPrincipal   `json:"-"`
	HostAdmin      bool            `json:"-"`

	// MailTrafficV1 opts new sends into bounded daily counts; old folds stay unchanged.
	MailTrafficV1 bool `json:"mail_traffic_v1,omitempty"`

	// Writer-owned send semantics. Absent on old ops, so their capacity and
	// displacement folds remain unchanged.
	MailboxCapacity bool `json:"mailbox_capacity,omitempty"`
	// MailboxUnreadOnly records the split-budget policy for sends and acceptance.
	MailboxUnreadOnly bool `json:"mailbox_unread_only,omitempty"`
	// Recipient-selected prefix for a single bulk FYI acknowledgement.
	NotifyThroughSerial uint64 `json:"notify_through_serial,omitempty"`
	// A refused send records a contact failure against an existing blocking ask.
	ContactMailboxFull bool          `json:"contact_mailbox_full,omitempty"`
	ContactReason      ContactReason `json:"contact_reason,omitempty"`
	// The journal step for an observed Antigravity approval or quota failure.
	AntigravityStep uint64           `json:"antigravity_step,omitempty"`
	QuotaResetAt    time.Time        `json:"quota_reset_at,omitzero"`
	QuotaFailedAt   time.Time        `json:"quota_failed_at,omitzero"`
	CodexTurnReport *CodexTurnReport `json:"codex_turn_report,omitempty"`

	// Historical check_in ops retain read-all semantics. An activity_checkpoint
	// with a present selection, even an empty one, records the returned page;
	// older folds retain ordinary contact only. Replay never reruns ranking.
	MailboxSerials *[]uint64 `json:"mailbox_serials,omitempty"`
	MailboxPage    bool      `json:"-"`
	MailboxCursor  string    `json:"-"`
	MailboxLimit   int       `json:"-"`
	// Additive receipts on existing carriers. Older folds still consume an ack
	// and treat an announcement checkpoint as ordinary authenticated activity.
	NotifyConsumption string   `json:"notify_consumption,omitempty"`
	NotifyAnnounced   []uint64 `json:"notify_announced,omitempty"`

	// App-restart inputs are observed outside the pure fold. One op records the
	// process epoch and the exact eligible roster and declarations at that time.
	RestartEpoch      string           `json:"restart_epoch,omitempty"`
	RestartBaseline   bool             `json:"restart_baseline,omitempty"`
	RestartObservedAt time.Time        `json:"restart_observed_at,omitzero"`
	RestartNotices    []RestartNotice  `json:"restart_notices,omitempty"`
	ColdClaudeSince   time.Time        `json:"cold_claude_since,omitzero"`
	ColdClaudeSeats   []ClaudeColdSeat `json:"cold_claude_seats,omitempty"`
	// The two restart controls alone are mutable by a coordinator. The actor is
	// authenticated through Token live and frozen as AgentID in the ledger.
	SettingKey   string `json:"setting_key,omitempty"`
	SettingValue string `json:"setting_value,omitempty"`

	// RetainUntil records the engine's review-retention decision once, on a
	// response. Nil preserves historical operations' original GC behavior.
	// The engine replaces any ingress value; replay applies the recorded date.
	RetainUntil *time.Time `json:"retain_until,omitempty"`

	// ClaimVerified records that the engine checked a coordinator claim against
	// the daemon's own data directory. An impure input, so the VERDICT is
	// recorded rather than the secret, and replay applies the same decision
	// without reading a file that may since have been consumed (SPEC §2, §4).
	// Blanked on ingress like AgentID: an agent cannot assert it.
	ClaimVerified bool `json:"claim_verified,omitempty"`

	// AdoptAuthorised records that the ENGINE checked the caller may take over
	// an abandoned mailbox: the human proven present at this machine, or an
	// agent the operator promoted. Same rule as ClaimVerified: an impure
	// authorisation decision is made once, at ingress, and the VERDICT is
	// recorded so replay reaches the same answer without re-deciding it. Blanked
	// on ingress like AgentID, so an agent cannot assert it.
	AdoptAuthorised bool `json:"adopt_authorised,omitempty"`
	// New adoption effects only. Absence preserves historical request and contact
	// folds. The writer clears caller-supplied receipts before choosing one.
	AdoptionRecovery    bool   `json:"adoption_recovery,omitempty"`
	PriorAdoptionSerial uint64 `json:"prior_adoption_serial,omitempty"`

	HumanBinding        *HumanBinding `json:"human_binding,omitempty"`
	HumanBindingOffline bool          `json:"-"`

	// HumanMint marks the daemon's own registrations for the operator and
	// its reporting identity.
	//
	// No json name, deliberately: it is neither ledgered nor settable by a
	// caller, so replay sees the ordinary registration it always was.
	HumanMint bool `json:"-"`

	// RecoveryNonces are alternative held credentials from a bridge cache.
	// Ingress only: the writer selects one, clears this list and records the
	// ordinary encrypted Nonce. Replay never makes the selection again.
	RecoveryNonces []string `json:"-"`

	// KeepDescription means the caller OMITTED `description`, so the engine
	// fills the current one in rather than letting the fold assign "".
	//
	// No json name, like HumanMint: an ingress decision, and the op that reaches
	// the ledger carries the resolved text, so replay is unchanged. The fold
	// assigns Description unconditionally and must keep doing so, because an op
	// already on disk that cleared a description meant to clear it.
	KeepDescription bool `json:"-"`

	// BridgeSurfaceEvidence records asynchronous bridge routing evidence,
	// not a model call. Its actor's coordination checkpoint must not advance.
	// Old ops have this false and retain their historical fold unchanged.
	BridgeSurfaceEvidence bool `json:"bridge_surface_evidence,omitempty"`
	BridgeSurfaceTrusted  bool `json:"-"` // admitted only by the local bridge metadata path

	// Actor resolution. Token authenticates (live path); Agent is set by Apply
	// and used on replay (the engine blanks it on ingress: unforgeable).
	Token   string `json:"-"`
	AgentID string `json:"agent_id,omitempty"`

	// register / resume / update
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// ReleaseNames is an additive update effect. The alias projection consumes
	// its regenerated event; the ledger remains the authority for a release.
	ReleaseNames []string `json:"release_names,omitempty"`
	PID          int      `json:"pid,omitempty"`
	// NoProcess says this participant HAS no process, which is different from
	// omitting a pid.
	//
	// An omitted pid means "unchanged", so an agent that reattaches without one
	// keeps whatever it had: that rule protects an agent whose harness does not
	// know its own pid, and it is right. It leaves no way to say that a pid
	// recorded earlier was wrong, and the human at the board is exactly that
	// case. Their agent was registered with the DAEMON's pid, so after a
	// restart the sweep probed a dead process and reported a person as
	// `process_exited`, which is both false and a grim thing to say about
	// somebody who is simply not typing.
	//
	// A person's liveness is silence, not a process table entry.
	NoProcess bool `json:"no_process,omitempty"`
	// Choices enumerates the answers a question will accept, so the answer space
	// is stated by whoever knows it rather than guessed by whoever reads it.
	Choices []string `json:"choices,omitempty"`
	// Grant is the role a request ASKS FOR, so that approving the request IS the
	// grant rather than a note recording that somebody agreed one should happen.
	Grant string `json:"grant,omitempty"`
	// Adopt is the ABANDONED agent a request asks to reclaim, so that approving
	// it moves that mailbox rather than telling somebody they may go and do it.
	Adopt string `json:"adopt,omitempty"`
	// Milestones are the steps a request's sender names for the work, ticked
	// off by the recipient with respond(progress). See core/progress.go.
	Milestones []string `json:"milestones,omitempty"`
	// Milestone is the 1-based step a progress report ticks, or 0 for a note.
	Milestone int `json:"milestone,omitempty"`
	// Track asks for a request to be kept as an MCP task its sender's host
	// can follow (tasks/get) for TaskTTL. See mcp/tasks.go.
	Track bool `json:"track,omitempty"`
	// Deliverable is where finished work landed (a path or a URL), on done.
	Deliverable string `json:"deliverable,omitempty"`
	// A check-in verified a replacement process and recorded PID and ProcStart.
	// Older check-ins omit this and preserve the recorded activation process.
	ProcessRefresh               bool   `json:"process_refresh,omitempty"`
	ProcStart                    int64  `json:"proc_start,omitempty"`
	BridgeCredentialCustody      bool   `json:"bridge_credential_custody,omitempty"`
	ExpectedCredentialGeneration uint64 `json:"expected_credential_generation,omitempty"`
	NewToken                     string `json:"token,omitempty"` // replacement token; encrypted at rest
	Nonce                        string `json:"nonce,omitempty"` // encrypted at rest
	// MintedNonce carries the daemon's generated nonce for a fresh registration.
	// Credential rotation uses the same sealed field for the bridge's staged nonce.
	//
	// SEPARATE FROM Nonce, and that separation is the whole point. `Nonce` means
	// "I am presenting this credential", and the fold reads it as a claim: a
	// non-empty one selects the nonce reattach path and, just as importantly,
	// disqualifies the `session_id` one. Writing a freshly minted secret into
	// that field made every registration look like an agent presenting a
	// credential nobody had ever seen, so context-loss recovery stopped
	// reattaching and forked a sibling instead. Caught by the space e2e, which
	// asks the question directly, after three unit tests of mine that did not.
	//
	// Carried in the op rather than generated in the fold because core is pure:
	// replay has to reach the same nonce, not a fresh random one.
	MintedNonce string `json:"minted_nonce,omitempty"`
	ResumeID    string `json:"resume_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"` // harness session, for hook lookup
	// SessionAlias is another name this same harness session goes by, joined by
	// the daemon at ingress. See Agent.SessionAliases.
	//
	// THE CALLER CAN WRITE IT, and this comment used to say the opposite.
	//
	// "Never sent by a caller" was true of every tool SCHEMA and false of the
	// wire: mcp.go fills this from `_meta.threadId`, which is transport
	// metadata the caller writes, so the value arrives from whoever is calling.
	// The old sentence was sound about tools and silent about _meta, which is
	// why nobody spotted it, and a future change that trusted it would have been
	// trusting the wrong surface. Reported by an agent that read the tree.
	//
	// What makes it safe is not the claim, it is mayClaimSession at ingress: an
	// id already held by a DIFFERENT agent is refused and cleared, unless that
	// agent only inherited it by inference. Nothing here is trusted; it is
	// vetted.
	SessionAlias string `json:"session_alias,omitempty"`
	// RegisteredFrom is the session a REGISTER arrived from, as the transport
	// stated it (`_meta` from the stdio bridge, or the thread id a harness
	// puts there) before the daemon vetted it as an alias. Recorded whether
	// or not the alias is granted: the vetting clears an alias another agent
	// holds, which is exactly the fact the adoption rules need to keep, since
	// an agent minted from a coordinator's own session is that coordinator
	// under another name (Agent.RegisteredFrom). Set at ingress, on register
	// only, and empty for callers that state no session at all.
	RegisteredFrom string     `json:"registered_from,omitempty"`
	Agent          *AgentInfo `json:"agent,omitempty"`  // who is behind the agent (descriptive only)
	Parent         string     `json:"parent,omitempty"` // the agent that spawned this one (§8.2)
	// ParentNonce is the one-time secret the parent issued for this child.
	//
	// Parent alone is a claim anyone can make; this is the proof. A parent that
	// actually spawned a child can hand it a secret: same process, same trust
	// domain, and nobody else has it.
	ParentNonce string `json:"parent_nonce,omitempty"`
	// ReattachParentCreated records the parent incarnation admitted for this
	// registration. Older reattach ops ignored the parent fields.
	ReattachParentCreated uint64    `json:"reattach_parent_created,omitempty"`
	AgentKind             AgentKind `json:"agent_kind,omitempty"`

	// declare / undeclare
	SlotID string   `json:"slot_id,omitempty"`
	Text   string   `json:"text,omitempty"`
	Dirs   []string `json:"dirs,omitempty"`
	Refs   []string `json:"refs,omitempty"` // objective ids: pr:1186, gate:typos …
	// Activity is the ROLE this agent has on the work (implement, review, test).
	// Holds are exclusive host resources it needs (port:8080, lock:.git/index).
	Activity string `json:"activity,omitempty"`
	// Waiting marks a declaration as blocked rather than in
	// progress: on whom or what. See Slot.Waiting.
	Waiting string `json:"waiting,omitempty"`
	// Retired timer input: Admit refuses it; Apply still folds historical ops.
	RecheckSec int      `json:"recheck_sec,omitempty"`
	Holds      []string `json:"holds,omitempty"`

	// send / respond / ack
	To string `json:"to,omitempty"`
	// MergeInto is the agent that SURVIVES a merge_agents; To is the forked
	// row being absorbed into it. A new tag, never a reused one: renaming a
	// json tag is a silent data-loss bug here and reusing one for a second
	// meaning is the same bug with the rename already done.
	MergeInto  string      `json:"merge_into,omitempty"`
	MergeActor *MergeActor `json:"merge_actor,omitempty"`
	// MergeAdoptions is the writer-selected, incarnation-fenced set of pending
	// adoption requests satisfied by this merge. Absent on historical ops.
	MergeAdoptions []uint64      `json:"merge_adoptions,omitempty"`
	Merge          *MergeRequest `json:"merge,omitempty"`
	MsgType        string        `json:"msg_type,omitempty"`
	Body           string        `json:"body,omitempty"` // encrypted at rest
	DeadlineSec    int           `json:"deadline_sec,omitempty"`
	// DeliveryStart is stamped by new-build ingress for agent questions and
	// requests. Historical send ops omit it and keep their send-time deadline.
	DeliveryStart bool   `json:"delivery_start,omitempty"`
	OpID          string `json:"op_id,omitempty"`
	MsgSerial     uint64 `json:"msg_serial,omitempty"`
	// ContactSerial names a daemon-authored contact window, not participant mail.
	ContactSerial uint64 `json:"contact_serial,omitempty"`
	// The writer records the binding and the choice to open an alert
	// (ContactSerial zero) or extend this binding's existing open alert.
	ContactBinding *ContactBinding `json:"contact_binding,omitempty"`
	// ContactOnce selects the binding-scoped fold for a grouped or specialized contact.
	ContactOnce bool `json:"contact_once,omitempty"`
	// A rendered contact-notice prefix on activity_checkpoint. Absent on old
	// checkpoints; old folds ignore it and retain their ordinary activity effect.
	ContactNoticeThroughSerial uint64 `json:"contact_notice_through_serial,omitempty"`
	// The work version the daemon's stall notice describes. Frozen on disk.
	DeclarationSerial uint64 `json:"declaration_serial,omitempty"`
	// StalledWorker identifies the row whose declared work the daemon observed.
	StalledWorker     string `json:"stalled_worker,omitempty"`
	StalledWorkerHost string `json:"stalled_worker_host,omitempty"`
	// Zero keeps historical read_mail's read-all semantics. A bounded inline
	// delivery records only the fully quoted prefix, never a later pointer.
	OutcomeThroughSerial uint64   `json:"outcome_through_serial,omitempty"`
	ReviewReadCutoff     uint64   `json:"review_read_cutoff_serial,omitempty"`
	SupersededBy         uint64   `json:"superseded_by,omitempty"`
	Supersedes           []uint64 `json:"supersedes,omitempty"`
	Disposition          string   `json:"disposition,omitempty"`
	RequestPriority      string   `json:"request_priority,omitempty"`
	// One leg of a coordinator broadcast. Set only by Engine.Broadcast; see
	// Message.Broadcast for what it changes.
	Broadcast              bool         `json:"broadcast,omitempty"`
	QueueDebt              bool         `json:"queue_debt,omitempty"`
	QueuePriority          string       `json:"queue_priority,omitempty"`
	QueueResetPriority     bool         `json:"queue_reset_priority,omitempty"`
	QueueBefore            uint64       `json:"queue_before,omitempty"`
	QueueTail              bool         `json:"queue_tail,omitempty"`
	PermissionActor        string       `json:"permission_actor,omitempty"`
	PermissionActorCreated uint64       `json:"permission_actor_created,omitempty"`
	Attachments            []Attachment `json:"attachments,omitempty"` // send (A2)

	// put_blob (bytes already staged off-thread; op carries the recorded id)
	Blob string `json:"blob,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	// Writer-recorded capacity/eviction decision; nil preserves the legacy fold.
	BlobAdmission *BlobAdmission `json:"blob_admission,omitempty"`
	// Retention is the writer-owned drop policy; nil preserves legacy replay.
	Retention *RetentionInputs `json:"retention_inputs,omitempty"`
	// Fold is writer-owned non-drop policy; nil preserves legacy replay.
	Fold *FoldInputs `json:"fold_inputs,omitempty"`

	// claim / release
	Path string `json:"path,omitempty"`
	Mode string `json:"mode,omitempty"`
	Note string `json:"note,omitempty"`

	// host_renamed: the id this computer used to answer to, and the one it
	// answers to now. See OpHostRenamed.
	HostWas string `json:"host_was,omitempty"`
	HostNow string `json:"host_now,omitempty"`

	// sweep: recorded impure inputs (SPEC §7)
	//
	// GiveUpAnnounce lists announcements whose redelivery budget is spent. The
	// count lives in the engine (it is delivery bookkeeping, not coordination
	// state), so like every other impure sweep input it arrives RECORDED,
	// replay marks exactly the same announcements without counting anything.
	GiveUpAnnounce []uint64 `json:"give_up_announce,omitempty"`
	// PurgeMail says this sweep may take a purged agent's mailbox with it.
	//
	// A FLAG BECAUSE THE FOLD CHANGED. Purging used to delete the agent row and
	// leave its mail, so the next agent to take that name inherited the mailbox.
	// Fixing that changed what an EXISTING op does, and replay applies today's
	// Apply to yesterday's ops: a sweep recorded by v0.0.6 was replayed with the
	// new behaviour, deleted mail the original run had kept, and a later ack
	// that v0.0.6 had accepted then failed with E_NO_MESSAGE, so the daemon
	// refused its own ledger on upgrade.
	//
	// Sweeps written by this version set it; every historical one lacks it and
	// keeps the semantics it was written under. This is the same rule AGENTS.md
	// gives for validation in Apply, applied to changed behaviour: record the
	// decision in the Op so replay makes the decision that was actually made.
	PurgeMail bool `json:"purge_mail,omitempty"`

	// ExpiryCutoff separates the time used to age data from the operation
	// timestamp when UTC has advanced after an untrusted server clock.
	ExpiryCutoff *time.Time `json:"expiry_cutoff,omitempty"`

	// RestoreNonce says this register may put a recovered agent's nonce back.
	//
	// THE SAME HAZARD AS PurgeMail, in the same file, three weeks later. The
	// recovery branch in applyRegister now restores Agent.Nonce, which is
	// right: archival blanks it while keeping the nonce INDEX, so a recovered
	// agent had no durable identity, AgentIdentity returned "", and a declared
	// role could never reconcile onto it again. An admin dormant for a month
	// came back as itself, with its mail and its claims, and permanently
	// without the role dibs.toml grants it.
	//
	// But it is a change to the FOLD, and the fold is retroactive: Apply runs
	// over ops accepted by older code. v0.0.6 did not restore the nonce, so
	// every register op already on disk means something different under the
	// two versions. The divergence is not abstract. A later same-session
	// registration finds the nonce present, skips that row and mints a
	// SIBLING, so one ledger reconstructs two different boards depending on
	// which binary reads it, and `state == fold(ledger)` stops being true
	// across an upgrade.
	//
	// Registrations written by this version set it; every historical one lacks
	// it and keeps the semantics it was written under. Same rule AGENTS.md
	// gives for validation in Apply, applied to changed behaviour: record the
	// decision in the Op so replay makes the decision that was actually made.
	RestoreNonce bool `json:"restore_nonce,omitempty"`

	// SessionGuessed says this op's SessionAlias was INFERRED by the daemon from
	// the working directory, rather than stated by the caller.
	//
	// The two are not equally good and were previously indistinguishable. A
	// caller behind the stdio bridge states the session it is running inside on
	// every call; with nothing stated, the engine falls back to picking an id
	// announced from this cwd recently and assuming the agent registering now is
	// that session. That guess is how a swept row's still-LIVE session id was
	// handed to the next agent in its directory, which then received its wake
	// notifications for hours.
	//
	// Recording which it was lets a first-hand claim take an id back from a
	// guess, without letting anything take one from an agent that stated it.
	// Set at ingress and carried into the ledger, so replay reaches the same
	// board rather than re-deciding with today's children map, which is exactly
	// the hazard PurgeMail and RestoreNonce above were added for.
	SessionGuessed bool `json:"session_guessed,omitempty"`

	// SessionTakenFrom is the agent that held this session id and is losing it,
	// resolved at ingress and recorded so replay strips the same row.
	//
	// A session id names a HARNESS THREAD, and a thread has one occupant. The
	// register path refused any id another agent held unless that agent was
	// closed or archived, so a DORMANT holder blocked the live session behind it
	// forever: the rightful session was told "already held by <agent>" and
	// pointed at register-with-your-nonce, which is a call only that other agent
	// can make. Measured on this project's own board, where every hook from a
	// working session resolved to nobody for days because one dormant row held
	// its id and nothing could take it back.
	//
	// Dormant is not "still using it". An agent that has stopped answering is
	// not the live thread presenting that id, and nothing about mail moves with
	// this: the old row keeps its mailbox and its history, and only where WAKES
	// are delivered changes. An ACTIVE holder still wins, because two live
	// agents claiming one thread is a real conflict rather than stale state.
	SessionTakenFrom string `json:"session_taken_from,omitempty"`
	// SessionAliasTakenFrom is the row the ALIAS was taken from, when a
	// register takes two bindings at once. SessionTakenFrom carried both,
	// and one field holds one row: a register minting a sibling with an
	// active agent's token, stating a primary held by a dormant row, recorded
	// the dormant row and left the active one's alias standing on replay,
	// while the live fold had dropped it on a token that is not ledgered
	// (json:"-"). Two active holders of one thread after a restart, and a
	// state that was not the fold of its ledger. Found by the pre-release
	// review, round forty-nine.
	SessionAliasTakenFrom string `json:"session_alias_taken_from,omitempty"`

	// ReleaseSession drops the CALLER's own session bindings, primary and
	// aliases, so the session they belong to can claim them back.
	//
	// The repair for a binding that is already wrong. Recording whether a
	// binding was stated or guessed stops NEW ones going astray and does nothing
	// for the ones on disk: a binding written before that field existed decodes
	// as stated, deliberately, because reading old ones as guesses would make
	// every agent on an upgraded board reclaimable by whoever states its id
	// first. So the rightful session is refused its own id with E_SESSION_TAKEN
	// and there is otherwise no way out. Measured here, where one agent held
	// another's session id across a daemon restart and the owner could not take
	// it back.
	//
	// Only ever the caller's OWN, which is what makes it safe without a role: an
	// agent giving up its own bindings can strand nothing but itself, and it is
	// the one participant that can always tell whether an id is really its
	// session.
	ReleaseSession bool `json:"release_session,omitempty"`
	// CloseSessionRoute converts a generated nonce into a required recovery
	// credential. Its writer records a reader fence before the first closure.
	CloseSessionRoute bool `json:"close_session_route,omitempty"`
	// RecordSeatHold is set by the live writer, never inferred on replay.
	RecordSeatHold bool `json:"record_seat_hold,omitempty"`

	// V7Semantics says this op was written by a build that applies v0.0.7's
	// mailbox and prune repairs, and may therefore have them applied on replay.
	//
	// THE SAME HAZARD AS PurgeMail AND RestoreNonce, arrived at twice more. Two
	// fixes changed what an EXISTING op does: register began raising a new
	// agent's watermark past mail left by a vanished predecessor, and prune
	// stopped closing an already-closed agent or advancing the serial for a
	// no-op. Both are right for ops written from now on and both rewrite
	// history: replay of a v0.0.6 ledger reconstructs a different inbox, and
	// silently drops an `agent.closed` the original fold really did emit,
	// routing a deliberate semantic change through the serial-gap path that
	// exists for corruption.
	//
	// Recording it means old ops keep exactly the semantics they were written
	// under, which is the only version of this that lets a daemon replay its own
	// history. One flag rather than two because both repairs arrived in the same
	// version and a build either has them or does not; splitting it would freeze
	// two names for one fact. Found by the pre-release review, twice.
	V7Semantics bool `json:"v7_semantics,omitempty"`
	// KeepArchivedNonce says this sweep may leave an archived agent's nonce in
	// place instead of blanking it alongside its token.
	//
	// THE SAME HAZARD AS PurgeMail, RestoreNonce AND V7Semantics, and a separate
	// flag rather than a fifth use of the last one, because V7Semantics is
	// already TRUE on every op this board has written since v0.0.7. Reusing it
	// would apply a v0.0.8 decision to ops recorded months ago, which is the
	// retroactive bug the flag exists to prevent, arrived at through the
	// prevention. That mistake has already been made here once.
	//
	// WHY THE BLANKING WAS WRONG. Archiving clears Token and Nonce together, but
	// they are not the same kind of thing. The token is one activation's
	// credential and must not outlive it. The nonce is the DURABLE one: it is
	// the thing an agent is told to keep because it is what survives a restart,
	// and s.Nonces, the index resume and register actually look in, is kept
	// until ArchiveRetention regardless. So the credential lived in one place
	// and was destroyed in another, and only one of them was on the recovery
	// path. Three P1s in the v0.0.7 cycle came out of that gap, all of them
	// privileged rows that the engine then refused to recover because the row it
	// was recovering had no nonce to check.
	//
	// Only the nonce. A sweep still clears the token, which is what makes the
	// next call return E_BAD_TOKEN and say how to come back.
	KeepArchivedNonce bool `json:"keep_archived_nonce,omitempty"`
	// KeepOwed says this sweep keeps an approved request its recipient still
	// owes (Message.Owed) instead of deleting it with the consumed mail.
	// Responding marks a message consumed, so an approved request was gone
	// fifteen minutes after approval, and respond(serial, "done") then found
	// nothing: reported by k7-dev, whose worker got E_NO_MESSAGE closing two
	// it had approved. A flag on the op for the reason KeepArchivedNonce is
	// one: it changes what an ALREADY LEDGERED kind does, so a sweep recorded
	// before it existed decodes false and deletes exactly what it deleted.
	KeepOwed bool `json:"keep_owed,omitempty"`
	// BlobMaxAge is the attachment age bound this sweep clears at, stamped
	// by the engine from the board's limits. On the op, not read from
	// State.Limits, for the reason KeepOwed is: it changes what an ALREADY
	// LEDGERED kind does. Read from the limits, a sweep ledgered before the
	// bound existed dropped a referenced attachment on replay, a later send
	// that had attached it again was refused, and the daemon would not boot
	// on its own ledger. Zero, as every older sweep decodes, clears nothing
	// by age.
	BlobMaxAge time.Duration `json:"blob_max_age,omitempty"`
	// TakeIdentity says a same-nonce register of a LIVE agent may apply the
	// identity it carries, and count a differing one as a change.
	//
	// The live resume path was written as a lost-response retry and decided
	// "did anything change" from sessions, pid and nonce alone. An identity
	// that differed in every field was not a reason, so it was dropped and the
	// caller told `resumed: true`: issue #78, for cwd. When the identity grew a
	// SERVER-DERIVED field, host_id, that path became the only way an agent
	// already on the board could get one, and it was the path that threw it
	// away.
	//
	// THE SAME HAZARD AS THE FLAGS ABOVE, on the half that was already
	// ledgered. A same-nonce register whose session or pid moved was a change,
	// was written to disk, and dropped its identity while being written.
	// Applying that identity on replay would rebuild a cwd, and so a checkout
	// root, and so every claim's portable name, that the daemon never held
	// live: state != fold(ledger) on the exact field the claim rule reads.
	// An op without this flag keeps the semantics it was written under.
	//
	// The other half, an identical retry that used to short-circuit, needs no
	// gate: it returned nil events, was never ledgered, and has no past.
	TakeIdentity bool `json:"take_identity,omitempty"`
	// RoleByHuman marks a grant_role a person made through the admin API.
	// Transient, never on the wire: the engine remembers the agent for the
	// rest of its run and declines the startup reconciler's regrant, on the
	// same loop that applies both, so no interleaving between the decision
	// and the record exists. See Engine.GrantRoleByHuman.
	RoleByHuman bool `json:"-"`
	// BindIfUnbound makes a bind_session a no-op when the row already has a
	// session. The ambient repair used to ask "unbound?" in one trip through
	// the loop and bind in another, and a check_in between them bound the
	// real session, which the repair then overwrote and ledgered. The fold
	// decides both at once. Found by the pre-release review, round
	// twenty-one.
	BindIfUnbound bool     `json:"bind_if_unbound,omitempty"`
	DeadAgents    []string `json:"dead_agents,omitempty"`
	StaleAgents   []string `json:"stale_agents,omitempty"`
	AlivePIDs     []int    `json:"alive_pids,omitempty"`

	// mark_delivered: ledgered pending→delivered receipts
	MsgSerials []uint64 `json:"msg_serials,omitempty"`

	// Spaces (SPEC-CHANNELS.md). "Space" is the Go name; the wire name is
	// "agent", which is the vocabulary the protocol and the spec both use.
	Space     string `json:"space,omitempty"`
	Exclusive bool   `json:"exclusive,omitempty"`

	// Recorded scoring inputs: the replay contract (SPEC-CHANNELS.md §4.3).
	//
	// These are IMPURE and therefore travel in the op, exactly as the sweep's
	// PID verdicts do. Apply must treat them as fact: it may not invoke a
	// scorer, read the filesystem, or recompute any of them. Recomputing a
	// similarity score during replay yields a different number against a
	// reindexed repository, which would reconstruct different membership and
	// make the hash chain meaningless.
	Score         float64  `json:"score,omitempty"`
	Threshold     float64  `json:"threshold,omitempty"`
	ScorerID      string   `json:"scorer_id,omitempty"`
	ScorerVersion string   `json:"scorer_version,omitempty"`
	Evidence      []string `json:"evidence,omitempty"`
	Auto          bool     `json:"auto,omitempty"`

	// Predicted is the recorded file footprint of the declaring work: what a
	// scorer said this agent will touch. Recorded for the same reason the score
	// is: it decides agent membership, and recomputing it on replay reconstructs
	// a different fleet.
	Predicted []PredFile `json:"predicted,omitempty"`
	// Index is the fingerprint of the history Predicted was scored in, and
	// Footprints carries the same declaration scored in every other index of
	// the same project. Recorded for the reason Predicted is: replay must
	// reconstruct the same comparisons without a repository present. Both are
	// new fields BESIDE Predicted rather than a change to it, because that tag
	// is frozen on the wire and every ledger written before this carries it.
	// Issue #39.
	Index      string      `json:"index,omitempty"`
	Footprints []Footprint `json:"footprints,omitempty"`
	// IndexSupplied records that the index Predicted came from was SHIPPED by
	// an agent rather than mined by the daemon: provenance the fold keeps
	// with the footprint, because the engine's index cache forgets a shipped
	// index when it is replaced or evicted and the declarations scored in it
	// outlive that. A supplied index decides no membership (SECURITY.md), on
	// either side of a comparison, and the check has to hold after the
	// cache no longer knows the fingerprint. Frozen tag. Round fourteen of
	// the pre-release review.
	IndexSupplied bool `json:"index_supplied,omitempty"`
}

// finish assigns the op's serial and stamps events.
func (s *State) finish(evs *[]Event, now time.Time) uint64 {
	s.Serial++
	s.mailIdx = nil // sorted idle view only; recipient membership survives
	for i := range *evs {
		(*evs)[i].Serial = s.Serial
		(*evs)[i].Sub = i
		(*evs)[i].TS = now
	}
	return s.Serial
}
