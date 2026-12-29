# Security model

What Dibs protects, what it does not, and why.

This document exists because the honest answer is narrower than the feature list
implies, and a coordination tool that overstates its isolation is worse than one
that states its limits plainly.

## The trust boundary is the OS user, not the agent

Dibs has **one** coordination credential: `<dir>/local.secret`, mode `0600`.
Every agent must hold it to call `/mcp` at all. That means:

- **Protected on upgraded local clients:** other OS users cannot impersonate
  the local server to receive its secret: macOS/Linux clients use the private
  profile's Unix socket and verify the connected peer's UID before sending
  headers, bodies or file tickets. Remote coordination requires verified HTTPS.
- **Not protected:** agents you have already configured for Dibs. They share
  one credential, so the daemon cannot cryptographically tell one from another.

An agent that holds the secret is inside the boundary. Dibs raises the cost of
one agent interfering with another, and reports honestly when it cannot prevent
it, but a malicious agent in your own fleet is not an attacker Dibs can lock
out, because you gave it the key.

**Processes running as the person's OS account are trusted as that person's
device.** This includes agents on the board's own machine today: the daemon's
files and credentials belong to that account, so file permissions do not
isolate them from another process under the same account. The API gates below
constrain callers with only the stated credentials; they are not protection
against a process that can read or modify the board's private files. A joined
host uses the same device-trust boundary, not a new per-process isolation
promise. Privilege separation is future hardening, not a current guarantee.

| Ring or route | Protection and limit |
|---|---|
| Another OS user, upgraded macOS/Linux local client | The directory is owned by the current user with mode `0700`; the socket is owned by that user with mode `0600`. Filesystem checks and the connected peer's kernel UID authenticate the server before any HTTP bytes. The local secret remains required by the daemon, followed by agent tokens for mailbox operations. Missing, stale or unsafe IPC never falls back to TCP. |
| Remote coordination client | Explicit verified HTTPS, with the board's CA/pin or a normal trusted certificate. An SSH forward must carry HTTPS all the way to the board; a plaintext loopback port is not server authentication. |
| Same-UID process | Outside the isolation promise: it can read the local secret, tokens and ledger key, or serve a socket as that UID. IPC does not isolate one agent from a malicious peer under the same OS account. |
| Browser visiting a squatted TCP board | IPC does not authenticate that browser's plaintext TCP server. The browser retains its existing session/page-key and human-unlock model. Do not interpret a TCP listener or a displayed login page as server identity. |
| Old bridge image or raw-HTTP config | The repair is not retroactive. An idle bridge can serve a request using the old image before re-exec, and buffered input extends that window: a measured batch of 20 requests all used the old image after replacement and sent the freshly rotated secret. Background streams reconnect independently, so there is no finite time or one-request guarantee. No insecure TCP grace is added. Refresh bridges through their harness and compare every expected client with `dibs doctor` before shared-host rollout. An absent dormant bridge is unknown, not qualified. |
| Windows | Unix ownership/mode semantics are not claimed. Upgraded local plaintext credential requests fail closed with a verified-HTTPS hint; native named-pipe IPC is not implemented or runtime-qualified. Windows remains a build/pure-package target. |
| Existing invitation-only plaintext forward | The laptop-to-Solis labs-broker `[public] forward = "http://127.0.0.1:4778"` over `ssh -R` remains supported, with a startup/client/doctor migration warning. Another OS user squatting the forwarded port can receive the invited agent's bearer token. It never carries the local coordination secret and gains no IPC protection from this repair. Migrate the invitation endpoint to verified HTTPS and carry TLS through SSH, with the issuer's CA trusted on the client. |

`dibs doctor` lists each currently connected client's actual transport. Bridge
PID/start and user-agent labels are client reports, not additional identity
proof. The inventory is derived from live connections, not the ledger, and
does not certify a disconnected or dormant bridge. Installed acceptance means
the owner has refreshed and accounted for every expected bridge before a
shared Linux deployment; source tests and an installation alone do not prove it.

