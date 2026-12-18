# Native ChatGPT app delivery

Dibs first offers each notice to the existing desktop app when the recipient
agent was registered from ChatGPT and uses the canonical local Codex queue
route. Dibs first asks the owner to steer the thread's running turn; when the
owner refuses because no turn is running, which it decides before any input
reaches the agent, one follower-start-turn request follows. A start into a
running turn is never sent (see "Steer before start" below). Dibs starts no app-server, router, harness or other agent process.
It does not open a window after native acceptance.

An absent socket, explicit owner-discovery `no-client-found`, or a proven
failure before input selects the existing cold queue/open route, after checking
the original owed work again. Its wake-only URL does not select a chat; no
ordinary-thread navigation fallback is permitted. A socket
write, queue admission and matching native app acceptance are distinct receipts;
none proves that the agent consumed mail. Before-input failures (connection,
initialization or discovery) never strand an owed notice solely because the
native adapter failed. If board freshness itself cannot be established, no
stale input is sent and the existing bounded failure retry remains. A matched
owner refusal after input remains explicit, with no queue fallback. Only a
missing or garbled reply after input-frame bytes were written
is unknown and prohibits an automatic retry. Even a partial input write is
conservatively submitted. Unknown original inputs are reserved within one receiving app
incarnation. New mail qualifies immediately; an observed new app incarnation
clears those reservations and re-offers outstanding work once. Losing derived
evidence on a daemon restart permits a bounded recovery offer.

## Background-only harness delivery (2026-11-16)

Automatic wakes must not activate an app, select a chat, create a window or
restore a previous app. This replaces the earlier navigation/restoration
policy recorded below. Explicit human-click links and approved relocation
remain separate actions; there is no setting that restores automatic navigation.

Measured on installed **ChatGPT 26.1111.21308, build 27194**, with bundled
**codex-cli 0.169.0-alpha.11.1**. The app now recognizes
`codex://threads/wake/<uuid>` as `wakeQueuedThread`. Its handler keeps a separate
wake set, checks `thread/queue/list`, then calls `resumeThread`; it does not
enter `ensureWindow` or `navigate-to-route`. This uses the existing app's
runtime, never a daemon or app-server started by Dibs.

Two probes used one disposable, owned scratch chat. Before each, the chat was
archived and unarchived and owner discovery explicitly returned
`no-client-found`. A unique input was queued without `--resume`:

| Request | Observed input result | Frontmost app and windows |
|---|---|---|
| `open -g codex://threads/wake/<uuid>` | Original scratch chat started a turn and acknowledged the queued marker | Claude remained frontmost over 20 samples in 10 seconds; no activation events; the same 10 ChatGPT window IDs throughout |
| Plain `open codex://threads/wake/<uuid>` | Scratch chat acknowledged the second queued marker | ChatGPT activation observed 119 ms after the request, despite Claude being frontmost again at the end; window IDs unchanged |

No app was activated to arrange a baseline. Later natural user app changes in
the plain run do not erase its transient activation. An earlier ordinary-thread
`-g` probe began with ChatGPT already frontmost and is inconclusive for focus.
The valid `-g` run establishes one unloaded-chat delivery on this version,
not a fleet guarantee or a promise about every future harness version. The
scratch chat was archived after measurement. Tests replace app contacts.

The only automatic ChatGPT cold request is therefore
`/usr/bin/open -g codex://threads/wake/<uuid>`, after ordinary queue admission.
Already-owned threads keep native start/steer. A failed or unconfirmed request
does not fall back to `codex://threads/<uuid>`. Restart recovery waits for IPC, settles the current app epoch and re-offers
owed work through that same native-first, then queue, then wake route. The
handler resumes only when `thread/queue/list` contains admitted input, so the
old preload-before-admission pass is retired. There is no per-thread loading
wait or aggregate loading receipt, and no `threads/new` navigation. A permanent
real-send/epoch-watcher test uses an empty-queue no-op fake and requires exactly
one wake URL and one consumed turn per owed message; the old pass fails it. Quit,
archived, cloud and known-gone binding fences still apply. URL acceptance,
queued input consumption and Dibs mail reads remain different receipts.

