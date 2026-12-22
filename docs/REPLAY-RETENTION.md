# Recorded fold-policy inputs (#901)

Current admission configuration is not historical evidence. A snapshot retains
the state produced by the original policy, while replaying an old prefix with
different limits can silently retain a different set of records. Overlaying
current limits after loading a snapshot is still necessary: new requests must
use today's policy, not the policy of the last compaction.

New dropping operations therefore carry fixed-size `retention_inputs`, stamped
by the writer immediately before the reader fence and fold. Replay uses those
inputs without mutating `State.Limits`. These are effective limits, not victim
lists. Selection order and eligibility remain the existing deterministic rules.

## Drop-path inventory

This inventory includes indirect calls, not only literal `s.Limits` reads.

| Fold path | Inputs and disposition |
| --- | --- |
| Post and space merge (`channel.go`, `posts.go`) | `PostRetention` recorded as `post_cap`; merging carries and trims source history with the same recorded cap. |
| Send (`apply.go`, `mailbox_capacity.go`) | `MaxMailboxDepth` recorded as `mailbox_cap`; both legacy-style and unread-budget displacement use it. |
| Derived sends | Every outer `SendsMessage` op is stamped, including service notify, linked inbound mail, project/leave notices, stalled-work notices, Claude relay and finished-wake notices. Newly constructed inner send ops carry the outer policy. Admission's displacement probe still uses current limits. |
| Sweep lifecycle (`sweep.go`) | `StaleGrace`, `DormancyMax`, `ClaimLease`, `ClaimMaxLife` recorded on the sweep. |
| Sweep history GC | `ConsumedRetention`, `TerminalRetention`, `AnnouncementRetention`, `ArchiveRetention`, `DedupWindow`, `DedupPerAgent` recorded on the sweep. |
| Sweep blob GC (`blobs.go`) | `BlobTTL`, `BlobGraceWindow`, `BlobStoreBytes` recorded on the sweep. `BlobMaxAge` was already recorded separately on `Op`. |
| Put blob (`blob_admission.go`, `blobs.go`) | Already recorded in `BlobAdmission`: `BlobStoreBytes`, `MaxBlobSize`, `PerAgentBlobBytes`, `BlobTTL`, `BlobGraceWindow`, evaluation time. Unchanged by this work. |

Constants such as task TTL, settled contact retention and restart-notice caps
are not configured `Limits` reads; they are unchanged. Liveness probe and
lease-lapse verdicts are already recorded on sweep ops. Registration
displacement is already an explicit recorded decision. This change does not
relax quotas, mailbox admission, retention eligibility or deletion order.

## Non-drop decisions and remaining current reads

Non-drop policy has its own fixed-size `fold_inputs` carrier. The writer
overwrites it before the size check, reader fence and fold. It never trusts a
caller-supplied deadline policy or mutates `State.Limits` temporarily.

| Read or caller family | Classification |
| --- | --- |
| `finishSend`: `DefaultDeadline`, `MaxDeadline`, `MaxDeadlineDormant` | Recorded as the send policy, including deferred first-awareness windows and the never-delivered deadline. Constructed inner sends carry the outer policy. |
| Linked receipt: `MaxDeadlineDormant` | Recorded as `linked_deadline_ns`; a receipt starts the same historical response clock. |
| `contactStillNeeded`: `MaxMailboxDepth` | No new capacity choice: completed adoption has already moved all readable/durable source mail before checking a contact. Admitted legacy-full and unread-full contact fixtures prove zero remaining source debt and identical complete state/events/results at positive caps 1 and 8, through both direct and approved-request routes. Retain the old comparison for historical legacy control/debt records; no new carrier for this already-empty current transfer. |
| `applyRegister`: `AgentTTL` | Recorded as `register_ttl_ns`; replay cannot reinterpret a ledgered reattachment as a response-loss no-op. Ingress voucher checks still use current policy. |
| `sleepingNote`: `ArchiveRetention` | Explicit reply-only presentation boundary: the test compares complete stored state and replay-produced events and proves only the returned note changes. Keep today's wording policy. If this text ever enters state or events, remove the exception and record its input. |
| `MailboxCapacity` and board warnings | Current-policy presentation. Depth is counted independently of the configured warning threshold. Its uses in admission stay current; the displacement fold uses recorded caps. |
| `admit*`, `Admit*`, `check*` ingress functions | Current-policy validation only, not called by replay. Includes body/name/id/attachment sizes, agent/slot/claim/mailbox/accepted-debt capacities, service/project/link/recovery/announcement inputs. |
| `InheritedDeclarationLimit` and recovery history capacity | Ingress rejects excess inherited declarations; the fold does not trim them. |
| Full-board capacity/planning | Ingress resolves the recorded displacement; replay does not choose a new victim using current capacities. |
| `NewState` / writer planners | Configuration initialization or pre-fold policy capture, not historical replay decisions. |