Before replacing or restarting a daemon, run the staged candidate's
`doctor --ipc-preflight --json` with that machine's selected directory. It reads
metadata and protected configuration without local-secret/private-key bytes or
network access and reports mode/ownership/ACL
problems in advance. Serving startup can tighten a verified owned directory
with no group/other write access to `0700` through its open handle, recording a
warning and a timestamped derived doctor notice. It does not repair writable,
foreign-owned, symlinked or credential-exposed state, and never deletes ACLs.
macOS ACL grants, including inherited ones, are checked independently of mode
bits; unknown grant identity refuses with an operator review hint. The
[creation audit and rollout steps](docs/CONFIGURATION.md#before-the-ipc-cutover)
cover historical installs and existing K7 volumes as well as fresh native roots.

**If you run agents you do not trust, do not point them at the same daemon.**
Run a second `dibd` with its own data directory (`-allow-parallel`); they share
no coordination state: separate ledgers, separate mailboxes, separate boards.

They do share the SCREEN, and that is not a quibble, because the screen is where
the presence check happens. This said "they share nothing", which is true of
everything Dibs stores and false of the one channel that asks a human to
authorise something. Two daemons each serialise their own presence prompts and
neither knows about the other's, so the guarantee below holds per daemon and
not across them: see "Only one prompt waits at a time per daemon". If you are
running parallel daemons for this reason, the four-letter code is the control
you are relying on, not the serialisation.

## What holds inside that boundary

These are enforced, not advisory:

Joined GUI host bridges also act as human-notice clients under their existing
verified-HTTPS host issuance. Automatic device keys are separate `0600` P-256
keys, not biometric presence proofs. Sessions and one-time signed approvals
are bound to that host generation; every request requires its current host
credential. Revocation cancels streams. The local coordination secret or an
agent token alone cannot enroll or use this route; a same-user process holding
both the device key and host credential is inside its trusted-device boundary.
That process is trusted as the person's joined device and can answer as it,
including signed grant approvals. Mode `0600` excludes other accounts, not
processes sharing the owner's account. The signature proves device-credential
possession, not a native click, app identity or biometric presence; the normal
presenter supplies the deliberate-click workflow. Moving the hub off that
host does not grant its agents access to the hub's private files, but does not
isolate those agents from their own host's human-notice credentials either.
Legacy biometric relay keys remain in a separate store, so older daemons do not
interpret automatic keys as legacy human authority. See NETWORK §8 for the
deliberate one-click desktop policy; browser/panel login rules are unchanged.

| Surface | Rule |
|---|---|
| Mail and acting (`/api/messages`, `/api/admin/*`, `/api/act/*`, `/api/me`) | Either a board session **and** the page key, or, for the CLI, the local secret **and** the admin password in headers. Never the local secret alone, which is what every agent holds: both combinations require something an agent cannot produce. This row named only the first for a while, which understated nothing but described the boundary incompletely, and a security document that lists one of two accepted credentials is telling you less than it appears to. `/api/admin/` is gated by prefix, so a route added later is closed by default rather than open until somebody remembers |
| Board document and stream (`/`, `/events`) | The session cookie alone, because `EventSource` cannot send a header. **These two carry board state and no mail**, which is the entire reason they are separated from the row above. This table used to put them under "needs the admin password", which was wrong twice over: a cookie is sufficient here, and the session behind it is minted by Touch ID on a Mac where no admin password exists |
| Acting as the human (`/api/act/*`, `/api/me`) | Same, an agent with the secret cannot post, announce or send as the operator |
| Agent tokens | Rotated, and the previous one revoked, on register, reattach and resume. Compared in constant time, never on the board. An agent woken from `stale` or `dormant` by its own token keeps that token: it re-arms the awareness gate, not the credential |
| Blob access | Owner or recipient of a live message only; a stranger cannot learn a blob exists |
| Admin role | Granted only on the human's admin path. A role declared in `[roles]` names a string, and a name is free to take, so the declaration alone grants nothing: `[roles.identity]` must carry that agent's fingerprint, and without one the grant is refused forever rather than handed to whoever registers first. **Withdrawing it is the config**: a role this mechanism granted, and can prove it granted through `roles.pinned`, is demoted when the config stops authorising that fingerprint. A role a person granted by hand has no pin and is not touched; `dibs admin member <agent>` is the tool for that one. This row used to describe the superseded model, where the first registrant was pinned; that let an agent which had read `dibs.toml`, or guessed a likely line, win a two-minute race for the god view |
| Coordinator role | The admin path, and two others, both deliberate. What the role can reach is bounded by audit rather than by proof in one place: a coordinator may move an abandoned mailbox onto a third party and not onto itself, and "third party" is decided from evidence the transport stamped (where the target was registered from, which sessions it holds). A coordinator that speaks the raw API with the local secret can register a puppet with an invented session and move a mailbox onto it, and no rule the daemon can apply tells that puppet from a stranger, because nothing about a session is proven. Every adoption is ledgered under the coordinator's name with the target's provenance, so it is visible after the fact, and the role is granted by a person on that understanding. A human may approve a `request` carrying `grant: "coordinator"`, which is the human deciding through the ordinary response path rather than a bypass of it. And on a board with NO coordinator, an agent that can read `coordinator.claim` in the data directory may take the role once: that is how a fleet with nobody at the keyboard gets one at all. The claim is single-use, is refused once any coordinator exists, and is not minted when the config has actually DECIDED who coordinates, which means a declared name with a matching `[roles.identity]` fingerprint. A bare name decides nothing, because it can never be granted, and suppressing the claim on one left a board with no coordinator and no way to get one. This row used to say "only on the human's admin path", which was false in a security document, and the direction of the error was the wrong one |
| Lineage (`parent`) | Grants nothing unless the parent vouched with a one-time nonce |
| Host bridge (`dibs://wake` stream, `POST /api/wake-result`, `POST /api/wake-owed`, `GET /api/hosts`) | Opened with the board's secret, the same credential as every other call. A bridge states which machine it is and which harnesses its own `[wake.exec]` table can start; the hub hands it wakes for agents on that machine and takes its report as the exit status. What it receives is the fixed wake sentence, the agent id, the sender's id, the mail type and the harness thread id: never a body. A bridge can state a host it is not on, which is exactly as strong as the shared secret already makes any bridge (docs/NETWORK.md §2, §6): what that buys is receiving that host's wake requests and reporting on them, not reading anyone's mail or running anything on the hub. The hub never runs a command for a remote agent and never learns the remote argv. `/api/wake-owed` uses that same secret and reports only whether the original pending wake for the stated bridge host still qualifies, fencing the recipient incarnation/session and original items. It consumes nothing and confirms no delivery. Unauthenticated, foreign-host and unknown-request calls get the identical generic refusal, never a mailbox-state answer. A secret holder can still assert another host, within the shared-secret boundary above |
| Agent-supplied index (`POST /api/index`) | Accepted only with the token of an agent registered INSIDE the tree the payload names, and only for a tree the daemon has itself found unreadable; an agent whose repository the daemon resolved may name that repository and not a parent of it. The index scores the agents inside that tree and nothing else: an agent whose repository root is another repository is never scored by it, even beneath the shipped root, and it is never a peer of another project, because its identity fields are the shipper's word. What it can shape is the suggestions of agents in the same unreadable tree, which is the tree the shipper already has read access to. Scores declarations and nothing else: it decides no claim, no role, no membership, and its scores are suggestions only, whatever `join_threshold` and `auto_join` say for trees the daemon indexed itself (they used to pass through, so an agent's own index data could join other agents into a space; found by the pre-release review). File paths and commit subjects, never contents, bounded in count and bytes |
| Acting as the human from the panel (`human_unlock`) | Needs a fingerprint. The panel renders in the human's UI but speaks over the agent's connection with the agent's credential, so the transport cannot tell "the human clicked Broadcast" from "an agent called the tool". The proof has to come from outside the transport, and an agent confined to that transport cannot produce a fingerprint, see the bound below |