Installed **Claude 5.11492.5** was read statically. Its `open-url` callback
calls `qB`, and a handled URL explicitly runs `V.show()` and `V.focus()` (and
`restore()` when minimized). The Code `/continue` branch calls `tQr`, which
resolves the session and navigates through `KB` (`dispatchNavigate` or
`webContents.loadURL`). `-g` cannot prevent those handler actions. A live
Claude reopen probe was deliberately declined after this source finding.
No external background resume route is established. Ended Claude sessions
are not reopened: mail remains stored for their next ordinary session start
or delivering hook. The board and `dibs doctor` say **waiting for its thread
to be opened**; fresh authenticated contact clears the obsolete wait label.
Already-running Claude sessions keep background recovery when a resume changed
their CLI id: the off-writer lineage/process check refreshes the peer cache and
offers one socket delivery. Only a session with no running process found gets
the waiting-for-open label; a live session is never reopened.

The old native-helper `--open-background` and `--open-away` modes refuse
navigation without contacting the desktop. The old capability advertisement
is retained so a dormant old producer reaches an explicit refusal instead of
selecting its legacy fallback. A remote bridge must advertise background-only
cold delivery; otherwise an app wake is restricted to its already-negotiated
native-only contract, or held with its mail retained. Requests already handed
to old code cannot be recalled. Local derived views do not change the ledger.

## Measured version and proof boundary

The source trace used installed ChatGPT **26.1002.52244**, build **13536**, bundled
Codex **0.162.0-alpha.2**, on 2026-10-09. Its `app.asar` SHA-256 was
`40efd7acdf03a24817fcd7f35684fc2173b154df06774243cb4ab227e36fa915`,
checked before and after extraction and before the approved live proof. Codex
upstream was separately fetched at `4aa94dce270de668eff6e2fa8585c82385e84455`.
Upstream source is evidence of design, not behaviour of the installed binary.

An approved single live input into an already owned, idle AGENT thread produced
a matching successful start reply at **2026-10-09T22:42:28.535Z**. A new turn
started at **22:42:28.453Z**, and the target rollout recorded the exact approved
factual notice at **22:42:28.626Z**. The prior completed turn and new turn IDs
were distinct. Raw framed requests/replies and the corresponding rollout lines
were retained as local investigation receipts. No person's thread was used.
This establishes one owned-thread start, not a fleet or focus guarantee.

A separately approved read-only own-thread probe measured a **10,490,345-byte**
snapshot, arriving in **312 ms**, on 2026-10-10 UTC. That exceeded the former
8 MiB adapter cap and reproduced the live installation failure. Dibs now never
follows a thread or fetches its history. The installed app's start wrapper
delegates to `turn/start`; the harness chooses start-or-steer atomically.

One approved live start request into this agent's active thread returned its
existing in-progress turn ID `01a12321-d42a-74e0-88c1-cabcdb0d82ee`. The rollout
recorded the exact approved notice and no new task start after the baseline.
This proves one active-turn admission, not a fleet or focus guarantee. The
adapter reports **accepted** with the matched turn ID, never guesses whether
that input started or steered a turn.

The receive safety bound matches the installed protocol's 256 MiB limit.
Unsolicited frames larger than the 1 MiB metadata/receipt buffer are drained
without retaining their bodies, preserving the next frame boundary. Discarded
bytes never establish acceptance; if a matched receipt is absent or oversized,
the outcome stays unconfirmed. A 50 MiB streaming fixture allocated less than
2 MiB including its producer; the observed allocation was about 35 KiB. No app
navigation is part of these probes or guards.

A separately approved cold discovery produced the exact router refusal
`no-client-found`, with zero input requests. An earlier 7-second timeout was
shorter than the router's 10-second discovery timeout and proves no refusal.
The corrected probe allowed 20 seconds. Neither changed the target rollout.

