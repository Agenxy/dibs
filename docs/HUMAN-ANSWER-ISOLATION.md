# Human-answer isolation

Design proposal for [#857](https://github.com/Agenxy/dibs/issues/857), 2026-12-26.
Source baseline: **`f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4` (0.0.49)**.
No implementation, installation or native qualification is claimed.

## Decision and scope

Recommend a **separate, human-only credential holder on joined Macs**, plus a
server-enforced split between coordination and human authority. First ship an
opt-in server policy that disables automatic human authority on an untrusted
agent device, retaining answers from a separate trusted seat. Do not elevate the
whole host bridge, and do not claim that moving one key fixes enrollment.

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
| Separate hub service | [system_service_plan.go:29–54][plan] prints a plan; it installs nothing. Protected startup checks mode/incident authority ([incident_startup.go:58–87][startup]). A genuinely separate UID, private storage and administrator-controlled binaries/authority supply the OS boundary; the plan or startup flag alone does not. This does not isolate joined-client credentials. |
| Joined files | [hosthuman.go:32–36][presenter] chooses `host-human.key`; [devicekey.go:24–85][device-key] reads/writes a serialized P-256 private key and signs without presence. [host_credentials.go:31–40][credential-reader] reads the separate `host.credential` ([credential.go:14–22][credential-name]). Private file modes do not distinguish same-UID processes. |
| Joined authority | [host_credentials.go:16–55][host-gate] admits human routes under the host credential. [humanapi.go:174–194][enroll] enrolls a supplied public key from that host principal; [humanapi.go:197–215][binding] binds it to the issuance generation. [humanapi.go:384–432][answer] accepts relay answers, with fresh signatures for privileged approvals. These prove device authority, not notifier identity or a click. |
| Existing native precedent | [native_human.go:39–50][attest] requires a local kernel audit token. [native_peer.swift.inc:9–37][peer] resolves the dynamic guest and checks a code requirement; ad-hoc images use a changing cdhash. Packaging defaults to ad-hoc signing unless overridden ([main.go:222–227][signing]). Reuse the mechanism, not an agent-writable expected executable or verifier. |

Risk priority is **high** for readable authority and unrestricted replacement
enrollment: direct unauthorized answers include privilege grants. A **high** design
risk is turning a privileged helper into an unrestricted signer/proxy. GUI takeover
remains a material residual; withholding a notice is an availability risk, not an
authorized answer. Existing browser/admin and legacy routes are separate doors
([SECURITY.md:98–114][other-doors]); they must not silently bypass the new policy.

## Two realistic options

### A. Human-only system helper — recommended for local one-click UX

```mermaid
flowchart LR
  A[Agent UID / wake bridge] -->|coordination only| H[Isolated hub]
  N[Genuine notifier / user UID] -->|audit-token IPC| C[Separate-UID human helper]
  C -->|human-only authority / verified HTTPS| H
  H -->|pending notice| C
  C -->|bounded presentation| N
```

The helper owns the human key, human-only issuance and sessions in private
service storage. Keep wake commands, harness paths and user configuration in
the ordinary bridge. The helper neither hosts agents nor executes their config.
Its administrator-controlled board origin, trust roots and peer policy cannot
come from that bridge. Verify the peer **in process**, from the kernel audit token
against a pinned signing requirement and approved installation location; never
trust UID, bundle identifier, PID or caller-supplied path alone. Reject obsolete
clients, debug/injection entitlements and untrusted plugins.

Expose only bounded pending-notice presentation and decisions, not key export,
arbitrary signing or general HTTP forwarding. The helper obtains the canonical
notice from the hub; bind each decision to that notice, its allowed choices,
current authority and freshness. Reject replay, changed context and already-settled
mail. No generic command-line or launch argument may submit a decision as the UI.
Keep existing generation revocation and single-final-answer semantics.

**The server must enforce the split.** Ordinary host credentials must be unable to
enroll, recover or use isolated human authority. Bootstrap the helper's public key
through a separate person-approved enrollment on a trusted answer surface, not a
self-asserted client flag or the readable coordination credential. Revoke the old
automatic keys and sessions at cutover. Server policy and minimum-reader fencing
must survive restart, replay, restore and downgrade; validate new operations at
admission, not retroactively in the fold. Audit every human entry point, including
legacy/browser recovery, before claiming complete coverage.

Setup is one guided ceremony: the person approves administrator installation of
the isolated service/storage and enables its background service in System Settings,
then confirms its board enrollment on the trusted surface. These may be distinct
OS and board approvals. Answers remain one click, without per-answer passwords or
Touch ID. No paid Apple account is assumed. A stable self-signed release identity,
kept only in protected release infrastructure, can anchor our own peer checks;
[Apple distinguishes that from subsystem trust][signing-doc].
[SMAppService registration is subject to approval][service-doc]. **Prompt-free
updates are a target, not a result**: stable code identity does not establish service
approval continuity. [Apple's update discussion][service-updates] also documents
re-registration/lifecycle uncertainty. Prefer SMAppService if qualified; otherwise
an explicitly administrator-installed LaunchDaemon requires an approved update
path. Prompt-free replacement of administrator-owned files would need a narrowly
scoped updater, additional work—not a promise derived from the signing certificate.

This stops file/protocol impersonation only when both custody and server policy
are deployed. It does not stop genuine-notifier control or root compromise.
Undo: revoke helper authority/sessions first, stop the exact service and remove
its owned artifacts. Preserve history and another answer route. Re-enabling the
old shared-UID authority is an explicit security downgrade, never uninstall fallback.

### B. Answer on a separate trusted seat — simplest immediate boundary

Disable automatic human authority on the agent device at the server; use an
existing authenticated board or relay on a separate trusted device with no
untrusted agents or shared credential storage. One enrollment/login, then one-click
answers there; no privileged helper installation or paid Apple account. Normal
client updates do not require installing a new local service. Local notifications
may remain informational, but cannot answer. This stops the scoped impersonation
without depending on same-UID app discrimination, at the cost of losing local
answer buttons and depending on another available device. It does not protect a
compromised trusted seat. Undo revokes that seat and explicitly enrolls a replacement;
it must not restore the agent device's old authority implicitly.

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

No native probe was run for this proposal. On this laptop, limit further work to
source inspection and isolated, unregistered throwaway identifiers/files with
fixture protocols. No production bundle identifier, running-board traffic,
Keychain/trust changes, notifications, service registration, installation or admin
prompt. Such fixtures can test policy/admission and bounded IPC behavior; they
cannot prove cross-UID custody or native install/update UX.

Qualification needs a separately authorized disposable Mac environment: measure
initial prompts and ownership; genuine notifier success versus ordinary/wrongly
signed clients refused; no credential/session leakage; production-entry tests for
enrollment, answers, revocation, alternate routes and old-reader refusal. Demonstrate
each regression control fails on the prior behavior. Then use two independently
built versions with one signer: update helper/notifier, restart/reboot, move or
replace the bundle, disable service, roll back, rotate signer, recover and uninstall.
Record prompt counts and refusal states; repeat on supported macOS versions.
Prove prompt-free ordinary updates before advertising them. No native result may
be inferred from a green fixture or a successful code-signature check.

First independently shippable change: server-side opt-in automatic-human disable,
old-key/session revocation, durable downgrade fence, clear doctor/UI status and
verified trusted-seat fallback; coordination and wakes continue. Next qualify A's
installer/signing/update contract, then implement its narrow transport/presenter.
Rough planning size, not a measured estimate: 400–800 production lines for policy,
enrollment/revocation/migration; 800–1,600 for helper/IPC/lifecycle; 200–500 for
presenter/status integration, plus comparable test effort and packaging/docs.
A privileged updater would add scope. Architect and independent review precede
implementation approval; no production cutover is authorized by this document.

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
[attest]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/cmd/dibd/native_human.go#L39-L50
[peer]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/internal/notify/app/native_peer.swift.inc#L9-L37
[signing]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/tools/appbundle/main.go#L222-L227
[other-doors]: https://github.com/Agenxy/dibs/blob/f1f16230cee8bfe96e756df8e8ba253b7a0c9fc4/SECURITY.md#L98-L114
[accessibility]: https://support.apple.com/guide/mac-help/allow-accessibility-apps-to-access-your-mac-mh43185/mac
[signing-doc]: https://developer.apple.com/library/archive/technotes/tn2206/_index.html
[service-doc]: https://developer.apple.com/documentation/servicemanagement/smappservice
[service-updates]: https://developer.apple.com/forums/thread/783539
[polkit]: https://www.freedesktop.org/software/polkit/docs/latest/polkit.8
[yama]: https://www.kernel.org/doc/html/latest/admin-guide/LSM/Yama.html
[issue]: https://github.com/Agenxy/dibs/issues/857