**A presence check proves a person is here. It does not prove they asked.**
Stated plainly because two paths were built as though it did. Any caller holding
the local secret can RAISE the prompt: `human_unlock` over MCP, and
`POST /bootstrap` over HTTP. If the operator approves, the credential goes back
to whoever asked. Nothing in the transport binds the fingerprint to the
requester, and on 0.0.6 both were reachable by an ordinary agent, one of them
with a sentence the caller wrote itself.

What holds the line now is the sentence on the sheet, so it is written by the
daemon rather than by the caller: `human_unlock` names the requesting agent,
which it can resolve from the authenticated token. That NAME is still the
agent's own, chosen at register, so it is flattened to one line of printable
characters and quoted before it reaches the prompt: a newline, a bidirectional
override or a stray quote in a display name would otherwise let an agent
rewrite what a person reads at the moment they decide. What an agent can still
do is pick a misleading name, which is the same thing it can do everywhere else
on the board and is visible as a name. `/bootstrap` says the
credential goes to whoever just asked and to decline anything the operator did
not start. That makes an unexpected prompt refusable, which is a real property
and a weaker one than binding. **If a prompt appears that you did not cause,
decline it, and treat it as a report worth making.**

**Only one prompt waits at a time per daemon, and the sheet names a code.** A
refusable prompt is no defence while two are outstanding, so `/bootstrap`
serialises: a second presence check while one is waiting is refused with 409
rather than queued.