## Wire contract

Resolve `CODEX_HOME` or `~/.codex` anew per attempt and connect to
`ipc/ipc.sock`. Socket and immediate parent must belong to the current user,
with no group/other permissions; symlinks and non-sockets are refused. Frames
are a uint32 little-endian byte length followed by UTF-8 JSON. No shell or app
launcher participates.

| Method | Version | Purpose |
|---|---:|---|
| `initialize` | 0 | Obtain the app router's client ID |
| `thread-owner-discovery` | 1 | Find an existing owner for `hostId: local` and the agent's conversation ID |
| `thread-follower-steer-turn` | 1 | One text input into the running turn; refused with "Cannot steer conversation … because its active turn already ended" when none runs |
| `thread-follower-start-turn` | 2 | One text input with `inheritThreadSettings: true`, sent only after that refusal |

Requests have fresh IDs and replies must match request ID, method and target
owner. Dibs advertises no owned threads and answers discovery with `canHandle:
false`. It requires `supportsUntrustedAppInput: true` from the owner. Start
acceptance requires the nested turn ID and in-progress status and is reported
accepted; steer acceptance requires the running turn's ID and is reported
steered. Returned IDs are
private verification data, never board state.

The source anchors in the measured archive are byte offsets, not line numbers:
`src-BPM2XJL0.js` around 14174 (versions);
`bootstrap-CTpobVUg.js` around 1745519/1747766 (router timeout/refusal),
1752240/1753550 (broadcast/request), 1763495 (registered owner/follower handlers),
273908/274900 (following/snapshot), and 759820/1080260 (start/steer wrappers);
`main-B6ZOwXa3.js` around 697808/720824 (snapshot serialization).

Errors the app's router writes itself (it could not route the request)
carry no `method` and no `handledByClientId`, read from 26.1007.30912's
router: `no-client-found` (on owner discovery, the thread is not loaded; on a
targeted input, no client received it), `request-version-mismatch` (refused),
and `request-timeout`, `client-disconnected`, `server-closed` (outcome
unknown). A client's own reply must still match the request's method and
owner.

## Mail and remote boundaries

