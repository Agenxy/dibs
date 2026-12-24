# Architecture

How Dibs is put together, why it is put together that way, and what you need to
know before changing it. If you are fixing a bug, the useful question is usually
not "what does this code do" but "what was it supposed to do": this document is
the second one.

Companion documents: [SPEC.md](../SPEC.md) is the design (v1.1, living),
[SPEC-CHANNELS.md](../SPEC-CHANNELS.md) covers duplicate-work matching,
[SPEC-SUPERVISION.md](../SPEC-SUPERVISION.md) covers stall detection, and
[PHILOSOPHY.md](../PHILOSOPHY.md) is the boundary the whole thing is drawn
around.

---

## The one-paragraph version

Every coordination fact is an **op** appended to an fsync'd, hash-chained JSONL
**ledger**. State is exactly the fold of that ledger. `state == fold(ledger)`,
so a restart replays rather than recovers, and the persistence *is* the audit
history. All mutation goes through a **single-writer event loop** over a **pure
state machine**, and one monotonic **serial** totally orders everything that has
ever happened. That is the whole design; the rest is surfaces onto it.

## Why single-writer, when Go has mutexes

Because the property that matters is not mutual exclusion, it is **determinism**.
If mutation is a single serialized stream of ops over a pure function, then
replaying the ledger reproduces the state *exactly*, which makes the entire
system simulatable: the tests drive randomized op and time sequences and assert
that replaying gives an identical board. A mutex-guarded shared struct gives you
safety without giving you that, and the moment two goroutines can interleave
writes, "what happened here" stops being answerable from the log.

The cost is that the writer must never block. Anything slow, process scans,
embedding calls, HTTP, happens *outside* the loop, and only the verdict goes
back through it.

### Delivery workers at shutdown

The writer counts a normal or retry delivery worker before starting it. After
leaving the loop it closes `stopping` (so worker queries refuse immediately),
cancels the delivery context, and joins those workers for at most ten seconds
before `Run` returns or `Done` closes. At the cap it warns with each remaining
worker's agent and attempt, then abandons their results. The stopped writer
refuses late result queries, so they cannot append the ledger or leave an
operation half-written. The ten-second grace leaves room for HTTP shutdown
within our twenty-second service-stop budget. The platform's `ExitTimeOut`
default is system-defined; Dibs does not change it or claim a numeric OS guarantee.
Pending failed-wake timers stop when the writer exits. A fired timer gets
writer admission before refreshing peer sessions, so an in-flight refresh shares
the delivery worker shutdown bound.
Joining never blocks a running writer. This boundary matters to
the daemon as well as fixtures: waiting for the loop alone used to leave a wake
using the app adapter after its owner had finished cleanup.

The transports retain explicit bounds:

| Wait | Shutdown bound |
|---|---|
| Native app IPC | Engine context reaches `DeliverFresh`; cancellation closes the connection. The client also sets a 20-second deadline. |
| Queue admission lock | Engine context interrupts the nonblocking lock/backoff loop. |
| Queue or other wake command, including fallback | Engine context reaches the subprocess; the ordinary two-hour ceiling is not a shutdown wait. Output-pipe drain is bounded by the existing ten-second grace. A cancelled owner starts no fallback. |
| Read-only queue probe | Its own one-second deadline plus 100 ms output-drain bound. |
| Session socket | Engine context and the existing five-second I/O deadline; dial also has a two-second bound. |
| Remote host reply | Engine cancellation ends the wait; an unconfirmed native outcome remains unknown. |
| App ownership and native open | Ownership IPC has its own 20-second deadline. Each native opener helper has a 20-second budget and one-second subprocess drain; these calls cannot wait indefinitely for the app. A fresh navigation fence refuses a new open after stopping. |

Shutdown tests enter through real sends and transport fixtures: both the first
delivery and its actual failed-command retry hold the app callback until release;
a native app that never answers is disconnected on cancellation; a blocked queue
executable is reaped before completion. A callback that deliberately ignores
cancellation is abandoned only at the ten-second cap, and cannot keep `Done`
from returning indefinitely.

## Layout

```
cmd/dibd        the daemon: MCP server, web board, supervision sweep
cmd/dibs         the CLI: board, doctor, probe, await, calibrate, admin

internal/core     the PURE state machine. No I/O, no clock, no goroutines.
internal/ledger   append-only hash-chained JSONL, fsync, replay
internal/engine   the single-writer loop; owns state, drives core, pushes notices
internal/mcp      the MCP surface: tools, resources, MCP Apps panel
internal/web      the operator's web board (server-rendered + SSE)
internal/ui       the terminal board
internal/assets   the design system shared by web and panel
internal/overlap  duplicate-work scoring: tier 0 (files+history), tier 2 (embeddings)
internal/liveness process forensics: is this spawned agent working, or stuck?
internal/paths    where data lives
internal/build    the one version string every surface reports
```

The dependency direction is strict: `core` knows about nothing, `engine` knows
about `core` and `ledger`, and the surfaces know about `engine`. Nothing flows
back up. If you find yourself wanting `core` to import something, the design is
telling you the logic belongs in `engine`.