**Per daemon, and this used to say it without the qualifier.** The lock is a
mutex inside one `dibd`, and `dibd -allow-parallel` is a supported way to run
several on one Mac, each with its own. So two boards can have a presence check
outstanding at the same time, and the serialisation above does not reach
between them. Whether both sheets can actually be on screen at once depends on
how macOS schedules LocalAuthentication from two signed helpers, which has not
been measured here; the honest statement is that Dibs does not provide the
machine-wide guarantee, not that the operating system fails to. Anyone running
parallel daemons should read the next paragraph as the control that applies to
them, because it is the one that still does.

Serialising alone is not enough, and an earlier version of this section claimed
otherwise. First-request-wins is itself a confusion primitive: an agent leaves a
request waiting, the operator's own `dibs web` is refused, and the sheet they
then approve, at exactly the moment they expected one, completes the agent's
request. Nothing in the transport separates the two, because every agent
legitimately holds the same local secret.

So the person is the channel. `dibs web` prints a four-letter code and asks the
daemon to put it on the sheet; a prompt showing a different code, or none, was
raised by something else. The code is generated with `crypto/rand` and validated
to that exact shape before it is shown, because caller-supplied text on a
biometric prompt is the part worth attacking. **A sheet whose code does not
match the one your terminal just printed is not yours: decline it.**

### What the presence check does and does not bind

It binds the TRANSPORT. An agent speaking to Dibs over MCP cannot forge presence:
the only way to unlock is to raise a system sheet on the operator's own Mac, and
an agent that tries produces a visible prompt rather than a silent escalation.

It does not bind the MACHINE. The presence helper is resolved from the directory
the daemon was installed into. `~/.local/bin` by default, which the user owns
and can write. Code already running as that user can replace the helper with a
binary that exits zero, and the check reports Verified without a sensor being
touched. Symlinks are refused (the resolution uses `Lstat`), so the cheapest
substitution fails, but replacing the file in place still works; closing that
needs a signature check or an install root the user cannot write.

That adversary can also read the agent tokens, the ledger, and
`~/.dibs/local.secret`, so presence is not the weakest thing it defeats. An
earlier version of this document claimed software cannot produce a fingerprint.
That was wrong, and it is the kind of wrong that matters here: a security
document that overstates a bound teaches people to rely on it.

### The presence check cannot be turned off by configuration

`human_unlock` is the one place where Dibs claims a *person* did something, so
it is the one claim that must not be assertable by anything an agent can reach.
It is not gated by a flag, an environment variable, or a config key, because an
agent that can write the environment could then speak as the operator.

There is a scripted-verdict mock, because the flow is otherwise undrivable: no
test and no unattended session can produce a fingerprint, and two of the three
outcomes (*declined* and *unavailable*) cannot be reached at all on a Mac with
a working sensor. It is behind the `dibdev` **build tag**, so the code that
reads `DIBS_PRESENCE_MOCK` is not compiled into a release binary. The variable
is inert in a shipped build; there is no branch for it to take.

Two tests hold that line, and both are in the gate:

- `TestAReleaseBuildCannotBeToldAHumanIsPresent` runs in the **untagged** build,
  the one `go test ./...` and every release produce: sets the variable to
  `verified`, and asserts it changes nothing.