The sender is included only when it matches `^[a-z0-9][a-z0-9-]{0,62}$`;
other names are omitted entirely (`Dibs: new question.`). The event type is
restricted to Dibs' fixed vocabulary. The payload is an event and sender fact, such as `Dibs: new request from
reviewer.` It contains no body and no imperative. Names travel only over private
IPC, never command arguments. Immediately before input, the writer rechecks
original outstanding items and the recipient incarnation/session. Handled work
settles without input. Normal mail consumption remains an authenticated MCP
call, designed for the stateless 2026 protocol first.

A current host bridge advertises `com.dibs/native_app_delivery: true` in its wake
subscription. Old bridges cannot advertise it accidentally and retain their
existing in-flight policy. The current bridge selects its local route and asks
`POST /api/wake-owed` with its existing board credential immediately before
input. The hub answers only for that pending request's stated bridge host and
original recipient/items. Foreign-host, unknown-request and unauthenticated
calls get the same generic refusal. This is the existing shared-secret host
trust boundary, not cryptographic host attestation (see SECURITY.md).

## Cold loading and upstream request draft

### Failed or still-unconfirmed local queue loading

Queue admission and a successful OS open callback remain separate from a
started turn or authenticated mail consumption. On 2026-10-26 the production
log recorded `agenxy-dev-0` queue acceptance at 14:20:02.163Z, an app-open
callback at 14:20:02.343Z and native acceptance at 14:20:31.039Z. Supply later
withdrew its claim that a manual open was required: its request to the person
was around 14:27Z and it held no manual-open receipt. Earlier native acceptances
also prevent classifying the whole 24–26 October interval as unloaded. None of
these receipts alone establishes when mail was consumed.

A second report on 2026-10-27 (Supply request 344810) illustrates why the
observation must stay time-bounded. The local log recorded a queue command
acceptance for `agenxy-dev-0` at 03:37:17.077Z and another at 04:02:58.787Z.
The app's own thread history subsequently showed a turn starting at 04:03:05Z
from the latter Dibs notice, with an actual `read_mail(344808)` call completed.
For `agenxy-labs-2`, native acceptances were recorded at 04:02:51.320Z and
04:03:36.321Z; the original app thread showed a turn starting at 04:03:36Z and
an authenticated check-in. Both were already running when inspected, before
any manual recovery open was issued. This confirms current recovery in the
original visible threads; it neither proves an uninterrupted earlier stall nor
attributes recovery to a human open. In this report the Dev 0 queue observation
also had unknown pending/thread state, so the retained-known-pending guard
below does not claim to classify that earlier attempt.

For a machine-local native route, the acceptance receipt's exact turn ID can
identify a turn in its original rollout. Two distinct accepted turns that
each report an explicit context-window or remote-compaction failure without
authenticated model contact or a tool call hold retries for already pending
mail on that binding, regardless of duration. An unnamed error qualifies only
within two seconds: longer turns may have done useful work without tools.
New mail can
make one native recovery attempt. The daemon checks a
bounded read-only rollout tail off the writer, once for a quiet pair and
before a further offer. It requires the matching start after submission and
a matching failed completion. A missing or unrecognized record leaves the
route eligible. An explicit context-window error supports a full-context
diagnosis; the remote-compaction prefix alone supports only compaction failure.
An unfinished tool-free turn remains unknown, however long it has run.
The alert records the
diagnosis class without transcript content. On the next delivery decision,
a matching classified failure keeps the hold and does not repeat a page. If
the original failures involved only ordinary FYIs, a failed attempt on
alert-eligible mail can raise the first alert. A matching turn that
progresses clears the hold. Authenticated contact, a
new binding or an observed new app incarnation also re-arms the route.

Every wake must run its turn in the original app thread the person can inspect.
A headless successor or resume process does not satisfy that requirement; an
app-owned session-messaging route can, when it starts the visible session's turn.

The separate reproducible defect was an OS open failure after queue acceptance:
it was logged, but the configured queue route prevented ordinary human contact.
The local engine now escalates captured unread asks on that failure. A later
mail event that observes an existing Dibs item still pending beyond the same
ten-minute window already used for app-open recovery retries that load path.
A successful open, or an open suppressed by the app or its rate limit, gets a
recovery window before the daemon pages the person. Further observations of
the same retained input join that window without opening again or extending
the deadline. The existing sweep checks the window and the covered unread mail. It never enqueues a duplicate
or polls the app, and it never raises the deferred alert after the mail is read.

The sender receives the exact original thread link and the human gets the
existing metadata-only contact alert. Late callbacks are fenced by identity,
session, configuration, queue observation and app incarnation; handled mail
cannot be resurrected. The sender's separate warning rebuilds from contact
state and retains its authenticated read prefix. Remote host-bridge open
callbacks are a separate transport boundary; this local repair does not claim
a new remote app-open receipt.

The older source trace exposed follower handlers for threads already owned.
It did not find an external load-without-navigation interface. That historical
boundary is superseded by the measured 2026-11-16 wake-only URL above.
`codex://threads/<id>` invokes `ensureWindow({forNavigation:true})` and
`navigate-to-route` (main offsets 3386410/3381630; bootstrap 2209448).
`open -g` does not prevent the app from selecting a chat or revealing its window.

### After an app restart

A restarted app has loaded no agent thread, and its socket refuses
connections for some seconds while it comes back (about five, measured
2026-10-10 on 26.1002.52244). Before this, both of those took the cold route,
so every agent's next mail navigated the person's window, at moments nobody
chose, once per agent. Now:

Native process names select path-read candidates, not app authority. The
measured desktop names are `ChatGPT`, `codex`, `codex-code-mode-host` (including
kernel-truncated forms), current `Codex (...)` helpers,
legacy `ChatGPT Helper...` names and crashpad helpers. The separate ChatGPT for
Chrome extension host is not a desktop candidate. On macOS the kernel's command
field ends at its first NUL; bytes beyond it are not part of the name. Every
selected candidate still needs its executable path checked against the app
bundle, and an unreadable desktop path stays unknown through its bounded fallback.

