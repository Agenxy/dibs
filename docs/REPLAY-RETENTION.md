# Recorded drop-policy inputs (#901)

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

## Remaining reads: not drop decisions

The approved follow-up is separate because these do not delete retained data.
They are not claimed fixed by this PR.

| Read or caller family | Classification |
| --- | --- |
| `finishSend`: `DefaultDeadline`, `MaxDeadline`, `MaxDeadlineDormant` | Persisted response-window/deadline computation; follow-up must record effective inputs. |
| Linked receipt: `MaxDeadlineDormant` | Persisted linked-mail deadline; follow-up. |
| `contactStillNeeded`: `MaxMailboxDepth` | Completed-adoption contact resolution; follow-up. |
| `isLiveRegisterRetry`: `AgentTTL` | Registration retry/reattach selection; follow-up audit. |
| `sleepingNote`: `ArchiveRetention` | Caller-facing explanation, not a data-drop decision; distinguish returned text from persisted state in follow-up. |
| `MailboxCapacity` and board warnings | Current-policy presentation. Depth is counted independently of the configured warning threshold. Its uses in admission stay current; the displacement fold uses recorded caps. |
| `admit*`, `Admit*`, `check*` ingress functions | Current-policy validation only, not called by replay. Includes body/name/id/attachment sizes, agent/slot/claim/mailbox/accepted-debt capacities, service/project/link/recovery/announcement inputs. |
| `InheritedDeclarationLimit` and recovery history capacity | Ingress rejects excess inherited declarations; the fold does not trim them. |
| Full-board capacity/planning | Ingress resolves the recorded displacement; replay does not choose a new victim using current capacities. |
| `NewState` / writer planners | Configuration initialization or pre-fold policy capture, not historical replay decisions. |

The follow-up will add a static guard for Apply-reachable limit reads, with a
short explicit allowlist for nil-carrier legacy fallbacks. This PR does not
claim whole-state independence from changes to the remaining non-drop inputs.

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

Post and terminal retention are safety defaults, not TOML preferences. Blob
store size is an exposed setting. Tests distinguish those scopes explicitly.
These are source/fixture guarantees, not an installed-board migration claim.
