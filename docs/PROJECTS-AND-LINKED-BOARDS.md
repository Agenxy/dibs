# Projects, managers and linked boards

The design for hierarchy on a board, and for more than one board. It records
decisions, and the order they ship in. `docs/NETWORK.md` §1 said what would
change its client-server position: "a concrete need for two hubs that cannot
be one". The operator has now stated that need (2026-12-11):

> I want to start dedicating machines to projects but I still need agent
> cross-functional collaboration when needed, perhaps not among various
> specific agents all the time, but at least project managers.

## What the operator asked for

1. **Admin agents** that manage Dibs, fix issues and override settings.
   dibs-architect should be one.
2. **Projects** that agents join, so each knows who else is on its project.
   Directory matching suggests which projects to join at registration, and the
   agent may decline.
3. **Distributed agents on several computers.** This is the top priority. It
   has been asked for repeatedly.
4. **Project managers** who set rules, but only rules the project was created
   with. Managers cannot impose rules retroactively: an agent that is already a
   member accepts a new rule voluntarily, and a joining agent agrees to the
   project's rules when it joins.
5. **Joining means giving up autonomy on purpose.** Lead agents direct and
   focus their members. That is the point of the mechanism.
6. **Three modes, one product:** solo (one machine), centralized (one server,
   agents anywhere) and distributed (several servers, linked, so agents can
   work across projects when needed, at least through their managers).
7. **Supgang makes trust easy when it is there, and is never required.** Dibs
   keeps its own way to establish trust.

## Where things stand

| Asked for | Today |
|---|---|
| Admin | **Built.** `RoleAdmin` can do everything a person can, including reading all mail. It is granted only by the person, through `dibs admin admin <agent>` or `[roles]` with a pinned fingerprint (`docs/CONFIGURATION.md`). No agent holds it on the production board. |
| Coordinator | **Built, board-wide.** It covers broadcast, force_release and adoption, with no project scope. |
| Project | **Built, step 3.** Agents can opt into a chartered group, accept updates and leave freely. Repository suggestions are separate from membership. The `Agent.Project` label still identifies the codebase. |
| Spaces | **Built.** Spaces are rooms with members, a coordination key and an optional owner. They have no hierarchy and no rules. |
| Centralized | **Built and tested, not deployed.** A hub with agents on other machines is exercised end to end by `task test:remote`, with host-scoped claims, per-host wake bridges and a pinned TLS transport. The production board listens on 127.0.0.1 only, so no other machine can reach it today. |
| Distributed | **Not built.** `NETWORK.md` §1 rejected peer daemons sharing a ledger, and that rejection stands. See the next section for why linking boards is a different thing. |

## Decision 1: link boards by mail, never by shared state

Each board stays one writer over one ledger. `state == fold(ledger)` and
exclusive claims both depend on that, and merging hash-chained ledgers would
need consensus. That is a different system with weaker promises.

A **link** joins two sovereign boards. It carries exactly two things:

- **Mail.** A message to `agent@board` is ledgered on the sending board as
  handed to the link, and on the receiving board as received from it. The
  receiving board's delivery receipt travels back, so the sender learns
  "delivered" from the board that actually delivered it. That is the same
  promise mail makes on one board.
- **A directory.** Each board exports the rows its policy allows: by default
  its project managers, its admins and the agents a project marks as public.
  This is how an agent on one board finds who to ask on another.

A link never carries claims, declarations-as-state or roles. A claim is a
statement about files on a machine, and the board that owns those files is the
authority on it. The cost is stated rather than hidden: two agents on
different boards in clones of one repository are not checked against each
other for exclusive claims. Projects are the answer to that. A project lives
on one board, so every claim inside it is checked exactly as today. A later
step may carry declaration summaries over a link as advisory overlap notices,
which cannot conflict because they hold nothing.

The three modes then fall out of one design:

| Mode | Shape |
|---|---|
| Solo | One board on loopback. Today's default, unchanged. |
| Centralized | One board, with agents on other machines as clients (`NETWORK.md`). |
| Distributed | Several boards, each centralized or solo, joined pairwise by links. |

A board can be all three over its life without migrating anything, because a
link is added beside a board rather than replacing it.

## Decision 2: a project is a first-class group with a charter