- A refused dial while the app's process is up is a restart, not a fault. The
  mail is held: no queue, no open. A refused dial with the process gone is a
  stale socket. The cold route queues the notice and does not open the
  thread: Dibs never launches the app, because a Quit is the person's
  decision. Every thread open checks for the app's main executable at the
  moment of the open (helpers and the bundled codex outlive a Quit), and an
  open refused this way is a contact failure, so the person is asked instead.
- On each new app incarnation (two stable process samples), Dibs waits for
  IPC, settles that epoch and re-offers eligible original mail and restart
  notices through the ordinary delivery route. Owned threads receive native
  input; unowned eligible threads receive queue admission followed by one
  background wake. There is no separate preload pass and no per-thread
  ownership settle loop before admission.
- Settled describes the return handshake only. It never means every thread
  loaded or every message was consumed. A late handshake cannot settle another
  app incarnation. Queue admission, URL dispatch and native input acceptance
  retain their separate receipts. Quiet chats receive no speculative load.

The epoch watcher uses the main executable too: readable helper or bundled
Codex remnants after Quit are not a new app incarnation. Thread ownership
keeps its separate conservative evidence rules. Ordinary background delivery rechecks
the binding immediately before its app request, so a cloud-surface update or a
queue-gone observation during ownership discovery cancels that navigation.
Cloud and known-gone contact alerts offer identity recovery in a local app
thread, using the saved nonce or a coordinator adoption request, rather than
a link to a thread the app cannot load. A gone observation describes the
specific binding, not the agent forever; a new binding does not inherit it.

Quiet chats are not preloaded. Their next real mail takes the ordinary route.
Archived agents can still receive native input when their chat is already owned,
but navigation is forbidden at restart, ordinary cold opening, Claude reopening
and remote delivery. A fresh eligibility fence remains attached to a deferred
local open, so an archive during the ownership probe cancels navigation too.

An accepted restart open still unowned at the final measurement is retained as
stale only when its rollout is also missing from a readable local Codex store.
An existing rollout, unavailable store or an ownership timeout is never evidence
that the thread does not exist; its next mail retains the ordinary cold route. It is not reopened on
later mail, a retry timer or another app incarnation. Unknown measurements and
refused opens never establish this diagnosis. Positive native acceptance clears
it. One metadata entry per current binding appears in `app_binding_alerts` and
doctor; mail stays stored. A new thread binding has its own memo.

New host bridges advertise `com.dibs/native_only_wake: true`. The hub hands an
archived app recipient only a `no_navigation: true` plan, and only to a bridge
advertising that capability and native app delivery. That plan permits native
input and forbids queue fallback and app opening. A dormant older bridge cannot
advertise the capability and receives no archived app plan it could open.
The hub rechecks the captured incarnation, thread, host and surface on its
writer immediately before the nonblocking bridge handoff. A changed binding
gets one complete plan from current state in the same pass, including a local
socket route when the recipient moved here. If that current route refuses,
one current-binding alert retains the mail without an automatic retry loop.
Delivery receipts describe the route actually executed. Mail already handled
before handoff starts no turn and creates no missing-route alert.
Requests already handed to older code before an archive cannot be recalled.

A legacy Codex binding with no surface is conservatively treated as a possible
app binding for this fence. Only the receiving host resolves its rollout origin
for native input; an explicit terminal surface remains authoritative. Older
bridges receive no ambiguous archived Codex plan, so mail waits for an upgraded
bridge or reattachment instead of risking navigation.