- `internal/mcp/e2e/human_e2e.ts` starts a real release daemon with the variable
  already set to `verified` and asserts over the real transport that it refuses.

When the mock *is* in force, every result carries `mocked: true` and a note
saying no human was checked, so a scripted unlock cannot be mistaken for
evidence that the real path works.

## What is deliberately weaker, and why

**The board session cookie reaches the board and its stream, and nothing else.**
Cookies are scoped to a *host* and never to a port, and `SameSite` does not
separate ports either, so every service you visit on `127.0.0.1` is handed this
board's session cookie by your own browser. Nothing the daemon can set on that
cookie changes this. The NAME carries the port (`dibs_session_4777`), which
stops two boards on one host overwriting each other's session and does nothing
whatever for this: a different name is still the same jar, sent to the same
host, by the same browser.

So the cookie is not the credential. Redeeming the magic link also hands the
browser a **page key**, in the redirect's *fragment*: browsers never send a
fragment to any server, so it appears in no request, no log and no cookie jar,
and the board keeps it in `localStorage`, which *is* scoped by port. Mail, your
identity, acting as you, and every `/api/admin/` route require it. Something
replaying the cookie can ask for the board document and gets HTML with no key in
it.

What the cookie alone still opens is the board document and `/events`, because
`EventSource` cannot send a header. Both carry board state, who is working on
what, which every agent on this machine can already see. Neither carries mail:
the document paints without it and the page fetches the mailbox over the keyed
route. That was not true when this section was first written. Both handlers
called `AllMessages`, so the document embedded every decrypted body and every
stream frame carried them, and the control described here protected nothing that
mattered.

An earlier version of this section claimed the exposure was closed by requiring
an `Origin` header on writes. That is a real control against a hostile *page*, a
browser will not let a page lie about its origin, and it is worth nothing
against a local process replaying the cookie, which writes its own headers and
declares whatever origin it likes. Both controls are present now; only the page
key stops the second one.

**The hook path does not require an agent token.** `hook_poll` and `guard_path`
take a session id and a working directory because a harness lifecycle hook does
not have an agent token. The board's local-secret gate still applies, but a
caller holding that secret can name another session. `guard_path` returns
coordination metadata; `hook_poll` can return bounded, labelled, quoted mail
bodies as data. A session id is therefore a local capability to receive that
session's hook digest, not proof that the caller owns the session.