## The path of a request

1. A surface (`internal/mcp`) decodes arguments and **authenticates**: the
   coordination secret for the machine, plus an agent token for anything
   agent-scoped.
2. It builds a `core.Op`.
3. `core.Admit` validates it. **This is the only place validation belongs.**
4. `engine` sends it through the writer loop.
5. `core.Apply` folds it into state. This is a *pure function* and must stay one.
6. `ledger` appends it and fsyncs.
7. The reply, plus any notices, go back out.

`Apply` returns decisions and events, without constructing a whole-board reply.
The live writer projects that view from the completed state for registration,
resume and checkpoints. Ordinary ledger replay and the background mail-history
fold still call the same `Apply`; neither requests a reply board. Projecting one
inside each historical register/checkpoint made fleet-sized allocation multiply
by the replay length, even though both callers discarded the result.

### The rule that catches people: validation goes in `Admit`, never `Apply`

`Apply` is the fold. Replay calls it on every op that was ever accepted,
including ops accepted by *older versions of the code*. So a rule added to
`Apply` is retroactive: the daemon starts refusing its own historical ledger and
will not boot. New rules go in `Admit`, which runs at ingress and never during
replay.

This has been got wrong more than once. If your change makes `Apply` return an
error under a new condition, it is almost certainly in the wrong place.

## What must stay true

These are invariants, not preferences. Each was learned expensively.

- **`state == fold(ledger)`.** Anything that makes replay produce a different
  board than the live one is a bug, even if both look fine.
- **Empty State slices carry no nil/empty meaning.** Gob erases that encoding
  bit. Public views and newly minted previews must agree for live, raw-replayed
  and snapshot-restored state; normalize projected copies, not all State on
  every operation. The provenance guard checks nil comparisons through aliases,
  helper arguments/returns and aggregate fields. Op, event and result slices
  keep their separate nil conventions. Historical preview encoders remain
  frozen; new prefixes and reader requirements identify canonical projections.
- **The writer loop never blocks.** No process scans, no network, no file reads
  inside it.
- **A serial is never reused and never goes backwards.**
- **Nothing acts on an agent's behalf.** Dibs reports. It will tell a parent its
  subagent is stuck and hand back the resume command; it will not run it. See
  [PHILOSOPHY.md](../PHILOSOPHY.md): this one is the product, not an
  implementation detail.
- **Ephemeral observations stay out of the ledger.** Which processes happen to be
  running is a fact about this machine right now; it does not survive a restart
  and should not. Child sessions and stall verdicts are in-memory.
- **A wrong answer is worse than none.** Attribution walks a ladder and records
  which rung it came from. If no rung matches, the answer is "unattributed": not
  a guess. A stall reported to the wrong parent is worse than one reported to
  nobody, because the agent that could act never hears it.

## Where the recurring bugs come from

Four classes, all of which have shipped here at least once. They are worth
knowing because they are the ones review does not catch.

**A. Built but unreachable.** Code that is present, correct, and wired to
nothing: a validator nobody invoked, a tool implemented but never declared, a
parameter agents were told about that no handler read, a threshold rung never
called from the classifier. Everything *looks* present, which is why reading the
diff does not find it. There are now machine checks for some shapes,
`schema_reach_test.go` parses the package to prove every advertised tool
parameter is actually read, and adding one for a shape not yet covered is a
genuinely valuable contribution.

**B. Tests that prove the wrong thing.** A thinking-state test that still passed
with the CPU signal deleted. A coverage gate that counted operations it never
exercised. A contrast test measuring the wrong pairs. The defence is mechanical:
**watch your test fail for the reason you think it fails**, before you believe
it.

**C. Threshold zeroing.** A config built from flags where an unset flag means
zero, and zero means "everything is stuck" or "nothing is" depending on the
comparison: silently disabling a check. Every config now layers over
`DefaultConfig()` and overlays field by field.

**D. Green suite over a broken surface.** 155 browser checks passed against a
board that was completely unreadable, because `light-dark()` had been used for a
number and a keyword, where it is only valid for colours, so it fell back to
`initial`. Visual assertions must assert something *painted*, not merely present.

## Coupling to look out for

The space end-to-end suite scores declarations against **this repository's own
git history**, which grows every time anyone commits. It therefore measures its
join bar at runtime rather than hardcoding one: a fixed threshold passes until
somebody makes a commit, then fails for a reason no contributor can act on. If
you add an assertion about an absolute score, it will rot. Assert the
*property*: above the bar joins, below it advises.

## Where it stops scaling, measured