A bounded live probe on **2026-11-03**, ChatGPT **26.1027.61615**, delivered one
native notice into the implementation agent's already active, owned thread.
Acceptance took **54 ms**. Accessibility observations immediately before and
after retained the same app process, frontmost bundle and window title on a
different selected chat. The active thread received the exact notice. This
measures one active-turn admission without an observed selection change; it
does not establish idle-start, delayed-selection or fleet-wide behavior. The
historical restart navigation counts and executable regression proof are in
the PR's verification note.

The ordinary wake-only route neither selects a chat nor restores a previous selection.
The earlier upstream draft requesting a background loader is superseded in
part by the new route. A matched, versioned loading/input receipt would still
be useful: successful URL dispatch alone does not prove ownership or a turn.

Claude Desktop's measured `ccd_session_mgmt.send_message` is an in-process,
session-scoped native tool. The read-only trace of Claude **2.26454.2** found no
external daemon-callable listener. That unresolved boundary does not justify
impersonating a session or inventing a transport. Closed-session navigation is
retired. Mail waits for the next ordinary
session start or delivering hook, and the board/doctor expose that reason.
The 2026-11-16 follow-up on Claude 5.11492.5 traced the tool descriptor through
`InternalMcpServerManager.createProxyServers`, the SDK's in-process transport
and `mcp_message` control requests on the existing parent/CLI stream. The
transport's start is a no-op and its send invokes a callback; it exposes no
listener in this traced path. No independent daemon-callable address was
established. This does not prove that none exists elsewhere; no unverified
endpoint is called and no session identity is impersonated.

The 2026-11-26 bundle inspection of Claude Desktop **7.37095.0**
(`app.asar` SHA-256
`1aecd6372cd9ab573dab864bf19b03a2c3d6228d0d80dc2d34e55b1df863ce`)
followed `InternalMcpServerManager.createProxyServers` to `type: "sdk"`
descriptors in `index.chunk-B7Bx_muK.js`. `index.chunk-Blr25k0l.js`
routes `mcp_message` over the existing CLI stream. The transport calls a
callback from `send`; `start` is a no-op. The main app bundle routes the
Code continue link to its renderer and explicitly shows and focuses the
window when handling an open URL. Its Electron IPC handler checks the
sender frame. This static inspection established no independently
callable cold-input listener on those paths. No live input was sent.

When Dibs can reach neither the current Claude Desktop session socket
nor another configured background route, an open request or question
triggers a metadata-only contact alert. High-priority mail skips the alert
settle delay. The Claude CLI sidecar's `hostSessionId` maps the CLI identity
to the app session used in the human's link. Dibs distinguishes recording
an alert from the notification system accepting it. The sender receives
the posting confirmation when that receipt arrives.

On 2026-12-18, a Claude Desktop sender used the app's own session-message
tool to deliver one factual notice to a dormant Code session. The tool
reported a start and the same target session became running. The selected
session and window layout were unchanged immediately and about 20 seconds
later. In a second run with Chrome already frontmost, the target started and
Chrome stayed frontmost through two seconds after the tool returned, about
ten seconds after the initial observation. At the next sample Claude was
frontmost with an unrelated session selected. That later change cannot be
attributed from the samples.

Read-only inspection of the installed Claude Desktop 19.28495.1 bundle
found the session-message entry delegating to the peer-message sender and
the existing session's message submission, without a direct window
selection or show call in the inspected entry points. Dibs returns the
validated app session ID and factual notice as an optional sender relay.
The sender's app still decides whether that delivery can start a turn.

The process budget is another observed boundary. A read of Claude
**2.26454.2** (`app.asar` SHA-256
`e9628d73410e4771ae5e9ac509ea20e61e8eb312f18a8fc10c222f9b094f9787`)
found a soft CLI-process cap of `max(6, floor(total RAM / 3 GiB))`; a warm
spawn at that cap yields rather than starting a process. This is a finding
about that exact source image. Separately, runtime logs on **2026-10-14**
recorded two warm reopen attempts for one Code tab yielding at the cap, and
Dibs subsequently recorded that no process appeared during its 30-second
settle window. Later explicit input did start the process. A successful open
link therefore establishes neither process admission nor notice delivery.