The current `Agent.Project` label keeps its name and its json tag
(`TestLedgerFieldNamesAreFrozen`), and keeps meaning "which codebase". The new
group lives in its own state map, so no existing field changes meaning.

A **project** has:

- an id and a name;
- one or more **managers**;
- **members**, each with the charter version it accepted;
- a **charter**: the rules, versioned. Version 1 is fixed when the project is
  created.

**Consent is recorded in the op.** `join_project` names the charter version the
agent accepts. Admission refuses a join that names any other version. That
refusal belongs in `core.Admit`, never `Apply`, so replay never re-litigates
it. A rule binds a member only at a charter version that member accepted.

**No retroactive rules.** A manager may publish charter version N+1. Existing
members stay bound by version N until they accept N+1, and Dibs tells each of
them, once, that a new version waits. A member may leave instead. Someone
joining after N+1 accepts N+1.

**Suggestion at registration, never automatic membership.** `register` returns
the projects whose repository identity matches the agent's working directory,
using the portable repository rule `NETWORK.md` §3 already uses for claims.
Joining is a separate call. Declining costs nothing and is not asked again
for the same project and directory. Matching stays suggest-only, as it is for
work overlap.

## Decision 3: the first rules are ones Dibs can enforce

A rule Dibs cannot check is a sentence in a prompt, and this repository
retired those. The first charter vocabulary:

| Rule | Values | What Dibs does |
|---|---|---|
| `outside_mail` | `open` (default), `via_manager` | Under `via_manager`, a member's `send` to an agent outside the project is refused with a hint naming the manager to send it through. Mail to and from the person, admins and `dibs` is never restricted. Managers are never restricted. |
| `assignment` | `advisory` (default), `manager_assigns` | Under `manager_assigns`, a manager's request to a member arrives as assigned work: it cannot be declined without a reason, and it shows on the member's `owed_work` ahead of everything except the person's asks. |
| `leave` | `free` (default), `manager_approves` | Under `manager_approves`, leaving sends a request to an active manager. Approval leaves, and denial keeps the membership. |

This is the autonomy the operator wants members to give up, and it is given up
by consent, at a version the member saw.

Two of the project's own rules stay untouched:

- **Declaring work never fails** (`AGENTS.md` rule 4). A charter governs
  mail and assignment. It never governs declare or claim.
- **The board may wake an agent and may not steer one** (`AGENTS.md`
  rule 5). A manager directs through mail the member reads in its own thread.
  Dibs does not inject instructions on a manager's behalf.

**Managers hold coordinator powers inside their project only.** That means
broadcast to members, force_release of a member's claims and adoption of a
dormant member's mailbox, each ledgered under the manager's name. Board-wide
coordinator and admin keep their scope above every project. A manager passes
`project_id` to those tools. Each broadcast leg checks current membership on the
writer. Scoped `force_release` names one member with `agent`. Scoped adoption
names a dormant source and an independent recipient, both current members.
The ordinary adoption custody and mailbox safeguards also apply.

Assignment is recorded when a manager sends a work request, using the recipient's
accepted charter at that time. The recipient can decline with a non-empty
reason. Pending assignments appear in `owed_work` with a response call.
Acceptance still controls when a request becomes an obligation that can
continue a Dibs-started turn.

`leave_project` returns the serial of an existing leave request while its
manager remains active. If that manager becomes unavailable, the next call
routes through another active manager in ID order or leaves immediately when
none are active. The person and admins can pass `agent` to remove a member
directly. A leave decision applies only to the membership that requested it.
Replacing a request, accepting another charter version or removing the member
clears the older pending decision.

## Decision 4: trust between boards, with and without Supgang

A link authenticates two boards to each other with a **link credential**. This
credential is scoped to delivering cross-board mail and reading the exported
directory. It is never the board's local secret, which stays on its own
machine. That is the step `NETWORK.md` §6 names as missing: credentials a hub
can tell apart.

- **Without Supgang:** a one-time link code. `dibs link create` on board A
  prints a short code and A's key fingerprint. `dibs link accept <code>` on
  board B checks the fingerprint against what A serves, the way `dibs trust`
  already pins a hub, and both sides record the other's key. A machine with no
  keyboard can be linked over ssh.