A caller can also LIE about a session's lifecycle on this path: a `Stop` for a
peer still working, or a `SessionStart` for one that has stopped, and session
ids are readable through `spawned_agents`. Those labels no longer pace delivery:
recent contact and the retired cooldown cannot defer a fresh mail event, and
busy state cannot defer the first one. While a session is busy and a notice
already written to it has not been taken up, further socket writes wait for
the turn to end, because the harness queues them behind the first. A forged
busy label can therefore hold back additional socket writes to a session that
already has a notice outstanding. It cannot hold back the first write, the
hook presentation of everything outstanding, or the blocking Stop fallback.
Per-original-item write deduplication and the in-flight reservation do
not reset on a busy label. A forged lifecycle call may still cause an otherwise
eligible outstanding item to be considered, and lifecycle-derived contact can
affect liveness diagnostics. A lifecycle label alone proves neither receiver
acceptance nor mail consumption; a fitting hook digest that presents a complete
FYI body does consume that FYI. A delivering hook also consumes the contact
news it actually renders, using the same durable prefix as authenticated
reads. A holder of the local secret and a session capability can therefore
suppress that session's repeated contact notice, but cannot resolve the
person's contact alert or consume the recipient's source mail that way.
Requests and questions remain owed until
answered, and this path grants no role. A credential
per agent that the hub can distinguish remains the boundary described in
`docs/NETWORK.md` §6 (#74); removing cooldown deferral does not authenticate
these lifecycle claims.

**Reattach by session id is guessable.** Losing your context must not lose your
mailbox, so a registration presenting the same name and session id reclaims the
agent. Neither is secret: the bridge derives the session id from the host
process id. An agent registered **with a nonce it chose** requires that nonce
instead. Every persistent registration is handed a nonce, and one Dibs minted
for an agent that sent none does not close this path: that agent is still
reclaimable by name and session id, deliberately, because the alternative is an
agent that lost its context and can never recover, and its registration result
says so. Choose the nonce yourself for anything you care about.
When such a dormant row holds the supplied current session, an unowned
stray nonce follows the same reattachment path rather than creating a fork.

**Two kinds of row are held out of that convenience entirely, and recovered
by their nonce alone.** A row that holds a role, or bears a name the operator
declared for one, or has a request awaiting approval that would grant it a
role or move a mailbox onto it: taking such a row by name and session id
would take the power the human is about to hand it. And the operator's OWN
row, above every role: it is registered with a fixed, known nonce, so it is
skipped while that nonce is on it, but a v0.0.6 archive-and-recovery blanked
the nonce on the row while keeping the index, and the blanked row was then
reachable by name and session id like any nonce-less agent. Both are public
(the human's session id IS the known nonce), so this handed out the human's
token and, with it, approval of the caller's own grant, with no Touch ID and
no password. The human is recovered only by opening the board. And a row that
has ALREADY been handed a mailbox: an approved adoption moves another agent's
mail onto the requester, and the pending-request guard stops the instant that
yes lands, so a session-only recovery could then take the row and read the
adopted mail. A row holding adopted mail is recovered by its nonce too. Found
by the pre-release review, rounds nine, sixty-one, sixty-two, sixty-three,
and sixty-five.

**Duplicate merge uses the same custody boundary as adoption.** A coordinator's
matching/newer pair test is insufficient by itself: the coordinator can mint a
sessionless or own-session survivor and retain its token. Merge therefore reuses
`OtherHands` and refuses those targets, offering a typed human request instead.
The coordinator-role row above still describes the raw invented-session limit;
this does not claim a new ancestry proof. Preview exposes metadata, never mail
content or credentials, and does not mark socket outcomes read. A coordinator's
source-only nonces are tombstoned rather than redirected, so choosing a source
credential cannot grant access to the survivor. Register and resume refuse them
with `E_SEAT_MERGED`, even after source retention. Recovery groups choose a
valid canonical survivor credential before considering any tombstone. Only an
authenticated human/admin decision transfers source credentials; its preview
or approval explicitly warns that the fork's credential will open the survivor.

The human's authenticated board decision or approval of the exact typed merge
request performs the move. A content digest binds both incarnations and movable
inputs, but grants no authority; execution repeats the authority and live-source
checks on the writer. A stale approval leaves both the mailbox and response
unchanged. New merge ops record the actual actor, authority and measured binding;
old ops retain historical semantics. Pending merge pairs require nonce-based
recovery, and the survivor retains that protection after inherited mail expires.
Separate incoming and outgoing ownership serials grant only the recipient/sender
incarnation that received them; a later reused ID does not inherit those grants.
The existing cookie/page-key/CSRF gates cover the human merge route as well.

**The wake path is a nudge, and it is deliberately free to call.** Because
`hook_poll` is token-less, a caller naming somebody else's session receives that
agent's bounded hook digest, and nothing on that path can tell the two callers
apart. The same-user local-secret boundary is an accepted trade, not recipient
authentication.

**A session id can spend presentation and consume FYIs on that path.** A caller
holding the local secret and naming somebody else's session can receive its
digest and spend a wake. Presenting a complete FYI body in a fitting digest
consumes it. Counts, references, truncated text and oversized-result file
pointers do not count as full-body presentation. Socket writes, lifecycle
events and unrelated authenticated calls cannot consume a FYI or record that
the model saw a socket notice. A starting hook can present the references
that actually appear in its output.
Hook presentation also records the existing outcome read receipts for the
complete prefix shown. These effects must not be described as side-effect-free.
Presenting a complete handoff records its existing delivered receipt and prevents
sender withdrawal, but leaves the explicit recipient acknowledgement outstanding.
A shortened handoff pointer, held hook or unconfirmed socket offer cannot do that.
This grants no claim, role or ownership transfer.

The alternative was tried and is worse. Moving the mark to the agent's own
authenticated `check_in` makes a peer unable to spend anything, and makes an
agent that reads a wake and decides not to act get interrupted by the same FYI
every turn for the rest of its life. Not being interrupted by each other is what
this product is for, and that rule has a test of its own.

So: **treat a session id as a secret**, at the same level as an agent token.
Anyone who also holds the board secret can read that session's hook digest and
consume its FYIs without its agent token. Consumed FYIs disappear from the
ordinary inbox and unread counts. The recipient can recover a recently consumed
FYI with authenticated `read_mail(msg_serial)` while normal consumed-mail
retention keeps it; once retention prunes it, that recovery is unavailable.

Two earlier designs got this wrong, and both are worth stating because the second
looked like a fix. Notices were first *deleted* on read, so a peer could destroy
them outright. They were then *throttled* on read, which only slowed it down: a
peer polling faster than the window won every eligibility point and starved the
victim indefinitely. Any timer is shared state mutated by an unidentifiable
caller. Removing that mutation closed the earlier notice suppression path;
the FYI consumption capability above is a separate, explicitly accepted trade.

Announcement reminders still carry a retry timer on this path, so their *nudge*
can be delayed by a peer. Requests and questions retain their **pull path** on
the agent's token-authenticated calls and remain owed until answered; a hook
cannot answer them. This is not a guarantee that all information remains in the
inbox: token-less hook digests reveal quoted bodies, record presentation, and
can consume FYIs as described above. Recent consumed FYIs have the bounded
`read_mail` recovery path, not indefinite inbox retention.

## What is protected on disk

The ledger is the persistence *and* the audit history, so it outlives the
process and gets copied: into backups, support bundles, pasted reproductions.
Content is therefore sealed in it (AES-256-GCM under `<dir>/key`, mode `0600`)
while structure is not:

- **Sealed:** message and response bodies, agent announcements and posts, agent
  tokens, and persistent-agent nonces.
- **Not sealed:** who did what, when, to which agent: serials, op kinds, agent
  ids, topics, slot text, claimed paths. This is deliberate: `dibs verify`
  checks chain integrity without the key, and `tail -f ledger.jsonl | jq`
  stays useful.

The line is not arbitrary: **what every agent can already see is not sealed;
what only some agents can see is.** A slot declaration and an agent topic are
published to the whole board by design. `declare` is the act of telling
everyone what you are doing, and an auto-opened agent takes that declaration as
its topic. A message body and an agent announcement are scoped to a recipient or a
membership. Sealing the first would encrypt something the board displays anyway;
leaving the second unsealed is what this section exists to have fixed.

So a copied ledger reveals the *shape* of your fleet's work and not its
contents. Note what that includes: declarations are prose an agent wrote, so
"shape" here can still be a sentence describing the work. If that is sensitive
in your setting, the file mode is the boundary: treat `<dir>` as you would
`~/.ssh`.

Agent announcements were plaintext here until a reviewing agent read a candidate
build's ledger and noticed them sitting beside sealed message bodies. Both
surfaces always carried the same promise in the running daemon; only one of them
kept it on disk.

**Claims are advisory by design.** The guard enforces exclusive claims through
the harness's own pre-edit hook. An agent that ignores the hook, or edits
outside it, is not stopped. Claim expiry is loss of coordination, never proof
that work stopped.

## Reporting a vulnerability

**Privately, not as an issue.** Open a
[security advisory](https://github.com/agenxy/dibs/security/advisories/new),
that is a private space between you and the maintainer, and it stays private
until there is a fix to publish alongside it.

Include what you did, what happened, and what you expected. A reproduction
against a scratch daemon (`dibd -dir /tmp/whatever`) is worth more than a
description.

What to expect: an acknowledgement within a few days, and an honest answer about
whether it will be fixed quickly. This is a small project with no SLA, but a
vulnerability report will not sit unread, and if the answer is "this is a known
limitation, documented above" you will be told that rather than left waiting.

**Already public in this document is not a vulnerability.** Everything under
[What is deliberately weaker, and why](#what-is-deliberately-weaker-and-why) is a
considered, documented boundary: agents
sharing the local secret are inside the trust boundary, claims are advisory,
`dibs doctor` prints paths. Reports of those are welcome as issues or
discussions, not advisories.

Nothing here is a theoretical model: every limitation above was found by running
the thing, usually by an agent reviewing another agent's work.