`TestApplyPathCannotReadUnrecordedLimits` type-checks the production package and
walks references from `State.Apply`, including indirect helpers, callbacks,
method values and package-level function aliases. Typed `State.Limits` reads
and whole-policy escapes must sit behind a short explicit function/field/count
boundary. Nil-carrier legacy fallbacks and the two explained boundaries above
are named, documented and counted; adding another field inside one of those
functions is not exempt. Synthetic positive and mutation controls distinguish
unreachable readers, direct/indirect reads, receiver aliases, method values,
global callback aliases and an extra field in a documented boundary.

Pure mailbox counting is separated from the current-policy presentation
projection. Fold paths that need depth do not reach the warning thresholds.
Recorded sweep/blob helpers build policy solely from the op; they only copy
current limits on the explicit nil-carrier legacy path.

## Compatibility and evidence boundaries

- Nil carriers retain the exact legacy fold, including its known dependence on
  current limits. No old operations or snapshots are rewritten or reinterpreted.
- Engine startup records `recorded-retention-inputs/v1` once, before serving
  requests, including on an empty board. Maintenance also carries new policy,
  so deferring this boundary until the first quiet sweep made serial comparisons
  depend on timer scheduling. A restarted, already-fenced board adds no second
  marker. Per-op fencing remains a backstop for writer paths outside `Run`.
  The requirement survives compaction in
  `RequiredFeatures` and the snapshot header, including after all original
  feature-bearing operations have left the tail. Older readers must refuse
  with upgrade guidance rather than half-read the new policy.
- `recorded-fold-inputs/v1` is a distinct requirement, also durable at startup.
  A retention-only reader must refuse it before ignoring `fold_inputs`; the
  snapshot header retains it after complete compaction. Binary-only rollback
  cannot reopen the updated board with that older reader either.
- Tests preserve explicit old-format divergence, exercise every sweep field in
  both policy directions with a legacy negative control, compare complete
  JSON-visible historical state under lower/same/higher drop limits, and drive
  real default-window compaction with a nonempty tail.
- The engine test enters through ordinary `Do` calls and the daemon sweep. It
  checks the pre-effect marker, actual trims/displacement, caller-policy
  replacement, and replay of the writer's serialized operations.
- A first-request barrier test proves exactly one startup marker, stable quiet
  sweeps and no duplicate marker after replay/restart. Refusal tests keep their
  original wall-clock waits and exact serial/byte assertions; a real stdio
  transport counter independently rejects forwarded registration on a busy
  credential-cache refusal.
- An optional independent predecessor executable test checks an accepted old
  ledger, refusal of the new raw ledger, and refusal after native compaction,
  with unchanged persistence bytes. Set `DIBS_TEST_RETENTION_OLD_DAEMON` to an
  independently built, unmodified pre-retention daemon to run it.
- The separate non-drop executable control takes an independently built #908
  daemon through `DIBS_TEST_FOLD_OLD_DAEMON`, with an accepted retention-only
  prefix followed by refusal of the new raw ledger and fully compacted snapshot.
- Non-drop tests first fail behaviourally against unchanged production code,
  then compare both written/current policy directions. The production writer
  test checks forged policy replacement and serialized replay. Native encrypted
  history includes actual linked receipts from an admitted receiving fold and
  an appended TTL-sensitive reattachment, then default-window compaction with
  a nonempty recent tail. Both empty and pending linked queues are retained in
  the probe. The empty queue's `Pending` field alone compares nil and empty as
  equivalent, backed by equal Board/admin JSON and equal next-fold state,
  results and events; no other field is excluded or normalized. A separate
  canonical-collections change addresses observable gob shape loss in other
  fields (including Board session aliases), not claimed fixed here.

Post and terminal retention are safety defaults, not TOML preferences. Blob
store size is an exposed setting. Tests distinguish those scopes explicitly.
These are source/fixture guarantees, not an installed-board migration claim.