**Claude draft for upstream review; not posted:** Please expose an app-owned,
authenticated local interface through which external coordination software can
deliver an explicitly untrusted factual notice to an existing Claude Desktop
Code-tab session, closed or running, without starting another harness,
impersonating a Code-tab session, selecting a chat or revealing a window. The
app should retain admission, authorization, ownership and running-turn
decisions, matching the native capability already available through the
in-process `ccd_session_mgmt.send_message` tool.

Return a matched receipt distinguishing accepted input, app-owned queueing,
refusal and an unknown outcome. If the app's process budget prevents a closed
tab from resuming, report explicit queueing or refusal; acknowledging an open
link is not admission. A message ID alone does not prove a turn
started: a turn-start receipt should include a turn identifier or corresponding
start event. Unknown post-submission outcomes must remain explicit so callers
can avoid blind duplicate submissions. Stale or archived targets should receive
an explicit refusal rather than silently selecting another session. The
existing immediate background-link fallback does not supply these guarantees.

## Steer before start

Measured 2026-11-20 against ChatGPT 26.1111.21308, from the person's report of
"cannot steer conversation without valid turn id" in agent threads. The app's
`thread-follower-start-turn` handler calls its own `startTurn`, which pushes an
optimistic turn with no ID into the window's state before calling
`turn/start`. Into an idle thread the reply's new turn ID fills it in. Into a
running thread the app-server admits the input and answers with the RUNNING
turn's ID; the app matches that ID to the existing turn first, so the
optimistic turn keeps a null ID and an in-progress status. The person's next
message is routed to steer, waits for that turn's ID, and fails after 30 s with
"Cannot steer conversation … without an active turn id". The earlier active-turn
measurement above was correct about admission and blind to this: it read the
rollout, and the defect is in the window's state.

So Dibs steers first. The owner's `steerTurn` throws "Cannot steer conversation
<id> because its active turn already ended" when the latest turn is not in
progress, before it sends anything to the agent, and the app's own composer
starts a turn after exactly that error (`canStartAfterSteerError`). An owner's
handler error reaches the router-shaped reply with the message as its code, so
Dibs matches that message verbatim and treats every other steer error as it
treats any other: refused or unknown, never followed by a start. A window that
already holds an id-less turn from an earlier Dibs start clears when that
thread is reloaded in the app.

## A build without the IPC router (2026-11-20)

ChatGPT 26.1117.31558 removed the main-process IPC router and every
`thread-follower-*` method from the app bundle: the renderer now calls the
app server's own `turn/steer` and `turn/start`, and the app server it runs is
stdio-only. `~/.codex/ipc/ipc.sock` is left over from the previous build and
refuses connections, so native delivery cannot reach a thread on this build.
The `codex://threads/wake/<id>` handler and the `thread/queue/*` methods are
still present, and the wake handler still records the thread without routing
a window to it.

Dibs used to read a refused socket beside a running app as a restart with no
time limit, so every ChatGPT agent's mail was held "until IPC is ready". A
restart is now a window: it ends when `afterAppReturn` settles that app
incarnation, whether or not IPC answered (`appReturnReady`, 30 seconds).
After that a refused socket is the build, and mail takes the background queue
route (`codex queue`, then `open -g` on the wake URL). That route confirms a
queued item, not a turn: the turn runs when the app dispatches the queue.

### Queue delivery after an interrupted turn

On 2026-12-06, ChatGPT 26.1201.41126 (bundle 33981, bundled codex-cli
0.174.0-alpha.17) retained a wake issued at 05:02:41 UTC after its thread
recorded an interrupted turn at 05:11:50 UTC during an app restart. The
configured queue CLI accepted one fresh factual notice at 05:47:55 UTC.
A background wake URL also returned success. A read-only queue inspection
still showed both items, and the rollout had no new turn.

Dibs allows one replacement for a dated backlog across an interruption.
If dispatch remains unconfirmed, it reports the interruption for newer
eligible mail or stalled owed work. The recovery attempt uses the queue
route without opening a window or moving focus.

