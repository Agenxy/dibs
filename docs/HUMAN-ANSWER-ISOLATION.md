# Human-answer isolation

Design proposal for [#857](https://github.com/Agenxy/dibs/issues/857), revised 2026-12-26
after independent review. Target policy below is proposed, not current behavior.
Source baseline: **`f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4` (0.0.49)**.
No implementation, installation or native qualification is claimed.

## Decision and scope

Recommend a **separate, human-only credential holder on joined Macs**, plus a
server-enforced split between coordination and human authority. First ship an
opt-in, all-surface admission policy, independent trusted-seat enrollment and
revocation together. Disabling automatic host keys alone does **not** stop
impersonation. Until the complete matrix and runtime controls below pass,
Dibs must report protection **UNKNOWN**, not enabled or qualified.

The attacker can execute arbitrary code and read/write files as the person's OS
user, including speaking documented protocols. Required protection: that alone
must yield neither human private credentials nor a person-accepted answer.
Assets are answer integrity, privileged approvals, human credentials, and their
revocation/audit history. Root/kernel compromise and release-signing-key theft
are excluded. Assumptions were confirmed with the requester before this design.

**Verified process is not verified physical click.** Taking over the genuine
notifier, including clicking it through GUI automation, is outside this guarantee.
[Accessibility control requires an explicit grant][accessibility]; automation-enabled
harnesses may already have it. Actual fleet grants are **unknown**, not inspected.
Minimize those grants, harden the notifier against injection/debugging, and show
an enduring per-answer receipt with request context, choice and answering device.
That improves visibility, not proof of intent.

## Current system and evidence

All file:line links below are pinned to the baseline, not moving main.

| Boundary today | Repository evidence and consequence |
|---|---|
| Hub files | [SECURITY.md:26–39][hub-files] explicitly excludes same-UID isolation: local secret, tokens and ledger key are accessible. Human registries are `human-keys.json` and `host-human-keys.json` ([humankey.go:57–80][registries]); `admin.hash` is reread from the board directory ([guard.go:137–149][admin]). An agent sharing this custody can alter authority, not just call an API. |
| Joined files | [hosthuman.go:32–36][presenter] chooses `host-human.key`; [devicekey.go:24–85][device-key] reads/writes a serialized P-256 private key and signs without presence. [host_credentials.go:31–40][credential-reader] reads the separate `host.credential` ([credential.go:14–22][credential-name]). Private file modes do not distinguish same-UID processes. |
| Joined authority | [host_credentials.go:16–55][host-gate] admits human routes under the host credential. [humanapi.go:174–194][enroll] enrolls a supplied public key from that host principal; [humanapi.go:197–215][binding] binds it to the issuance generation. [humanapi.go:384–432][answer] accepts relay answers, with fresh signatures for privileged approvals. These prove device authority, not notifier identity or a click. |
| Other authority doors | [act.go:75–148][web-act] submits ordinary human-token ops; [guard.go:405–455][web-auth] accepts cookie/page-key or local-secret/admin-password combinations; [guard.go:611–674][bootstrap] issues/redeems browser bootstrap tokens. [human.go:125–141][panel] returns a human bearer to the panel. Browser profiles, cookies and local storage on the agent's Mac count as readable, not independent authority. |
| Native precedent | [native_human.go:27–50][attest] mounts native message/answer/media/upload/device routes. [native_devices.go:107–169][devices] grants/revokes phone keys outside relay enrollment. [native_peer.swift.inc:9–37][peer] checks dynamic guest identity; ad-hoc images use a changing cdhash. Packaging defaults to ad-hoc ([main.go:222–227][signing]). App identity alone is not a new trusted-seat enrollment. |

**Server move:** [system_service_plan.go:29–54][plan] prints a plan, not an install.
A separate service UID, private storage and administrator-controlled binaries and
custody improve where board data is kept. Protected startup checks mode/incident
authority ([incident_startup.go:58–87][startup]); neither it nor moving the server
solves joined-device impersonation. A joined Mac receives **no new human
authority** from that move. Isolation still requires the policy below.

Readable authority and replacement enrollment are **high** priority: likelihood
is high under this attacker model and impact includes privilege grants. An
unrestricted privileged signer/proxy would preserve that risk. GUI takeover is
residual; withholding a notice affects availability, not answer authority.

## One admission rule, every authority path

Propose one pure `core` admission decision for human authority. All person-attributed
operations, including ordinary MCP ops using the human token, require a current,
independently enrolled principal and action-specific proof. Apply it beneath HTTP,
MCP, native and internal engine entry points, not as separate route allowlists.
Current ingress is [State.Admit:25–80][admit]; the writer already strips asserted
authority ([engine.go:463–485][ingress]). The engine validates signatures/kernel
evidence outside core and supplies bounded verified facts, never caller-declared
trust. Core performs no I/O; replay folds recorded facts without re-verification.

Bring enrollment, delegation, session extension, policy changes and revocation
into that same serialized admission transaction before any credential/store side
effect. Migrate public authority records into replayable policy state; old JSON
stores cannot authorize protected mode independently. Handle [relay][relay-engine],
[native][native-engine] and [web][web-act] writers alike. No helper, cookie,
`HostAdmin` flag or human token bypasses the decision. Old admin passwords,
magic links, `human_unlock` and cached bearer sessions cannot bootstrap protected
authority, even on an otherwise trusted device.

The following is the **target protected-mode matrix**, not a claim about f1.
Columns identify authenticated principals, never a hostname, IP or user-supplied
label: **C** coordination-only host; **H** enrolled helper; **T** trusted phone or
browser presenting its independent proof; **L** legacy client/credential;
**U** absent, stale, unverifiable or old-format source identity. A browser with
only cookies/page keys is U, including one on the agent's Mac.

`A` = allowed only with current action-bound proof; `A_E` additionally requires
explicit enrollment/admin delegation, not ordinary answer authority; `A_C` keeps
existing coordination authorization **and transport restrictions**, never human
authority; `R` = refused.
Each cell names a planned regression case `Tnn-column`: exercise the real surface
plus its shared admission path. Refusal cases must fail if that rule is removed;
allowed cases must fail if the required capability is denied. Conditional A_E/A_C
cases test permission present/absent. R also asserts no answer, minted authority
or state change; A verifies the intended result. Runtime controls are not yet implemented.

**Stage-one coverage split:** Part A supplies only the pure principal/decision
model and its core matrix. It has no runtime caller, activation setting, recorded
field or effect on existing answers. Parts B/C must supply OFF-mode real-entry
compatibility (including exact errors) and existing-surface refusal/mutation
controls. Every allowed helper/seat cell here is a **synthetic decision case**,
not enrollment or native proof; real positives await delivery change 2 (seat)
or the later Option A helper. The deferred rows below must not be counted as
real-surface passes. No protection is claimed by any of Part A alone.

| Operation / current entry point | C | H | T | L | U |
|---|---|---|---|---|---|
| Old automatic host enrollment [humanapi:174–194][enroll] | R·01 | R·01 | R·01 | R·01 | R·01 |
| Old admin-password relay enrollment [humanapi:149–171][manual-enroll] | R·02 | R·02 | R·02 | R·02 | R·02 |
| New independently approved seat enrollment/replacement, policy/delegation changes. **Deferred real surface: delivery change 2, independent enrollment.** | R·03 | A_E·03 | A_E·03 | R·03 | R·03 |
| Relay challenge/session/renewal [humanapi:218–300][sessions] | R·04 | A·04 | A·04 | R·04 | R·04 |
| Relay answer/comment and privileged approval [humanapi:384–432][answer] | R·05 | A·05 | A·05 | R·05 | R·05 |
| Native message/media/upload/read scope [native_human:27–35][attest] | R·06 | A·06 | R·06 | R·06 | R·06 |
| Native answer [native_human:102–129][native-answer] | R·07 | A·07 | R·07 | R·07 | R·07 |
| Native devices grant/list/revoke [native_devices:107–169][devices] | R·08 | A_E·08 | R·08 | R·08 | R·08 |
| Browser/board human actions, messages, ordinary human-token MCP ops [act:75–148][web-act], [panel][panel] | R·09 | A·09 | A·09 | R·09 | R·09 |
| Old browser/password/presence bootstrap and panel bearer export [guard][bootstrap], [human_unlock][panel] | R·10 | R·10 | R·10 | R·10 | R·10 |
| Host credential issue/rotate/revoke [host_credentials:114–215][issue-host] | A_C·11 | A_E·11 | A_E·11 | R·11 | R·11 |
| Agent invitation issue/use [invites/service:65–110][invites]; human-issued invitations [inviteapi:13–37][human-invites] | A_C·12 | A_E·12 | A_E·12 | R·12 | R·12 |
| Agent credential/mailbox recovery, alias/merge/resume [recovery:171–203][recovery] | A_C·13 | A_E·13 | A_E·13 | R·13 | R·13 |
| New human-key/session revocation and lost-seat replacement. **Deferred real surface: delivery change 2, independent lost-seat recovery.** | R·14 | A_E·14 | A_E·14 | R·14 | R·14 |
| Restore/import without independent custody [incident_restore:31–50][restore]. **Deferred T15-K real surface: delivery change 3, offline human-policy custody.** | R·15 | R·15 | R·15 | R·15 | R·15 |
| Restart/downgrade/rollback cannot lower policy [startup][startup], [rollback:180–192][rollback]. **Deferred real surface: delivery change 3, actual old-reader/backup floor.** | R·16 | R·16 | R·16 | R·16 | R·16 |
| Other human administration: permissions, desktop approvals, links and credential exports [main.go:637][links], [desktop_approval:16–29][desktop-approval] | R·17 | A_E·17 | A_E·17 | R·17 | R·17 |

Rows 06–08 are local native operations: T uses the equivalent signed network
operation, not a fabricated kernel identity. Row 09 covers all person-attributed
writes, not just replies. Rows 11–13 never convert coordination grants, invitations,
recovered aliases, human-row credentials or staff roles into trusted-seat enrollment.
Human administration requires E proof. A legacy agent may still coordinate after
normal authentication as C; L here means trying to exercise human authority with
old proof. Missing source identity always refuses human actions; it is not repaired
by a claimed host name or a readable admin credential.

Rows 15–16 refuse unproved restore or **lowering the floor** for every online
principal. Offline custody K is a separate trust root, not a helper/password API;
T15-K must allow an authorized restore preserving the floor and reject a stale
or missing recovery grant. K retains a monotonic policy floor **outside rollbackable
backups**. Persist protected generation, revoked issuances and minimum reader in
ledger/snapshot plus that custody fence. Before listening, restart/import/restore reconcile both;
pre-policy backups require explicit migration and authority revocation, never
default-allow. Test actual old binaries refuse before serving, including a cold
old backup, not just an unknown field. Administrator-owned service/update policy
must reject an older executable; no same-UID switch can turn protection off.
Unknown custody/floor refuses human authority. Coordination remains available only
where its existing reader/startup safety allows it.

## Two realistic options

### A. Human-only system helper: recommended for local one-click UX

```mermaid
flowchart LR
  A["Agent UID and browser"] -->|coordination only| H["Isolated hub admission"]
  N["Genuine notifier"] -->|kernel authenticated IPC| C["Separate UID helper"]
  C -->|verified proof over HTTPS| H
  T["Independent trusted phone"] -->|exact decision proof| H
  K["Offline recovery custody"] -->|policy floor and enrollment| H
```

The helper owns human credentials/sessions in private service storage. Keep
wake execution and user configuration in the ordinary bridge. Administrator-owned
origin, trust roots and peer policy cannot come from it. Verify the notifier **in
process**, using the kernel audit token, pinned signing requirement and approved
installation location, not UID, bundle ID or caller-supplied paths. Reject obsolete
clients, debugging/injection entitlements and untrusted plugins.

Expose bounded canonical-notice presentation and exact decisions, not key export,
arbitrary signing or HTTP forwarding. Use the phone's action-binding requirements
below. No generic launch argument may submit a decision as the UI.

Setup is one guided ceremony: the person approves administrator installation of
the isolated service/storage and enables its background service in System Settings,
then confirms its board enrollment using independent authority below. These are distinct
OS and board approvals. Answers remain one click, without per-answer passwords or
Touch ID. No paid Apple account is assumed. A stable self-signed release identity
held only in protected release infrastructure can anchor our checks, not establish
[subsystem trust][signing-doc]. [SMAppService needs approval][service-doc];
**prompt-free updates are unmeasured**, including [re-registration][service-updates].
Prefer it if qualified; an administrator-installed LaunchDaemon is the fallback.
Prompt-free replacement of protected files needs a separately qualified narrow
updater, not just a stable certificate.

A needs both custody and server policy; it does not stop genuine-notifier control
or root compromise. Undo revokes helper authority/sessions, stops the exact service
and removes its artifacts; retain history and another answer route. Never restore
shared-UID authority as uninstall fallback.

### B. Answer on a separate trusted seat: simplest immediate boundary

Use a phone without agents, with its own non-exportable signing key (for example
[Secure Enclave signing][phone-key]), app-only device-bound storage, no cloud/keychain
sync or backup migration, and no private key/session export to the Mac. Unlocking
the phone normally may be required; answering must not add per-answer biometric
or password prompts. The app renders the canonical current question and choices
obtained directly over authenticated HTTPS. One deliberate tap signs a fresh
server challenge bound to board, policy generation, enrolled key, exact question
content/version, choice, reply/attachment digest and expiry. Require this for
**every** answer, not only privilege grants; atomically check proof, pending state
and one-use freshness at admission. A cookie or earlier signed session is insufficient.

Initial enrollment cannot be authorized by anything on the agent's Mac: no host
credential, browser profile/cookie/page key, local secret or admin password.
Bootstrap from a person-operated **isolated server console** under independent
administrative custody, or a previously enrolled seat with E delegation. In the
first case the person approves a new protected root/policy at that console,
then pairs the phone directly with it using a bounded single-use enrollment
context binding the board trust anchor, phone public key and policy generation.
Both trusted displays confirm the pairing; the Mac is neither relay nor approver.
The console/recovery credential must never have lived on that Mac. Without it
there is **no secure bootstrap**: report UNKNOWN, not password fallback. Proposed
T03-K tests must enter through the offline enrollment command, refusing Mac-derived
credentials. This is not existing Mac-mediated enrollment under a new label.

An independently enrolled phone may approve helper enrollment explicitly, with
the helper key generated in isolated storage; being an answer seat does not
automatically grant E. A browser is a presentation surface only: it needs a
qualified helper or phone's exact-action proof; browser state alone never promotes
it to T. On the agent Mac it is read-only for human actions unless a decision
is independently confirmed on the phone. No reusable human bearer returns to it.

At protected cutover, revoke that computer's automatic/legacy human keys, human
tokens, browser bootstrap links, cookies/page-key sessions and grants derived from
them; rotate issuances and reject new enrollment. Any old authority whose source
cannot be proved is revoked globally, not retained as an exception; trusted seats
re-enroll independently. Retire old admin secrets as human-authority mechanisms.
Current coordination credentials may stay, scoped to coordination. Revocation
must close live streams/sessions and invalidate in-flight decisions under the writer.

Lost phone: use another independently enrolled E seat or the offline console and
separately held recovery authority to revoke its key/sessions, advance the floor
and enroll a newly generated replacement key. No phone secrets sync back to the
Mac, and no Mac password, SMS/email recovery or old backup restores this authority.
Without independent authority, human actions remain unavailable until offline
recovery. Undo requires the same independent approval and fencing.

B avoids a local service install and preserves one-tap **phone** answers, losing
local buttons and requiring another device. Phone compromise remains outside its
protection. Updates need no Mac service install; key continuity, free-account app
provisioning and one-tap behavior still need native qualification.

For Linux, B is the first protected mode. A Unix peer UID or a broad polkit grant
is not app identity; [polkit authorizes subjects][polkit], while same-UID process
integrity also depends on platform policy such as [Yama][yama]. Qualify a future
Linux presenter boundary separately. **Opt in**: do not silently remove currently
working Linux answers. Explain unavailable local buttons and confirm the alternate
route before enabling protection.

## Measurement, delivery and acceptance

The [#857 measurements][issue] already rule out two claimed shortcuts: an
unprovisioned data-protection keychain, and a legacy login-keychain ACL whose
partition identity breaks on rebuild. They are not solved options here.

No native probe was run. On this laptop: source/synthetic fixture work only, with
unregistered throwaway identifiers/files; no production bundle ID, running-board
experiment, Keychain/trust change, notification, registration, install or admin
prompt. Fixtures cannot qualify cross-UID custody or native UX.

Qualification needs a separately authorized disposable Mac/phone environment: measure
initial prompts and ownership; genuine notifier success versus ordinary/wrongly
signed clients refused; no credential/session leakage; production-entry tests for
every matrix cell, independent enrollment, exact-action proof, revocation and
concurrent/in-flight rejection. Copy only synthetic browser/bearer state between
fixture principals; it must confer no human authority. Demonstrate refusal controls
fail with their rule removed and old permissive surfaces fail on the baseline.
Prove a **real trusted-seat answer** still succeeds. Restart, restore a pre-policy
backup and attempt actual downgrade/rollback; all preserve the floor and source
refusals before protection can be reported qualified. Then use two independently
built versions with one signer: update helper/notifier, restart/reboot, move or
replace the bundle, disable service, roll back, rotate signer, recover and uninstall.
Record prompt counts and refusal states; repeat on supported macOS versions.
Prove prompt-free ordinary updates before advertising them. No native result may
be inferred from a green fixture or a successful code-signature check.

Split the first step into separately reviewable changes, **none alone advertised
as stopping impersonation**:

1. Shared admission/principal model and the full all-surface matrix fixtures;
   separately review A (pure model, no runtime effect), B (existing entry plumbing
   and OFF-mode compatibility), C (existing-surface refusals and negative controls).
2. Independent console/seat enrollment, phone exact-decision proof, explicit
   delegation, lost-seat recovery and the real one-tap positive control.
3. Atomic cutover/revocation, durable policy/custody floor, restart/restore/old-reader
   controls, then opt-in migration and honest doctor/UI state.

**Open activation item:** retain the current panel's human bearer while OFF in
stage one: [board_app.html:1594–1607][panel-store] stores `human_unlock`'s returned
token and [1638–1644][panel-act] uses it for ordinary tool calls. Removing it now
breaks that workflow. Its removal/replacement must precede any protected-mode
activation; no panel bearer is independent trusted-seat proof.

These may merge disabled or with UNKNOWN status; only the complete package and
acceptance evidence qualify protection. Waking and ordinary coordination remain
unchanged, subject to existing safety checks. Mac helper A is a later independent
delivery after installer/signing/update measurements. New rough production size:
800–1,400 lines for admission/all-surface plumbing; 700–1,300 for independent
enrollment/phone/recovery; 600–1,100 for custody/cutover/status; 800–1,600 for the
later helper, plus at least comparable tests and packaging/docs. This replaces
the earlier underestimate; a privileged updater adds scope. No implementation or
production cutover is authorized by this document.

[hub-files]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/SECURITY.md#L26-L39
[registries]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/humankey/humankey.go#L57-L80
[admin]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/guard.go#L137-L149
[plan]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibs/system_service_plan.go#L29-L54
[startup]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/incident_startup.go#L58-L87
[presenter]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibs/hosthuman.go#L32-L36
[device-key]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibs/devicekey.go#L24-L85
[credential-reader]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibs/host_credentials.go#L31-L40
[credential-name]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/hostauth/credential.go#L14-L22
[host-gate]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/host_credentials.go#L16-L55
[enroll]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/humanapi.go#L174-L194
[binding]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/humanapi.go#L197-L215
[answer]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/humanapi.go#L384-L432
[attest]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/native_human.go#L27-L50
[peer]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/notify/app/native_peer.swift.inc#L9-L37
[signing]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/tools/appbundle/main.go#L222-L227
[accessibility]: https://support.apple.com/guide/mac-help/allow-accessibility-apps-to-access-your-mac-mh43185/mac
[signing-doc]: https://developer.apple.com/library/archive/technotes/tn2206/_index.html
[service-doc]: https://developer.apple.com/documentation/servicemanagement/smappservice
[service-updates]: https://developer.apple.com/forums/thread/783539
[polkit]: https://www.freedesktop.org/software/polkit/docs/latest/polkit.8
[yama]: https://www.kernel.org/doc/html/latest/admin-guide/LSM/Yama.html
[issue]: https://github.com/Agenxy/dibs/issues/857
[web-act]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/web/act.go#L75-L148
[web-auth]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/guard.go#L405-L455
[bootstrap]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/guard.go#L611-L674
[panel]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/mcp/human.go#L125-L141
[devices]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/native_devices.go#L107-L169
[admit]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/core/admit.go#L25-L80
[ingress]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/engine/engine.go#L463-L485
[relay-engine]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/engine/humanrelay.go#L240-L302
[native-engine]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/engine/native_human.go#L119-L155
[manual-enroll]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/humanapi.go#L149-L171
[sessions]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/humanapi.go#L218-L300
[native-answer]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/native_human.go#L102-L129
[issue-host]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/engine/host_credentials.go#L114-L215
[invites]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/invites/service.go#L65-L110
[human-invites]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/inviteapi.go#L13-L37
[recovery]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/core/recovery.go#L171-L203
[restore]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/incident_restore.go#L31-L50
[rollback]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/boardbackup/rollback.go#L180-L192
[phone-key]: https://developer.apple.com/documentation/cryptokit/secureenclave/p256/signing/privatekey
[links]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/main.go#L637
[desktop-approval]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/desktop_approval.go#L16-L29
[panel-store]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/mcp/board_app.html#L1594-L1607
[panel-act]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/mcp/board_app.html#L1638-L1644