The operator's target is hundreds of agents across machines. These are the
numbers, so the next person reaches for a data structure when one is needed
and not before (issue #42).

**Overlap search is linear in agents, and it runs on the writer loop.**
`State.overlapsFor` is O(agents × slots × dirs). Benchmarked with 40
repositories, 50 distinct refs and one dir per declaration:

| agents | per declaration |
|---|---|
| 100 | 108 µs |
| 1,000 | 1.72 ms |
| 5,000 | 6.91 ms |

Hundreds of agents are a rounding error. Thousands are not, and the reason is
not the complexity: `overlapsFor` is a `core` method, so it runs on the
single-writer loop, where every declaration blocks every other agent's mail,
claims and check-ins. At 5,000 agents and 100 declarations a second that is
roughly 70% of the loop in one function. Serialisation is the constraint
before the algorithm is.

**Where a prefix tree helps, and where it does not.** Paths, yes: containment
is compared agent by agent today, so it is the term that grows with the fleet,
and a radix tree over declared dirs and claims answers "who overlaps this
path" in the depth of the path rather than the size of the board. Refs, no:
objectives already go through a `want` map, O(1) per ref. Co-change scoring is
not a search at all: it is per declaration, independent of fleet size, and
already off the writer loop.

**The order, when the fleet gets there.** Indexes with no live agents are
already evicted (#40); that was the limit that actually bit, at seventeen
repositories rather than a thousand agents. Next is moving the overlap search
off the loop or making it incremental, which is what matters above ~1,000
agents. The radix tree over dirs and claims comes after that, when there is a
fleet large enough to measure the difference; building it now optimises a
term that is 108 µs.

**Cross-machine is a different problem.** Two clones of one project on two
laptops is not a search question. It needs a repository identity that
survives the machine, which `paths.Identify` already records (remote and root
commits), and a hub the agents share (`docs/NETWORK.md`). Partitioning by
machine would make it harder: the agents on one project across two laptops
are exactly the pair worth catching.

## Adding a tool

1. Declare it in `internal/mcp/tools.go`: name, description, JSON Schema. The
   description is the **only** thing an agent ever sees, so write it for a reader
   with no access to the code.
2. Add its arguments to `toolArgs`.
3. Handle it, and **read every parameter you declared**. A documented parameter
   no handler consumes is indistinguishable from a working one, from outside:
   the call succeeds and the effect silently does not happen.
   `TestEveryDeclaredParameterIsReadByAHandler` enforces this.
4. If it mutates, add the op to `core`: validation in `Admit`, fold in `Apply`.
5. Add it to the end-to-end suite, which drives a real daemon over real HTTP.
   The Go tests prove the state machine; the e2e proves the *wire*, which is
   where a field name not matching a JSON tag turns a recorded score into a zero
   and nobody notices until replay.

## Surfaces are not the same page

The MCP Apps panel and the web board share a design system
(`internal/assets`) but are deliberately different products. The panel is **one
agent's** own board and mailbox, authenticated by that agent's token, rendered in
a host's sandboxed iframe under a CSP with no external origins, so every asset
is inlined, and a stylesheet fetched over the network would fail closed and
silently. The web board is the **operator's** view over every agent and all mail,
behind proof that a human is here: Touch ID where the machine can check it, and
the admin password where it cannot.

The panel opens when somebody asks for it: the `board` tool is the only one
that declares it, and the `board` prompt is how a person asks. It used to ride
along on every call carrying board or mailbox state, which meant every turn.

They answer different questions for different readers. What they share is what a
agent, a message and an event *look* like.

## Protocol versions

Dibs targets **MCP 2026-07-28** (stateless core) and serves the legacy
**2025-11-25** path. Surveyed from harness sources on 2026-08-03, no shipping
host negotiates 2026-07-28: Codex tops out at 2025-11-25 with the newer version
behind an under-development flag, opencode at 2025-11-25, Gemini CLI at
2025-06-18, Hermes at 2025-03-26. The legacy path is therefore **load-bearing,
not vestigial**, and must not be removed on the assumption clients have moved
on. Deprecated features are guaranteed for at least twelve months from the
2026-07-28 publication.

Implemented from the stateless core: no-handshake operation, `server/discover`,
per-request version and identity, subscriptions on both paths, and cacheable
list results.

**The two version lists are deliberately disjoint.** `handshakeVersions` is what
`initialize` may negotiate; `modernVersions` holds `2026-07-28`, which retired
that handshake. They were one flat list, so `initialize` with `2026-07-28` was
echoed straight back: the server agreeing to a stateless contract over the path
that contract removed. The reference SDKs make the same split
(`HANDSHAKE_PROTOCOL_VERSIONS` / `MODERN_PROTOCOL_VERSIONS`), and
`TestHandshakeAndStatelessVersionsDoNotOverlap` keeps them apart.

**Cache hints are a permission, not just a hint.** `internal/mcp/caching.go`
stamps `ttlMs` and `cacheScope` on every result the spec requires. `ttlMs` being
wrong costs a stale read; `cacheScope` being wrong is a disclosure bug,
`"public"` tells shared gateways and proxies they may serve a response to a
caller in a *different authorization context*. So `dibs://inbox` is `private`
and everything identical-for-all-callers is `public`, and
`TestAPrivateMailboxIsNeverMarkedShareable` fails if that inverts.

A note on surveying this yourself: grepping for `2026-07-28` finds dates. The
first pass here reported Hermes as supporting it, on the strength of a match
that turned out to be a billing-cycle fixture in a subscription test
(`cycle_ends_at="2026-07-28"`). Read the context, and prefer the constant the
code actually negotiates with.