## Hook approval on an already-running app (2026-11-30)

ChatGPT 26.1120.50957 (bundle 30866,
`app.asar` SHA-256
`c6488597167abbbeff5a2422cdbe63f7466143b9770a224c9bc6ac2168631f13`)
retains the no-router architecture. A connect to the existing
`~/.codex/ipc/ipc.sock` returned `ECONNREFUSED` while the app was running.
The archive's JS and MJS entries contain no `thread-owner-discovery` or
`thread-follower-{start,steer}-turn` method. `config/batchWrite` and
`config/read` still appear in the app's own host and renderer bundles.
The running bundled app-server uses its default stdio transport. The
bundled CLI help identifies that default, and the process has no TCP
listener. The native delivery route therefore supplies no callable
`config/*` endpoint for this build.

`dibs codex-hooks --trust` and the installer's verified approval
carry-forward use a separate app-server. They can write and check the
saved approval. `reloadUserConfig: true` refreshes configuration in the
process that receives the write. Already-loaded ChatGPT threads may keep
their prior hook configuration until the app refreshes them. A Stop
receipt from a thread loaded before the trust repair is the execution
check. The passive Dibs log check found one unmatched SessionStart and no
Stop receipts after the 12:24 UTC repair, as of this measurement. No app,
window, existing thread or approval state was changed in this check.

## Codex owner reload transports (2026-12-15)

ChatGPT 26.1212.32238 (bundle 41890) ships Codex 0.178.0-alpha.5.
Its `app.asar` SHA-256 is
`2039e630e0478e900e0a8ae00306ef03118d775a2092292279ca840ebbe6f8ca`.
The archive search returned zero occurrences of
`thread-owner-discovery`, `thread-follower-start-turn`, and
`thread-follower-steer-turn` across the bundled JS, MJS, CJS, and JSON entries.
`app-server-host.js` at byte 890983 selects between a stdio child and the
separate `app-server-control/app-server-control.sock` endpoint. Its control
socket branch requires `CODEX_APP_SERVER_USE_LOCAL_DAEMON=1`, a compatible
daemon version, and the absence of the force-CLI, runtime override, or
per-launch config conditions checked there. The default branch connects to the
stdio child. The older Dibs native IPC client uses a different socket, framing,
and request names.

The negative test used the bundled executable in a fresh `CODEX_HOME`.
A default stdio owner had live fixture threads. The legacy socket connection
returned `ENOENT`, and `codex app-server proxy` to the control socket exited
1 with a connection error. After the fixture bridge moved, a separate
app-server saved the reviewed approval. Fresh threads emitted
`SessionStart` and `Stop`, while the previously loaded thread had zero
`Stop` receipts. `config/mcpServer/reload` still produced zero.
A separate Unix listener started with the same scratch home returned
`status: ok` to a reload, but its loaded-thread list lacked both fixture
threads and the original thread still produced zero `Stop` receipts.
A reload on the owning stdio connection returned `status: ok` and restored
delivery. The shared home and successful RPC status alone cannot establish
thread ownership.

The positive control explicitly launched the same bundled executable with
`app-server --listen unix://`. A second WebSocket client connected over that
owner's private control socket and found both exact fixture thread IDs in
`thread/loaded/list`. It sent a single `config/batchWrite` with empty
`edits` and `reloadUserConfig: true`. The owner returned `status: ok`, and
`config.toml` stayed byte-identical. The thread that had previously run
emitted `Stop`. The thread loaded before its first task emitted
`SessionStart` and `Stop`. Both trials used disposable threads and local
model responses. [Codex app-server transports](https://developers.openai.com/codex/app-server/#protocol)

A restart-free reload after a real bundle change needs a request path to the
app-server that owns the loaded threads. On the default stdio path, the
desktop holds that connection. The separate control socket is usable when
the app already uses the opted-in daemon and the recipient can verify thread
ownership. An installer-side reload would need a desktop-supported owner
handoff for the default path.