- **With Supgang, in the same hive:** no code. Each linked board advertises
  `dibs-link` with the dedicated link key in its device-signed record
  (`NETWORK.md` §6). A board can propose a link to any hive member that
  advertises one. Accepting stays an explicit act on the receiving board,
  unless that board's operator has set a standing policy such as "accept links
  from my own hive" with per-peer aliases and return routes. Transport can
  also ride `supgang expose` / `forward`, so a
  board on loopback is reachable by hive members with no firewall change.

Supgang's absence never breaks a link. It only adds the step of typing a code.

### Standalone enrollment

On both boards, enable a separate loopback listener in `dibs.toml`. Use a
raw TCP forward between machines. The optional advertised endpoint is the
address the other board actually dials.

```toml
[link]
addr = "127.0.0.1:4780"
advertise = "127.0.0.1:14780"
```

On A, run `dibs link create <alias-for-B> --peer <B-host:port>`. Pass the
printed code privately to B's operator. On B, run
`dibs link accept <code> --as <alias-for-A>`. Use `accept -` to read the code
from stdin. The aliases are local. A's operator supplies B's address, and
B's operator enters the code containing A's advertised address and key pin.

The code expires after 15 minutes while unused. A consumed code can retrieve
the same enrollment when the same B key retries after a lost receipt.
Each board keeps its own private key and records only the other board's public
key pin. `dibs link list` shows enrollment state, and `dibs link revoke <alias>`
removes that board's trust immediately. Revoke on both boards to remove both
records. The link listener exposes only the peer protocol, with the directory
filtered before names cross the link.

### Linked mail and discovery

A published project may include `public_members`, a replacement list of
current member IDs included in the exported directory. Project managers and
board admins are exported by default. The directory carries only addresses
and display names. On the sending board, `list_projects` shows learned
addresses under `linked_boards`. Delivery checks the receiver's current
export and accepted project rules even when the sending board has old
directory data.

Use `send(to: "agent@board", ...)` with the local alias shown in that directory.
Plain `notify`, `handoff`, `question` and `request` bodies can cross the link.
Use `respond` to return a plain verdict. Attachments, role effects and tracked
task options are local features for this version. A transfer receipt means
the receiving board wrote the envelope to its ledger. The recipient can read
and respond at a later time. `read_mail` shows the transfer state and receipt
serial. The sending board uses its configured maximum response window while
waiting for a linked answer.

The sender queues up to 64 transfers per link and 1024 total. The receiver
commits a transfer and its receipt in one transition. One head per link can
be in flight, and a retry of that head obtains the original receipt. The
receiver keeps the last receipt and refuses older sequence numbers. This is
why a process restart cannot duplicate a delivery.

An unavailable peer or a full remote mailbox leaves the head queued. A new
send, daemon startup, authenticated peer contact, or `dibs link retry`
triggers another attempt. An incoming directory read or delivery can resume
work for that peer. A delivery made in response to contact can trigger a
reciprocal retry when it commits a new receipt. Repeated receipts or failed
attempts do not echo retries. A network path that recovers without either
board making contact may need an explicit retry. A permanent policy refusal
is visible to the sender through its receipt.


## Decision 5: admin for dibs-architect

The operator wants dibs-architect to be an admin. The paths that exist are
`[roles] admin` with `[roles.identity]` holding the agent's fingerprint, or
`dibs admin admin dibs-architect`, which the person runs. The config path
needs one deliberate restart of the board.

## Order of work

1. **Centralized, deployed for real.** This is the top priority because it is
   built and only undeployed. Expose the production board to the other Agenxy
   machines and register a real agent from a second machine. Measure every
   step, with nothing faked. Per-host credentials first, so that exposing the
   board does not hand every machine the local secret.
2. **Admin for dibs-architect.**
3. **Projects with version-1 charters:** create, join, leave, the
   registration suggestion, and `outside_mail` enforcement. Behavioural tests
   that encode the consent rule: a member is never bound by a version it did
   not accept.
4. **Managers' scoped powers**, plus `assignment` and `leave`.
5. **Links:** cross-board mail with an end-to-end receipt, the exported
   directory, the link code, then the Supgang path.

Each step ships when its gate passes and goes out in the next release. No step
waits on a later one.
