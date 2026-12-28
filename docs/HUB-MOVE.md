# Move a hub, keep one writer, and be able to return

This is an operator runbook, not permission to move a board. Fill in the
placeholders privately, name the person doing each step, and rehearse before
the maintenance window. No real hostnames, account names, credentials or
addresses belong in this public file.

On macOS, a hub can use the **logged-in board account** and the Dibs.app service
described in the per-user procedure below. A dedicated non-admin boot service
has a separate procedure in
[System service under a dedicated account](#system-service-under-a-dedicated-account).
Choose the mode explicitly. Never combine its system supervisor with the
per-user commands below. Source support is not a qualified installation or
permission to move a real board. First qualify the chosen mode on a disposable
board using the exact verified build intended for the move.
Run CI jobs under a different, limited account. An administrator
on the computer, or anything running as the board's own account, can read the
board. A separate limited CI account does **not** isolate it from a job with
admin/root rights. Audit all runners, scheduled jobs and their cached sudo
authority, not just the default CI runner.

Use a verified build that includes the isolation probe, private-data audit and
private service logging described below. Verify its supported commands before
the maintenance window. These instructions do not authorize an unreviewed build.

Use a build that includes machine-local host binding for these move and return
steps. Qualify the candidate against the procedure below before the cutover.
The local board-down banner remains a separate qualification.

## Before scheduling the move

Record, outside Dibs, the owner and alternate who can reach the destination,
the fallback contact channel, and where this runbook and recovery material
can be read without the hub. A Dibs message is not an outage alert channel
when Dibs is down. The person who can unlock/reach the Mac and manage its
chosen service is responsible for restart; agents do not promote a backup
on connection loss.

Prepare an inventory with these values (keep secrets out of the inventory):

| Placeholder | Meaning |
|---|---|
| `<source>`, `<destination>` | SSH destinations under their board-owner accounts |
| `<source-dir>`, `<destination-dir>` | absolute private board paths on their respective machines |
| `<kept-cut>` | new sibling path on source; retained stopped original, never reused as a writable board |
| `<manifest>` | private SHA-256 manifest outside the retained directory |
| `<client-dir>`, `<fenced-dir>` | joined profile and retained original on the former hub |
| `<hub-url>`, `<hub-key-pin>` | verified HTTPS address and independently conveyed board CA pin |
| `<join-ca.pem>` | public CA, independently verified; contains no private key |
| `<limited-uid>` | actual UID of the CI job, not the owner or administrator |
| `<saved-credential>` | each credential location from the owner's complete inventory |

Use the same verified release on both computers. Record the release digest,
binary paths, selected data directories, board node ID, serving host IDs,
ledger serial/head, public CA pin, service ownership, and joined profiles.
Bind the HostID already used by each computer before stopping the original
hub. Run each command as that computer's Dibs owner:

```console
# On the current hub
dibs host bind --from <source-board-dir>
# On the destination that already has a joined profile
dibs host bind --from <destination-joined-profile>
```

For a destination with no existing Dibs profile or HostID, place the stopped
board copy in its staging directory. Run the following on the destination,
with `DIBS_DIR` selecting its unused local profile:

```console
dibs host bind --new-board <destination-staged-dir>
```

The command prints the new HostID. If it finds existing or unreadable local
identity evidence, it refuses and asks you to inspect the original profile.

Record both printed HostIDs and verify they differ and name the same board.
The joined profile must reach the original hub over verified HTTPS to bind. The
owner-private authority under `~/.dibs-run/machine-authority` stays on
its computer. Exclude it from board copies and backups. A computer with
no stable OS fingerprint needs a stable, computer-specific
`DIBS_MACHINE_ID` in both the binding command and the daemon environment.

The **per-user** macOS service is a LaunchAgent, not a boot daemon. It starts at the
owner's next GUI login, not merely because the computer booted. Keep that
session available; after reboot the named operator must restore it. FileVault
may require an unlock first. On Apple silicon with macOS 26 or later, Apple
documents SSH unlock after restart when Remote Login and networking are
available; that is a recovery option to qualify, not unattended disk unlock.
See [Apple's FileVault guide](https://support.apple.com/en-gb/guide/security/sec8447f5049/web).
Do not disable FileVault or enable automatic login to make this test green.

### Upgrades and signing

For the per-user service, the owner uses the normal verified distribution and `dibs upgrade` workflow;
retain its replay preflight and exact installed-image checks. A package-manager
or root-owned application replacement may still need administrator approval.
An upgrade is a maintenance window, not permission to change the data path or
fall back to an unsupervised process. Afterward verify the new installed image,
the same board/host identity, directory selection and joined delivery. Old
dormant harness bridges may still run their previous executable until a call;
a successful install does not qualify every bridge.

For an artifact-specific signature diagnosis, inspect without launching it:

```console
codesign -dvvv --entitlements :- <Dibs.app>/Contents/MacOS/dibd
codesign --verify --strict <Dibs.app>
```

Development preview builds may be ad-hoc signed without a TeamIdentifier; that
is not evidence of a production signing failure or of release authenticity.
Keep release signature/digest verification distinct from local code-signature
integrity, notarization, runtime entitlement and service-registration checks.
No signing secret belongs in the board, the CI limited account, or the runbook.

## Isolation gate: run as the actual limited CI job

Build the probe in a reviewed checkout, or provide its verified binary to the
job. The **owner half and limited-job half must both pass**. The owner half
writes a new public metadata receipt, not a credential; neither half prints
file contents or supplies a valid credential. Give the job the **public**
verified CA separately; do not grant it access to the board directory to
obtain that file. Use a new receipt filename in a root/owner-controlled,
readable directory such as a deliberately prepared directory under
`/private/tmp`, not inside the private board. Keep its SHA-256 from the owner
output in trusted job configuration, independent of the limited account.

First, as the non-root **board owner with admin query authority**, confirm
every path exists, has the requested type and private owner/mode/ACL. Confirm
the limited identity is correct, outside admin/wheel/sudo groups, and a
privileged `sudo -n -l -U <limited-user>` explicitly denies it ALL sudo. On
macOS that denial may exit 0; its words and the named user are what matters.
If the privileged query needs authentication, the operator establishes that
authority separately; do not run the whole owner probe as root or alter
sudoers just to get green.

Working agent tokens also appear in harness session transcripts because tool
calls carry them. Protecting `.dibs` alone is insufficient. The limited account
must not be able to enter the board owner's home or read the owner's Codex and
Claude transcript directories, including desktop-app locations actually in use.
On macOS, membership in `staff` does not make another account trusted: a0750
home with0755 transcript folders can expose those tokens. Require owner-only
directory access and verify the actual limited-job denials; never infer safety
from a different account name or the board directory's mode. Do not print or
copy transcript contents. Use the real, existing paths; a missing directory
is an unrun check, not proof that no credential exists elsewhere.

```console
mise exec -- go build -o <probe-binary> ./tools/hubisolation
<probe-binary> --phase owner --limited-user <limited-user> --expected-uid <limited-uid> --board-dir <source-dir> --key <source-dir>/key --credential <saved-credential> --credential <another-saved-credential> --denied-dir <board-owner-home> --transcript-dir <codex-transcripts> --transcript-dir <claude-transcripts> --ca <join-ca.pem> --primary-port 4777 --join-port 4779 --receipt <new-receipt.json>
```

Then in the **actual limited CI job**, use the identical canonical absolute
paths, user, UID, ports and CA, and the digest printed by the owner. The receipt
expires after 15 minutes: rerun owner preflight if the job cannot start in
that window. It refuses changed inputs, stale or altered receipts, a receipt
owned/writable by the limited user, and an unreadable receipt. For example:

```console
<probe-binary> --phase limited --limited-user <limited-user> --expected-uid <limited-uid> --board-dir <source-dir> --key <source-dir>/key --credential <saved-credential> --credential <another-saved-credential> --denied-dir <board-owner-home> --transcript-dir <codex-transcripts> --transcript-dir <claude-transcripts> --ca <join-ca.pem> --primary-port 4777 --join-port 4779 --receipt <new-receipt.json> --receipt-sha256 <owner-receipt-sha256>
```

Repeat with the destination's intended owner paths **before copying real
state**, using a disposable initialized board under that owner if necessary.
Run through the same runner/job environment that will execute CI, not an
interactive owner shell. Inventory credentials outside the board too:
joined profiles (`host.credential`), harness nonce/token caches and plugin
profiles, human relay/device keys, service settings, and any independently
stored backup keys. Supply every saved credential path in the owner inventory.
Use `--denied-dir` for the owner's home and each additional private directory.
Include every harness transcript directory and retained copy with a repeated
`--transcript-dir` in both phases. Both kinds of directory targets are bound
into the receipt with their directory type. The limited probe checks search
and entry as well as listing. A directory that denies listing while allowing
traversal fails. Neither phase reads transcript contents. Stage the verified
probe binary, public CA and public owner receipt outside the protected home
so the limited job can read those nonsecret inputs.

All checks in both halves must print PASS and exit 0. The limited half attempts
`sudo -n /usr/bin/id -u`; refusal or a password requirement passes **only this
noninteractive execution row**. It does not prove absence of grants: the
owner receipt holds that proof. It also attempts directory search, enumeration and
file reads. The owner half catches missing paths and wrong types: the limited
job alone cannot distinguish a typo behind a closed folder from a valid
denial. I/O errors and unavailable commands fail, never count as refusals.
Both live intended listeners must return HTTP 401/403 to a real MCP read,
both without credentials and with invalid ones. A closed port, TLS failure,
redirect, timeout, HTTP 200 or unrelated error is a failure, not proof of
authentication. If the primary listener uses HTTPS, add `--primary-tls`.
The join listener verifies `dibs-join.invalid` against the supplied CA.

A passing receipt is specific to these paths, policy, listeners, account and
time. It does not prove there is no unlisted credential or later privilege
escalation. Keep the administrator's complete file/policy inventory with it.
Do not copy the real board until this gate and the private-file audit pass.

## Rehearsal commands and acceptance

First exercise the existing isolated fixtures on a scratch machine. They use
temporary boards and synthetic identity/providers, not installed services or
real harnesses. In a checkout of the exact candidate:

```console
mise trust
mise install
mise exec -- go test -race -count=1 ./tools/hubisolation
mise exec -- go test -race -count=1 ./cmd/dibd -run '^(TestACopiedBoardDoesNotBecomeTheComputerItCameFrom|TestARelocatedBoardNeedsAnIdentityOfItsOwn|TestReturningHostNeedsFreshLocalIdentityNotItsDepartedLabel|TestRepeatedRelocationCannotUseCopiedIdentityWhenSupgangIsUnavailable|TestRepeatedRelocationNeedsRunningNotCachedSupgangStatus|TestRelocationRecoversAfterEveryFilesystemCrashPoint)$'
mise exec -- go test -race -count=1 ./cmd/dibs -run '^(TestRunningStdioBridgeFollowsJoinedProfileInPlace|TestJoinedHostRetainsHumanAnswerAcrossOutage|TestJoinedCodexWakeThroughStream)$'
```

Check each actual exit status. These are selected checks, **not `task ci`**,
and do not qualify the deployment's real CI account, GUI login/reboot, WAN,
notification visibility or backup-key recovery. The probe tests include the
adversarial controls: readable files and directories fail, a missing target
fails, an accepting HTTP endpoint fails, offline and untrusted TLS fail,
sudo execution/granted owner policy fail, mismatched/stale/unpinned owner
receipts fail, and one failed row fails the job. On an authorized scratch Mac,
an existing restricted account such as `nobody` can exercise the limited half
via `sudo -n -u nobody <probe-binary> ...` without creating an account. Use
an already privileged account as the negative control; do not edit sudoers.

Then rehearse the following move/return procedure on disposable boards only.
Use separately allocated paths/ports and separate approved machine identities;
do not set `DIBS_MACHINE_ID` on a production board to simulate a move. Record
setup success before interpreting a failure. Seed two synthetic agents, an
unread message, a claim/declaration and an attachment through their MCP clients.
Record IDs, original tokens privately, attachment digest and serial. Keep one
bridge alive across profile replacement; restart a second bridge after the
move. Check both. Send new mail after promotion and after return; the retained
original must stay byte-for-byte unchanged. Make a separate deliberately older
backup and prove post-cut mail is absent on that cold recovery copy, rather
than claiming zero loss.

Before an actual move, repeat the isolation gate from the actual limited job,
qualify the owner's login/reboot restart procedure, real app-thread wakes and
human banners on the joined laptop, and the chosen network route. Synthetic
acceptance is not a person seeing a banner or a turn in the visible app.

## Move: stop, retain, copy, promote, join

1. Announce the window and stop new coordination writes. Save a private
   expected-state receipt. Resolve whether a secret may have been exposed;
   if yes, use the compromise hold below, not an ordinary trusted cutover.
2. While the original hub is reachable, verify the source binding and complete
   the binding for any existing destination joined profile over verified HTTPS.
   For a joined destination, record both HostIDs and verify they differ and
   name the same board. If the destination daemon will run under a different
   OS account, record the exact operator row ID from the source board alongside
   the expected-state receipt. Then select the source board explicitly and stop it:

```console
env DIBS_DIR=<source-dir> dibs doctor
env DIBS_DIR=<source-dir> dibs configure --service --remove
env DIBS_DIR=<source-dir> dibs stop
```

   Unregister first so the service cannot restart the board between stop and
   fencing. Unregister may itself stop the daemon: if the final stop reports
   it already absent, verify that state rather than treating any error as
   success. Verify the daemon exited, no process holds its directory lock, and the
   background service is unregistered. Merely losing a network connection
   is not a fence. Do not continue if any check is unreadable or uncertain.
   Preserve the service's original data-directory pin for the later client
   profile. Do not invoke a registered service against an empty old path.
3. Move the **whole** stopped directory aside. Choose a new, nonexistent
   destination and verify it before `mv`; do not overwrite an older cut.
   Hash the retained cut after stopping, with the manifest outside it:

```console
umask 077
mv <source-dir> <kept-cut>
cd <kept-cut>
find . -type f -exec shasum -a 256 {} + > <manifest>
shasum -a 256 -c <manifest>
```

   Keep the cut and manifest private and untouched. Hashes establish bytes,
   not replay validity. Do not run a daemon, an upgrade, or a relocation check
   that can change metadata against this retained original. Verify its hashes
   again after move and rollback. Preserve permissions/ownership evidence
   separately; content hashes do not attest file modes or fencing.
4. As the destination owner, create a new private destination directory and
   copy the stopped board over authenticated SSH. This is a deliberate
   stopped-copy transfer, not a live-directory backup. For example, on source:

```console
rsync -a --exclude '/lock' --exclude '/dibd.sock' --exclude '*.log' --exclude '/out/' <kept-cut>/ <destination>:<destination-dir>/
```

   Verify transfer bytes before starting the copy. On source, from the retained
   cut, make a second private relative-path manifest for the transferred files:

```console
cd <kept-cut>
find . -type f ! -path './lock' ! -path './out/*' ! -name '*.log' -exec shasum -a 256 {} + > <transfer-manifest>
```

   Convey this manifest independently of the copied payload (authenticated
   SSH and an operator-verified digest). In `<destination-dir>`, run
   `shasum -a 256 -c <transfer-manifest>` and require every entry and the
   command exit status to pass. Investigate missing or unexpected files before
   serving; do not edit the manifest to conceal a mismatch.

   The destination must be 0700, owned by the intended owner, and inaccessible
   to the limited job; secrets and logs must be 0600. The destination owner
   must audit inherited ACLs too. Include the ledger key, node ID, snapshot
   and ledger together; retained blobs, durable configuration, external TLS
   dependencies, admin/enrollment/invites, machine/relocation state and matching
   delivery/wake receipts travel with the cut. Never mix keys, snapshots or
   identity files from different copies. Exclude runtime sockets/locks/logs,
   temporary uploads and derived `out/` views. Inventory external references
   before copying: a whole directory alone cannot capture an external key.
5. With the source still fenced, bind the operator mailbox if the destination
   daemon will run under a different OS account and the source has an operator
   row. Run both commands as the destination serving account on the verified,
   stopped destination copy:

```console
dibd -dir <destination-dir> -preview-human-binding <operator-row-id>
dibd -dir <destination-dir> -bind-human <operator-row-id> -human-binding-cut <cut-from-preview>
```

   Check the preview against the source receipt, including the row ID and its
   open mail. If it reports open requests or questions on a different
   current-account row, resolve those envelopes from that mailbox or have the
   senders withdraw them before retrying. Starting a new preview is required
   after any change to the destination cut. Binding keeps the selected mailbox
   and its existing message serials, including when returning to the original
   account. Use a build that understands the binding for subsequent starts,
   restores and returns. Same-account moves and boards with no operator row
   need no binding step.

   Then start the destination explicitly declaring the different physical
   machine:

```console
dibd -relocate -dir <destination-dir> -addr <destination-listen-address>
```

   Run it in the foreground during the rehearsal. Its process exiting is not
   proof of successful promotion: inspect the actual status and readiness.
   An interrupted relocation's `relocation-pending.json` is not debris. Keep
   the source fenced. Verify or restore the destination's machine-local
   authority from its original profile, then retry the same `-relocate`
   command. Keep the marker intact. See [STANDBY.md](STANDBY.md#interrupted-relocation).
6. In a second destination terminal run `DIBS_DIR=<destination-dir> dibs doctor`.
   Verify the expected board node, old agents still assigned to their old
   machines, serial/head, retained mail/claims/declarations and attachment
   reads. Stop the foreground process cleanly, then register the existing app
   service as the **logged-in owner**, without sudo:

```console
env DIBS_DIR=<destination-dir> dibs configure --service
env DIBS_DIR=<destination-dir> dibs doctor
env DIBS_DIR=<destination-dir> dibs fingerprint --join
```

   Approve the background item if macOS asks. Verify the installed bundle
   actually serves the chosen directory, not merely that registration returned
   success. Do not run the foreground daemon and the service simultaneously.
7. Rejoin the former hub using its default profile and its preserved HostID,
   as in [STANDBY.md](STANDBY.md#rejoin-the-former-primary-with-its-default-profile).
   Use a plain SSH local forward from the joined computer to the hub's
   loopback `[join]` listener. Use the operator's approved SSH identity
   restricted to forwarding to that listener. Keep the SSH session running:

```console
ssh -N -T -o ExitOnForwardFailure=yes -L 127.0.0.1:<local-forward-port>:127.0.0.1:<hub-join-port> <operator>@<hub-ssh-host>
```

   In another terminal, use the forward's HTTPS address for the joined
   profile. Verify the listener pin independently using the hub's
   `dibs fingerprint --join` output:

```console
dibs mcp-config --board https://127.0.0.1:<local-forward-port> --default --from <fenced-dir> --pin <hub-key-pin>
```

   An authorized hub admin issues a scoped host credential for the former
   hub's recorded HostID. Transfer it directly to the importer on stdin using
   the printed `--credential-stdin` recipe, never through mail, argv or logs.
   **Do not point `--from` at `<kept-cut>`**: this operation writes a durable
   join fence there. Make a separate private working copy of the retained cut
   for `<fenced-dir>` first. Keep the retained original unchanged.
   The default join carries the owner's private
   `harness-session-nonces-v1.json` from that working copy into the joined
   profile. It includes managed recovery entries scoped to this board's
   ledger node ID and the original Claude session. Keep the cache private
   to the harness owner. When returning to a restored local copy of the
   same board, preserve the latest owner-private scoped cache from the
   joined profile alongside the restored local profile. Preserve 0600 mode
   and ownership, and keep separate copies if both profiles have changes.
   The transport change clears the active token and lets the same session
   `resume(nonce: "use-dibs-bridge")` into its existing mailbox. A different
   ledger node requires the original board for that recovery.
8. Restart/refresh the laptop's harness bridges and start its host bridge
   with the **printed client profile** environment. It runs under the laptop
   GUI user, not the hub user. The hub makes decisions; this bridge delivers
   notices and human requests into that user's local app. Configure its
   user-scoped service only when that is the intended login behavior:

```console
env DIBS_DIR=<client-dir> DIBS_ADDR=<hub-url> dibs host-bridge
env DIBS_DIR=<client-dir> DIBS_ADDR=<hub-url> dibs host-bridge --service
```

   The second command writes a user unit and prints its load command; it is
   not evidence the job was loaded. Do not run two bridges for the same host.
   Check `dibs doctor` on each side, then actual joined check-in, mail both
   ways, claims and attachment reads. Human OS acceptance is not visibility;
   witness a banner and a response, and an idle/active visible app-thread wake.

Do not call the move complete until the old service is disabled, the kept
cut's hash still verifies, the limited job passes isolation, the owner service
restarts as qualified, and both sides' expected state and real delivery work.

## Board unreachable: use the independent route

The laptop bridge knows when its stream ends and retries transient errors
with a capped backoff. On joined profiles the local outage notice below uses
that same stream, without a separate network probe. Inspect `host-bridge.log` and
run `DIBS_DIR=<client-dir> dibs doctor` locally. A stream loss says the client
cannot reach the hub, not that the server definitely died. Authentication
refusal needs credential repair, not infinite retries or blind promotion.

Use the previously recorded out-of-band contact to reach the operator. Check
network/forward, TLS/pin, Mac power/FileVault/login and then the owner service.
Do not disable TLS verification, share the local secret, or start a new board
in an empty directory. A dead bridge or sleeping laptop cannot alert anyone.

The operator, in the owner GUI session, checks `dibs doctor`, the selected
directory, service state and its log. If the board is intact and no writer
holds it, use the explicit `dibs configure --service` repair and its hints;
never `launchctl kickstart`, a parallel orphan daemon or an unapproved restore.
If no service can be repaired, a foreground recovery needs a separately
authorized plan, not an automatic fallback. Restore the service route before
handing it back. If the Mac cannot be reached, follow the loss policy below.

The bridge attempts one ordinary, non-focus-taking notice only after five
minutes of **awake, continuously unreachable** time. On macOS its title is
**Dibs is unreachable** and its body is "Agents on this Mac can't send or
receive messages. They will reconnect on their own when Dibs is back."
Linux says "this computer". This is a local connection observation, not proof
that the hub died. Existing OS notification authorization is required: no
permission dialog, window, app opening, service repair or agent wake is attempted.
Clicking this status notice has no reading, reply or app-opening action, even
after its broker restarts. If macOS relaunches the bundle to deliver that click,
the cold delegate only acknowledges it; it opens no window.

Detected sleep, invalid clocks and absent eligible default routing discard
pending grace; later failures start fresh grace. Online eligibility requires
a usable IPv4 or IPv6 default route through an UP/RUNNING direct Ethernet/Wi-Fi
interface with a usable address of that family, not loopback, a tunnel or a VM
bridge. Unknown kinds, unreadable local routing state and a LAN without a
default gateway suppress the alert. This is a conservative local-route test,
not proof that the Internet works. It reads native OS state only, without
packets or a subprocess in the retry path. A short planned restart uses
the same five-minute grace; `dibs stop` has no new suppression semantics. A
long planned outage can therefore alert. A quiet legacy hub is not disconnected
merely for silence: the 90-awake-second watchdog is enabled only by an explicit
keepalive promise or an observed keepalive. A listen that never acknowledges
is bounded before entering the existing reconnect loop. TLS and credential
refusals are repair conditions, not elapsed outage evidence.

The private `bridge-outage.json` records an attempt **before** posting, so a
bridge restart or overlapping bridge image cannot repeat that attempt. It
contains a profile/trust binding and one latch, not mail, tokens, clock samples
or a visibility claim. A changed profile ends the old monitor. Only five
stable awake minutes confirmed by positive stream activity clear the latch;
flapping or one ACK does not. Recovery requests keyed best-effort removal,
never a second banner; a cleanup request is not proof of removal.

Corrupt or unsafe receipt state suppresses the local notice, not coordination.
`dibs doctor` reports unknown alert history without changing it. Preserve the
receipt for inspection: deleting it can repeat a notice for the same outage.
Posting may be unconfirmed or hidden by OS settings/Focus. Logs distinguish
attempt, OS acceptance and unknown visibility; a dead bridge cannot report
its own failure. Keep the independent contact route above.

## Return to the laptop without losing newer writes

Return the destination's **current stopped board**, not the retained original.
Stop the laptop's host/harness bridges and retire its old forward first, so
they cannot accidentally send to a new local listener. On the destination,
unregister its service and then stop any remaining daemon, prove no writer
remains, and move its current
directory aside as a new fence. Copy that current stopped unit back to a
**new staging directory** on the laptop. Move the laptop's joined profile
aside as a unit, and place the current board at the selected local path only
after checking that path is not the retained original. Keep both old cuts.

With the destination still fenced, verify that the laptop's saved
machine-local binding is available. Perform the return, then re-register its
owner service after a clean stop:

```console
dibd -relocate -dir <restored-current-dir>
env DIBS_DIR=<restored-current-dir> dibs doctor
```

Verify mail written **both before and after promotion**, claims, IDs,
attachments and unread state. Rejoin the other machine only with its own
host credential. Hash-check `<kept-cut>` again. An explicitly chosen rollback
from the original retained cut discards newer writes; record that loss and
follow STANDBY's separate `-unfence` procedure on a **working copy**, never
the kept original. A join fence cannot bypass a pending relocation transaction.

## Independent backup and loss policy

Until verified daily backup ships, use the consistent stopped-copy procedure
in [STANDBY.md](STANDBY.md), or a separately qualified atomic filesystem
snapshot. Never copy an ordinary running directory. Keep backup material
private; encrypt it with an established tool before transferring it to another
account/machine. At-rest ledger encryption is not sufficient backup encryption
when its decrypting key travels in the same archive.

The daily-backup candidate retains the newest verified ciphertext archive for
each of 30 successful UTC dates, plus up to two extra copies on the newest
date. A manual run takes a fresh cut; its scheduled job skips a UTC date only
when that hub signer already stored a verified copy. Archives are encrypted to
an operator offline recovery key plus a one-run verification recipient.
Long-lived private recovery keys and a separately protected spare
stay outside both computers; recovery-key custody needs a third computer or
separately protected offline custody, not a file on either member of the pair.
Transfer uses SSH with a restricted forced command under an existing receiver
account. A checksum of the receiver-synced ciphertext confirms transfer, rather
than reading the whole archive back over the network. Capture pins a committed cut, snapshot and exact
ledger prefix, retained blobs and guarded durable control files; copying,
strict replay, encryption and transfer run off the writer. The archive has a
signed `.age.receipt.json` companion. Restore verifies that signature against
the original `backup-recipient.json` kept beside the recovery private key;
obtain that enrollment through the operator's authenticated route, independently
of archive storage. The candidate restore command is:

```console
dibs backup restore --archive BOARD.age --receipt BOARD.age.receipt.json --identity RECOVERY_DIRECTORY/backup-recovery.agekey --out NEW_BOARD_DIRECTORY
```

Use a verified release that includes this restore command. Read
`docs/BACKUP.md` for its enrollment, recovery-key and verification requirements.
Copy the verified cold output privately to the destination, then apply the
supervisor/writer/data fence and promotion procedure above. A promoted hub
needs a fresh signing key and enrollment and its **own archive directory** on
the receiver. Do not reuse the old hub's folder: first-day retention by the
new signer must not push out the old hub's final verified copy. Retain that
old folder and its previous public enrollment with the recovery key for older
archives. Require an actual recovery-key
drill, authenticated retained-blob reads and exact node/serial/head verification
before relying on it. A daily success targets up to 24 hours of lost writes;
after any missed backup use the actual verified age, not the schedule.

| Loss | Action |
|---|---|
| Joined laptop lost | Keep healthy hub as sole writer; revoke exposed laptop enrollment/keys, enroll replacement, restore an independent backup destination. Do not restore over healthy hub. |
| Hub lost | Retrieve independently surviving verified archive and offline recovery key; restore privately and verify while cold. Promote only after proving the old hub cannot write. |
| Old hub only unreachable | Network partition is not a fence. Keep recovered copy cold unless physical power/service/data fencing is proved. |
| Both computers lost | Need a separately surviving archive and recovery key; if all copies are gone, this procedure cannot recover the board. |

The former laptop is still the primary before cutover, so its loss before then
follows the **hub-lost** rule. Reconcile revocations and credentials changed
since the selected cut before reopening any restored remote access. Do not
merge two writable copies. Writes after the selected cut are outside recovery.

### If the old computer may have been compromised

Ordinary relocation preserves secrets. Assume an attacker who copied the old
data and key already read earlier messages. Re-encryption cannot recall them.

There are two startup modes. A normal service runs in **legacy mode**, which
allows ordinary starts and upgrades and does not fence old copies after an
incident. Legacy mode never qualifies a recovered server.

For a new protected server on macOS or Linux, configure the reviewed system
service to pass `-require-incident-floor` to `dibd` and use an empty board
directory. Keep the serving account's private home on persistent storage
outside the board. Containers also need a stable, locally configured
`DIBS_MACHINE_ID`. The machine ID is corroborating evidence. The verified
outside record under `~/.dibs-run/incident-floors/` establishes the service's
authority and is excluded from board backups. Never copy it along with a
board. A protected profile refuses startup without the flag, and a marked
board needs a matching outside record and data key before it can listen.

On a fresh empty board, the daemon durably records a pending initialization
outside the board before creating its node, key and protected ledger mark.
Retry on the same installation after interruption. Once committed, a missing
or inconsistent record is a recovery stop, never a way to create a new
generation. An existing board cannot opt itself into protected service just
by adding the flag. It needs verified offline conversion using an independent
stopped-source receipt, not a receipt taken by starting its own copied data.
See the protected system-service prerequisites below; signed custodian recovery
is still required for incident restore and already numbered boards.

### Enroll offline recovery before planned conversion

Set up the normal backup recipient and receipt signer for the intended
serving computer first. When converting during a move, this is the
destination. The stopped cut still comes from the original source. Keep the
recovery age identity and a separate restore-signing custodian out of the
hub and archive storage accounts. Run the custodian commands as the
operator of the offline custody computer. The custody directory is
private, dedicated to this issuer, and separate from all board directories.
If the directory is missing, `init` creates it with mode `0700` under an
existing parent with trusted ownership and permissions. Create missing
parent directories yourself. An existing custody directory must be a real,
empty directory owned by your account with mode `0700`. To inspect an
initialized custodian, use `dibs backup custody status --dir DIR`.

```console
dibs backup custody init --dir /absolute/offline-custodian
dibs backup custody enroll --dir /absolute/offline-custodian --source-cut SOURCE-CUT.json --backup-enrollment backup-recipient.json > BOARD-ENROLLMENT.json
```

Keep the public pin printed by `init` through an independently verified
channel. Carry the signed enrollment and source receipt separately from
the copied board. With the stopped board on its intended serving computer,
run the following as the account that will run Dibs:

```console
dibd -dir /absolute/stopped-destination -enroll-incident-custody BOARD-ENROLLMENT.json -custodian-pin VERIFIED_PUBLIC_PIN
```

The planned conversion requires this pin and the exact enrolled source
cut before writing the first incident number. Keep a private custody
checkpoint and a verified backup before moving real data.

### Enroll a board initialized in protected mode

Before accepting real data, stop the new generation-zero board and obtain
its cut from the computer where it was initialized. This command verifies
the existing protected authority and recorded serving computer.

```console
dibd -dir /absolute/new-protected-board -incident-enrollment-cut > SOURCE-CUT.json
```

Use this cut with the custodian's `enroll` command above and the verified
backup signer for this computer. Install the resulting signed enrollment
with `-enroll-incident-custody` while the board is still stopped. Then
start it protected and verify a backup before relying on the service.
Enrollment changes the outside authority and preserves the existing
board, key and first incident number. `dibs doctor` warns if the
protected daemon reports no recovery custodian.

### Convert an existing board during a planned move

Do this only from a trusted stopped source. If the source may have been
compromised, its receipt cannot establish custody. Follow the incident
recovery procedure below. A numbered board, backup restore or rekeyed
data-only copy requires signed custodian recovery.

1. Stop and unregister the source writer and supervisor as above. Move the
   stopped directory aside to fence the old service path. Take the receipt
   on the original computer, using the retained directory, and carry it
   independently of the copy. The board must record that original serving
   computer. If it does not, start it once in ordinary mode with current
   Dibs on the original computer, stop it, and take the receipt again.
   Never start the copy to obtain the receipt, since that would record the
   wrong computer.

   ```sh
   dibd -dir /absolute/stopped-source -incident-cut > /absolute/private/source-cut.json
   ```

2. Transfer the stopped directory with its private modes and its existing
   `lock` file. Verify the file-by-file comparison in this runbook before
   converting. The receipt covers node ID, serial, full ledger head, the
   snapshot SHA-256 or explicit absence, and data-key and machine identities.
   It does not check `admin.hash`, `local.secret`, TLS files, `dibs.toml`,
   attachments or the other copied files. The transfer must preserve their
   trusted contents. Leave the old writer fenced. If the source later gets
   a join fence marker, retain the stopped cut from before that marker.
3. For a move to a different computer, establish the destination host
   identity as the account that will run Dibs. When Supgang is off, enroll
   the destination's joined profile with a scoped host credential while
   the old hub is reachable, then bind that verified profile before
   stopping the source:

   ```sh
   dibs host bind --from /absolute/enrolled-destination-profile
   ```

   For a new computer with no local profile or HostID, use the verified
   stopped copy and an unused local profile as described above:

   ```sh
   env DIBS_DIR=/absolute/unused-local-profile dibs host bind --new-board /absolute/stopped-destination
   ```

   Install the signed custody enrollment for the exact receipt as above.
   Convert with the independently carried receipt. Use `-relocate` for a
   direct copy to another computer. Omit it on the original computer and
   keep a separate untouched stopped copy before changing the board.

   ```sh
   dibd -dir /absolute/stopped-destination -convert-incident-floor /absolute/private/source-cut.json -relocate
   ```

4. Start the destination with `-require-incident-floor`. Relocation finished
   offline, so the service does not use `-relocate`. If the offline command was
   interrupted, leave it stopped and rerun with the same receipt. Pending
   conversion cannot be served in either startup mode. If the retry reports
   existing outside incident authority, use
   `dibd -check -require-incident-floor -dir /absolute/stopped-destination`
   to verify a completed conversion before starting.

Older dibd cannot open the converted board. Fence the converted writer and
its supervisor before rolling back to a private working copy of the retained
source. Rolling back to that source loses every write since conversion.
For rollback on the same computer, use a different absolute board
path. The outside incident record still belongs to the converted path, so
legacy startup refuses the old data at that path even if you replace the
directory contents. Keep that incident record. Point the daemon's service
or supervisor at the rollback directory, set `DIBS_DIR` to that directory
for local CLI and bridge profiles, and use ordinary startup with no
`-require-incident-floor` or `-relocate`. Repoint explicit local connections
to the rollback listener if its address changed. Verify the selected path
with `dibs doctor` before restoring the supervisor. Never downgrade against
the converted directory or run both writers.

### Restore a protected board after ordinary hub loss

The custody and replacement computers exchange files offline. Use this
path for ordinary, non-compromised hub loss only. A stolen or possibly
compromised computer requires the incident procedure below. An archive
receipt authenticates the archive. The independently pinned custodian
authorizes its promotion to one replacement on a different computer.
For trusted disk loss or reinstall on the original computer, use the
explicit rebuild procedure below.

1. The active custodian checks and records the encrypted bytes and signed
   receipts. To keep its key offline during routine backups, collect the
   archive and receipt pairs from every backup location and run intake just
   before restoring. Supply every location so a newer available backup
   cannot be missed. Keep older backups made before enrollment under a
   different signer in a separate folder. Supply archives from any enrolled
   generation of this board. Intake verifies signatures and ciphertext.
   The custodian opens and verifies the inner generation during
   authorization. Intake includes all subfolders and refuses unreadable
   folders, symbolic links and incomplete pairs. Compare the newest
   generation, serial, timestamp and path with the backup schedule before
   choosing a restore cut. Keep an independent copy
   of the latest custody checkpoint and its private state.

   ```console
   dibs backup custody intake --dir /absolute/offline-custodian --folder /absolute/backup-location-one --folder /absolute/backup-location-two
   dibs backup custody status --dir /absolute/offline-custodian
   ```

2. Stop and fence the original writer and supervisor if reachable. Record
   the evidence. If the original server is dead and direct verification is
   impossible, use an attestation from the named board operator explaining
   why it cannot write. Suspected compromise or an unresolved running
   writer stops this procedure. Review retained credentials and reconcile
   revocations and authority changes since the selected backup before
   reopening access.

3. Extract the selected archive on the recovery computer with the normal
   `dibs backup restore` command. Carry the verified, private cold copy to
   a clean replacement. Run as the account that will serve Dibs, using
   its independently verified original custodian pin and signed
   enrollment. Select a new absolute board path on the replacement.
   Prepare reads any verified host binding for this board from the
   service account's local authority. A previously unbound replacement
   receives a new proposed host ID. The request carries that exact ID
   separately from the installation challenge and machine identity.
   Preparing the request also creates the replacement's private backup
   signer locally. Only its public key travels in the request. For archives
   signed after an earlier restore, add `-backup-signer-enrollment
   SUCCESSOR.json` for the selected archive's generation. Use the original
   signed board enrollment and independently trusted custodian pin for
   every generation. The board stays cold until the signed grant is verified.

   ```console
   dibd -dir /absolute/new-board -prepare-incident-restore /absolute/verified-cold-copy -custody-enrollment BOARD-ENROLLMENT.json -custodian-pin VERIFIED_PUBLIC_PIN > REQUEST.json
   ```

4. Carry the request back to the custodian. Compare the selected generation,
   serial, ledger head and archive digest with the intake history. The
   newest generation takes precedence even if its serial is lower. Preview
   reports when the latest reserved generation has no backup. Use
   `--accept-older-cut` to intentionally choose an earlier cut or generation.
   The signed grant records the choice. Writes after the selected cut are
   lost. Preview also reports if the selected history is outside the
   restore lineage of the latest authorized generation.

   ```console
   dibs backup custody preview --dir /absolute/offline-custodian --request REQUEST.json
   dibs backup custody authorize --dir /absolute/offline-custodian --checkpoint VERIFIED_CURRENT_SHA256 --incident ordinary-loss --request REQUEST.json --archive BOARD.age --receipt BOARD.age.receipt.json --identity RECOVERY_DIRECTORY/backup-recovery.agekey --fence checked --operator "Board operator" --reason "Former writer and supervisor verified stopped" --credential-review "Revocations and access reviewed" > GRANT.json
   ```

   Use `--fence named-attestation` with the operator's actual reason when
   the failed machine cannot be checked. If this board already has a
   previously issued grant, complete that restore and enroll its signer
   before reserving another grant. Fence that destination and supply
   `--previous-fence`, `--previous-operator` and `--previous-reason`.
   If the latest replacement is lost before its signer can be enrolled,
   use `--abandon-generation N` with those previous fence flags and
   `--accept-older-cut`. Name the replacement and supervisor fence and
   explain the evidence for it. Suspected compromise or an unknown fence
   stops ordinary recovery. The custodian durably signs the abandonment
   before reserving a higher grant from an earlier enrolled archive.
   Anything written in the abandoned generation is lost. Custody refuses
   grant retries and signer enrollment for it. An offline signed file
   already carried to the old machine cannot revoke itself. Keep the
   abandoned installation fenced.

   Preserve the current custody checkpoint after each reservation. The enrollment,
   intake and authorization commands print the new checkpoint on standard
   error. For authorization, supply the current checkpoint verified against
   the independent custody copy. If it differs from local state, reconcile
   the issuer and issuance history before proceeding. A checkpoint read
   only from a restored issuer folder cannot establish freshness.

5. Carry the signed grant to the replacement. Use the same cold image
   and final path. The daemon verifies the private challenge, pin and
   exact image, then checks the signed host ID while holding the local
   host-authority lock. It reuses the verified local binding or publishes
   the new signed ID after reservation. If the binding changed, keep the
   board cold and resolve the conflict before retrying the exact grant.
   Retry with the same grant and untouched cold copy if interrupted.
   A pending publication stays cold in both startup modes.

   ```console
   dibd -dir /absolute/new-board -restore-incident-floor GRANT.json -restore-source /absolute/verified-cold-copy
   dibd -dir /absolute/new-board -check -require-incident-floor
   dibd -dir /absolute/new-board -incident-successor-ready > READY.json
   ```

6. Compare the ready receipt SHA-256 printed on the stopped replacement itself
   with the receipt presented to the custodian. Carry the receipt and the
   separately observed fingerprint to the offline custodian. The named
   operator records the comparison. The custodian verifies the signed
   receipt against the latest reserved grant, signs the enrollment, and
   prints the new custody checkpoint. Retain that checkpoint independently.

   ```console
   dibs backup custody enroll-successor --dir /absolute/offline-custodian --checkpoint VERIFIED_CURRENT_SHA256 --ready READY.json --operator "Board operator" --fingerprint OBSERVED_READY_SHA256 > SUCCESSOR.json
   dibd -dir /absolute/new-board -enroll-successor-custody SUCCESSOR.json
   dibd -dir /absolute/new-board -require-incident-floor
   ```

   Run the first command at the custodian and the remaining commands on
   the replacement. Installation requires the exact stopped ledger serial and head.
   Compaction alone can change the snapshot at that same cut. If the
   ledger advanced after exporting the ready receipt, keep it stopped and
   export a fresh receipt. Compare the new fingerprint at the replacement.
   Run the same custody enrollment command with the new receipt, new
   fingerprint, current checkpoint and `--renew-accept-uncertain-lineage`.
   This records that higher serials cannot establish ancestry after
   compaction and writes may already have been lost. Suspected compromise
   belongs in the incident procedure. Custody appends the renewal for
   the same signer and generation and records the previous checkpoint. A recorded archive at a higher serial,
   or at the same serial with a different head, prevents renewal until
   the operator reconciles the board and custody history. Install the
   new certificate. A retry uses the exact receipt, operator, fingerprint
   and renewal acknowledgement with the latest custody checkpoint. Retain the signed
   certificate with that generation's backup enrollment. Configure the
   normal backup recipient to use the replacement's installed signer, set
   up the separate receiver directory, and verify an actual backup before
   relying on it. Retain previous signers' public enrollments and recovery
   material with their archives. Keep the old cold copy, uncommitted
   stages and retained original offline. Point the reviewed service and
   local profiles at the replacement. If it was already started with
   enrollment pending, `dibs doctor` warns that its backups are ineligible
   for another protected restore until enrollment.

### Rebuild after trusted disk loss on the same computer

Use this mode only when the original disk or installation is permanently
fenced, or its writer and supervisor have been verified stopped and the
retired installation is inaccessible. A named operator records the disk
or installation and the evidence. Suspected compromise or an unresolved
writer belongs in the incident procedure. Dibs checks its local registry
for a conflicting writer. The operator attests retirement of the former
installation and its supervisor, including anything outside this account.

Use the same verified backup, independent custodian pin, credential review
and current custody checkpoint as the ordinary replacement procedure.
The machine fingerprint must stay the same. By default macOS uses the
hardware UUID, which survives a reinstall. Linux uses the installed
machine ID, normally `/etc/machine-id`. If the reinstall creates a different
machine ID, use the ordinary replacement procedure and name the retired
installation in the fence reason. Select a **new** absolute board path
with no inherited outside authority. Leave the old path and
its authority in place, fenced. The rebuild request receives its own
installation ID and challenge and carries the former machine fingerprint.
It seals any independently verified host binding from the new service
account, or a newly generated signed host ID if none survives.

```console
dibd -dir /absolute/rebuilt-board -prepare-incident-restore /absolute/verified-cold-copy -same-computer-rebuild -custody-enrollment BOARD-ENROLLMENT.json -custodian-pin VERIFIED_PUBLIC_PIN > REQUEST.json
```

On the offline custodian, compare with the newest verified archive and
authorize as above using this request. Add the named retirement attestation
to the authorization command. For example, replace the fence flags
with the following arguments, using the actual evidence:

```console
--fence named-attestation --operator "Board operator" --retirement stopped-inaccessible --retired-installation "Retired server disk or installation identifier" --reason "Former board writer and supervisor verified stopped; retired disk removed and inaccessible"
```

The custodian signs the exact rebuild request and retirement attestation
with a higher incident generation. Carry that grant to the same fresh
destination and invoke `-restore-incident-floor` as in the ordinary
replacement procedure. Both modes keep the new board cold until the
signed publication completes. Check it, enroll its successor signer as
above, then repoint the reviewed service. The retired installation must remain fenced.

#### Custodian failover and lost signing key

There is one active issuer. Keep the other copy cold. Before a takeover,
stop and fence the former issuer. Verify that the spare's checkpoint
matches the last independently retained current checkpoint and reconcile
any issued grants and receipt intake since it was copied. If the old
issuer's last state is unknown or the spare may be behind, leave the
spare read-only. A signature and an old checkpoint cannot establish
current issuance authority.

```console
dibs backup custody status --dir /absolute/spare-custodian
dibs backup custody take-over --dir /absolute/spare-custodian --checkpoint VERIFIED_LATEST_SHA256 --fence checked --operator "Custody operator" --reason "Former issuer fenced and latest state verified"
```

If every copy of the signing key is lost, the software stops. The
authorized board owner and recovery custodian must jointly verify the
current board and latest issuance floor from independent records, exclude
every former issuer and destination, and review the current backup pin and
credential inventory. Only then can they establish a new custodian key
and independently replace the server pin in a reviewed manual recovery.
Do not initialize an empty custody list to recover a numbered board. If
the current floor or exclusive custody cannot be established, keep the
board cold.

**Compromised client, clean server.** Use this path only if the clean server
has been the sole writer since the move. Isolate the suspect client. Stop the
server and its supervisor on the clean machine. Select its actual board directory
and a fresh destination under an existing private directory outside the source.

```sh
dibd -dir /absolute/stopped-board -rekey-data /absolute/private/new-copy -incident compromised-client
```

On macOS and Linux the command creates a cold data copy with a new key, replays
the ledger and any snapshot, and verifies the re-encrypted attachments. The
source is opened read-only under its existing writer lock. The receipt in
`backup-restore.json` records both ledger heads and the preserved serial. If the
command is interrupted before publication, retry to the same unused destination.
An abandoned private `.dibs-restore-rekey-*` sibling is fenced. If the destination
exists, preserve it and use a different unused path for a retry. The command
never replaces an existing directory.

The copy cannot be served or promoted. Agent tokens, recovery nonces, and
authority recorded in replayable state still require replacement. Rotate or
re-enroll local, admin, host, human, guest, service, and linked-board authority
before exposing the destination. Review external TLS, pinned trust, and backup
signer, receiver and recovery custody separately. Deliver new credentials
through independently trusted hosts.

**Compromised server.** Isolate and fence it. Use a clean machine and select a
pre-incident cut whose provenance can be verified independently of the suspect
server. Review the roster, privileged grants, and all credentials before opening
any listener. If no cut or roster can be trusted, keep recovery offline until a
trusted operator can establish both. The automated cold-copy path refuses this
incident type.

## System service under a dedicated account

macOS supports a root-installed system LaunchDaemon with `UserName` and
`GroupName`, a private owner directory, and a root-controlled executable and
plist. It can run without GUI login after the boot volume is unlocked. See
[Apple's launchd guide](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/CreatingLaunchdJobs.html).
That requires initial administrator setup and an explicit administrator
update/restart procedure. Signing does not substitute for the ownership boundary.
Neither mode protects the board from an administrator or from its own account.

### Print, review, then install by an administrator

An administrator chooses and audits a dedicated non-admin account and group.
No Dibs command creates that account, invokes sudo, installs a system job or
changes root-owned files. The renderer may describe an account that does not yet
exist. It **has checked nothing on the computer**, and says so on stderr.

```console
dibs configure --system-service --user <service-account> --group <service-group> --home <absolute-service-home> --dir <absolute-board-dir> --program <absolute-root-controlled-dibd> --log-dir <absolute-root-controlled-private-log-dir>
```

Save stdout as `org.agenxy.dibs.system.plist` in the review directory. Stderr
contains the preparation checklist and exact install, inspect, stop and remove
commands for that file. XML is the only stdout output.

For protected startup, add `--require-incident-floor` to that print-only
`dibs configure --system-service` command. Only the daemon's arguments gain
`-require-incident-floor`; omitting the switch preserves the ordinary service
XML byte for byte. The daily backup job must not receive this daemon-only flag.

**Before bootstrap, the board must already be protected, or be a new empty
directory eligible for protected initialization.** Adding a service flag does
not convert an existing ordinary board. With matching converter builds, first
take `dibd -dir <stopped-source> -incident-cut` on the independently verified,
trusted original computer and carry that receipt separately. Follow
[Enroll offline recovery before planned conversion](#enroll-offline-recovery-before-planned-conversion)
using that cut and the intended server's backup signer. As the service
account, install the signed custody enrollment with
`dibd -dir <stopped-destination> -enroll-incident-custody <board-enrollment.json>
-custodian-pin <verified-public-pin>` before running
`dibd -dir <stopped-destination> -convert-incident-floor
<independent-source-cut.json>`. Use the reviewed `-relocate` option
only for a move to another computer. Keep an untouched stopped copy and the
outside incident record; never start the copied ordinary board to manufacture
its own source receipt. Verify a completed conversion with
`dibd -check -require-incident-floor -dir <stopped-destination>` before loading
the system job. The service itself never receives `-relocate`. A new empty
board initializes on its first protected start. Before accepting real data,
stop the job and follow [Enroll a board initialized in protected mode](#enroll-a-board-initialized-in-protected-mode)
as the service account. Take the generation-zero cut with
`dibd -dir <new-protected-board> -incident-enrollment-cut`, obtain the signed
custody enrollment offline, and install it on the stopped board. Restart
protected and verify a backup. The private persistent service HOME and outside
incident authority must survive separately from board copies.

Before bootstrap, identify the normal refusal log, `<board>/dibd.log`. On macOS,
service stdout/stderr and crash output are redirected there after private-profile
preparation, so `server.stdout.log` and `server.stderr.log` can remain empty even
when startup is refused. Earlier failures may still reach those launchd files;
an unusable normal log can produce a private fallback log in the board folder.

Doctor reports the mode returned by the authenticated selected board. A loaded
job differing from the service file is a problem, as is a protected file with
an ordinary or unverified serving daemon (or a protected daemon with an ordinary
file). Missing mode evidence remains unknown, not proof of ordinary startup.
These checks do not install, reload or repair the job.

The service-file review must cover:

- `UserName` and `GroupName` select the dedicated account, never root, an
  administrator, wheel or any sudo policy. Audit actual membership and policy,
  not merely the spelling of its name. Its home and board are account-owned 0700.
- Before bootstrap, prepare the board's private sibling for pre-upgrade
  copies, including for a new, empty board. For `<parent>/board` it is
  `<parent>/.board-upgrade-cuts`. Resolve the service user and group names
  to the reviewed UID and GID. Check that the parent and every ancestor are
  real directories with the reviewed ownership and modes and no extra ACL
  grants. The service account needs read and search access to the parent
  and must have no write access. For example, use
  `root:<service-group>` at 0750.
  Inspect the exact sibling without following symlinks, using the printed
  `ls -ldne` command. A dangling symlink is an existing entry. Run the printed
  `install -d` command only if the exact entry is missing. Skip it if the
  sibling already exists. For both cases, inspect the sibling again and
  require a real directory owned by the reviewed service UID and GID with
  mode 0700 and no extra ACL grants. Run the printed directory, search, and
  write checks as the service user and group. Correct any failed check before
  bootstrap.
  Dibs uses this location to save a verified copy before it writes new reader
  requirements. On its first start, a new protected board records its initial
  incident floor before the copy check, so it can need the sibling immediately.
  If the job is already retrying startup because it cannot create or use the
  sibling, boot it out first, correct the directory, and then bootstrap the
  reviewed job again. `dibs doctor` reports the sibling path even when the
  system daemon has failed to start.
- The verified matching `dibs` and `dibd` programs and **every ancestor folder**
  are root-controlled, not writable by the service account through permissions,
  ACLs or aliases. Keep the program out of any account-writable checkout.
- The board, keys, backup configuration and logs remain private. Secret/log files
  are account-owned regular 0600 files. The log directory must have owner `root`,
  group equal to the dedicated service group, and mode `0750`, without extra
  ACL access or symlinks. Mode `0710` does not satisfy doctor's exact check.
  Prepare the two named launchd log files before loading.
- The plist is root:wheel 0644 under `/Library/LaunchDaemons`, without extra ACL
  grants. The separate label is `org.agenxy.dibs.system`, not the GUI service's
  `org.agenxy.dibs.daemon`. Verify both target file and label are absent before
  the initial install. Do not overwrite an existing job as an initial install.
  After install, run `/usr/bin/shasum -a 256 <reviewed-plist> <installed-plist>`
  and require identical digests; that command's exit zero alone only proves the
  files were readable. Also require exit zero from
  `/usr/bin/cmp -s <reviewed-plist> <installed-plist>` before loading.
- `ProgramArguments` uses the absolute daemon and explicit board directory.
  HOME, DIBS_DIR and PATH are explicit, Umask is 077, and RunAtLoad plus KeepAlive
  keep this one daemon supervised. There is no shell, login requirement or
  window opening. Volume unlock and networking still need real testing.

The administrator, not an agent, prepares the account and folders. Do not
recursively change ownership of a home, checkout, root directory or unknown
tree. Stop and inspect symlinks and any unexpected existing destination.
An initial bootstrap is not authorization to reuse an old writer's directory.
For a moved board, retain every identity/fencing gate earlier in this runbook.

Inspect both `/bin/launchctl print system/org.agenxy.dibs.system` and
`/bin/launchctl print-disabled system`. An old disabled override can prevent
loading even when the reviewed plist is correct. If this label is disabled,
do not repeatedly bootstrap it; an administrator must review the exact override.

`dibs stop` refuses before signalling a system-managed board. Use the exact
printed `launchctl bootout system/org.agenxy.dibs.system` as administrator;
SIGTERM alone is insufficient because KeepAlive would restart it. Removal
means successful bootout, verify the job is absent, then remove only the exact
reviewed plist. It never means deleting the board, programs, keys or logs.
Per-user configure/removal and backup timer installation refuse for this board.

If the server is not confirmed running, bootout the exact system job first,
verify explicit absence, and only then read `<board>/dibd.log` as the service
account. KeepAlive otherwise retries a refused start, appending to the log each
time. Normal private `dibd.log` rotates after **20 MiB**, retaining three older
files. Size is checked before startup appends and after managed log writes;
this is **not a hard byte cap**. Raw writes and bursts can overshoot until the
next check, and a rotation failure warns without stopping the server. Fallback
and launchd logs are not rotated by this policy. The 2,048-record API log ring
is only an in-memory tail, not a disk-log cap. Do not widen log permissions to
inspect it, delete it under a running daemon, or repeatedly bootstrap before
correcting the refusal. See [private service diagnostics](INSTALL.md#private-service-diagnostics)
for the descriptor, ownership and retention boundaries.

### Observe before trusting the installation

Install and verify the matching `dibs` binary beside the chosen `dibd` as `dibs`;
the renderer's exact doctor command uses that reviewed sibling. Run doctor as
the service account with explicit HOME and board, not as root:

```console
sudo -u <service-account> /usr/bin/env HOME=<absolute-service-home> DIBS_DIR=<absolute-board-dir> <absolute-root-controlled-matching-dibs> doctor --json
```

Use the PID reported by `/bin/launchctl print system/org.agenxy.dibs.system`
to verify that the reviewed `dibd` executable is running for this board.
When looking for duplicate writers, count only `dibd` processes serving the
selected board. macOS can also run its `/usr/sbin/distnoted` helper under the
service UID during a healthy installation.

Doctor reports system mode and reads the exact loaded system job. It checks
the running PID's actual uid/gid and directory-service group membership, compares
the loaded fields it can observe with the file, checks program ancestors,
and checks board, backup keys and log privacy. Root/admin/wheel, mismatches,
unsafe ownership or a second per-user pin naming the same board are faults.
Extra ACLs and inaccessible evidence are **not checked**, never inferred safe.
The administrator must audit sudo policy and live supplementary groups too.
Do not widen access so an unrelated account's doctor can read private files.
Use the service account for readable board checks, and an administrator for
the remaining installation audit.

Native CLI and doctor do not trust a process merely because it holds port 4777.
Local mode uses the selected board's `dibd.sock`, checking the private directory,
socket and kernel peer UID before HTTP credentials leave the process; a missing
or unsafe socket does not fall back to TCP. Explicit HTTPS mode verifies the
peer certificate against the selected profile's trust before sending HTTP
credentials and refuses plaintext fallback. This is a transport guarantee, not
the later node-ID comparison. It does not attest executable identity or isolate
root or another process under the same UID, and it does not cover arbitrary raw
HTTP clients outside Dibs' guarded transport.

This is server-focused diagnosis, not a report on the operator's harnesses in
another UID. A configured file is not a loaded job, a loaded job is not a
serving board, and a running process is not restart or wake acceptance.
Record the board's authenticated serial/head and identities separately.
The system route does not call SMAppService or recommend configuring a
per-user replacement when its evidence is unavailable.

### Administrator update, with refusal before stop

Ordinary `dibs upgrade`, fetch, rollback and resume-rollback refuse this mode
before transaction locks, downloads, replacement, plugin changes or stopping.
`upgrade --check` remains a read-only release query. There is no privileged
updater or new capture command. Use a maintenance window with this sequence:

1. Verify the candidate release's authenticity, digests and matching CLI/daemon
   pair. Keep the old pair in a separate root-controlled version directory.
   As the service account, run the **candidate** read-only replay preflight on
   the current board before stopping anything:

   ```console
   <candidate-dibd> -dir <absolute-board-dir> -check
   ```


   Any refusal, unreadable entry or unknown file ends the update attempt.
   Resolve it with the old service still available. Do not weaken the gate or
   delete an unfamiliar entry to make the preflight pass.
2. Fence the daily backup job first, then bootout the exact server job as
   administrator. Inspect both labels afterward. Prove no writer PID remains
   and no daemon holds this board's lock. A user's empty `.dibs-run` registry
   cannot prove another UID's daemon stopped. If uncertain, stop here.
3. Copy the **whole stopped folder**, including all operator files, credentials,
   metadata and `serving-build.json`, to a new private cold sibling. Use the
   stopped-copy and manifest method earlier in this runbook, preserving the
   account/permissions and comparing every regular file by SHA256 plus names,
   types and symlink targets. Compare source and copy before proceeding. Keep
   the manifest outside the board. A filtered encrypted backup is valuable but
   is not a byte-identical whole-folder replacement for this step.
4. Repeat candidate `-check` on the stopped original. Keep its result, the old
   programs' hashes, the checked copy's manifest, board node/host IDs and
   serial/head. Do not reuse an old copy from a different stopped head.
5. As administrator, replace the exact root-owned program pair with the
   verified candidate, preserve ownership/modes, and compare installed bytes
   with candidate digests. Do not leave a writable staging ancestor or change
   the selected board, HOME or account. Revalidate the reviewed plist.
6. Bootstrap the exact system server job. Direct daemon startup retains its
   existing pre-upgrade reader-fence protection: where new reader features
   are needed it saves and verifies its pre-upgrade cut before those writes.
   If that fails, startup refuses. The administrator's whole stopped copy
   remains required even when no reader-feature change triggers that cut.
7. Verify the loaded job, actual non-admin process account, installed image,
   authenticated board state, host identity, HTTPS and joined-computer mail.
   Check the saved pre-upgrade cut if one was required. Only then reload the
   daily backup job and verify its next result. An unhealthy launch is not a
   completed upgrade and must not silently become a foreground daemon.

### Way back, including the serving-build marker

Do not start the old program on a folder a newer build has modified. Fence
backup and server again, prove no writer holds the board, and retain the
**entire newer stopped folder** in a new private cold location. Its writes
are not merged automatically into the older board.

The administrator restores the old verified program pair and the **entire
pre-update stopped folder** at the original selected path, preserving private
ownership. Compare it with the original SHA256 manifest **before boot**.
`serving-build.json` must come from that same copy. Restoring ledger/snapshot
bytes but leaving the newer marker is not the saved board and may make an old
build refuse. Do not hand-edit the marker or substitute a marker from elsewhere.
Run old `-check` on the restored copy with its original mode flags; any refusal
stops the rollback. Then
bootstrap the original reviewed job and recheck board identity, serial/head,
account, TLS and real joined delivery. Keep the cold newer folder for explicit
operator recovery of later writes. Choosing the old copy loses those writes
from the active board; say which interval and serials were excluded before
making that choice. Never serve both copies or splice their ledgers.

A disposable two-version rehearsal must verify full-copy equality, restoration
of the marker, old state after restart, and retention of the newer cold state.
Two version stamps on current source do not qualify an actual historical
reader or every future format. Each real candidate must pass its own preflight.

### Disposable-board acceptance before the real move

An administrator must arrange an isolated disposable-board rehearsal and retain
the exact generated files for independent review before installing them.
The administrator controls account creation, root-owned files and service
operations; generating a plan neither runs nor authorizes those steps.

Use the real computer identity and real joined host bridge with a made-up
board. Measure boot after volume unlock with no GUI login, the actual daemon
account, protected program ancestors, private logs/keys, daily backup, refusal
before stop, and the full update/return procedure. Send real joined mail and
observe the intended app thread's wake and reply. Also test unavailable evidence
and duplicate supervisors. The existing machine-based wake router treats another
UID on the same computer as local. System-service setup provides **no cross-account wake route**;
inventing a second machine identity does not fix it. If real joined-computer wake
does not work, the dedicated-account move is not accepted. Do not bypass that
failure with a headless agent, fake identity or a second supervisor.

### Linux system service

The same `configure --system-service` command prints a **systemd system unit**
on Linux, never a user unit. The command is a planner, not a privileged service
manager: it writes no files, creates no account, and runs neither `sudo` nor
`systemctl`. Review stdout as `org.agenxy.dibs.system.service`; stderr contains
the administrator's prerequisites and commands. The exact paths and account
are required just as for the Mac plan above. `--require-incident-floor` adds
the daemon flag exactly once; it neither converts a board nor enrolls custody.

Use a dedicated account with a locked password, nologin shell, no sudo/polkit
rights or privileged supplementary groups, and no unrelated workload. Programs
and every ancestor are root-controlled, real paths, never writable by that
account through mode bits, group membership or ACLs. Keep matching verified
`dibs`/`dibd` binaries outside `/home`, `/root` and `/run/user`. Those locations
are hidden by the unit. The planner rejects colon-bearing bind paths rather
than printing ambiguous systemd source/destination syntax.

Before start, inspect, then pre-create **only missing entries** as the service
account, mode 0700, without symlinks or extra ACL access:

- Its persistent HOME, outside the board.
- The existing board.
- `HOME/.dibs-run` and its `incident-floors` subdirectory.
- The exact sibling `.<board-name>-upgrade-cuts` beside the board.

Inspect every ancestor and each entry again after preparation. Never run an
unconditional install/chown on a pre-existing unverified entry. The upgrade
sibling's parent must be root-controlled with account read/search but not write
access. The daemon itself writes the sibling during an upgrade restart through
`prepareUpgradeStartup` → `protectStartupCut` → `SaveStartupUpgradeCut` →
`SaveUpgradeCut`, and prunes old cuts. This is not a CLI-only destination.
The flat `.dibs-run` directory also holds daemon registry/lock files; binding
only its floor subfolder would prevent ordinary daemon registration.

`ProtectSystem=strict` makes other filesystem paths read-only;
`ProtectHome=tmpfs` hides `/home`, `/root` and `/run/user`, with exact service
paths bound back. For a HOME elsewhere, the strict filesystem protection still
applies. `PrivateTmp` supplies private writable temporary storage.
`NoNewPrivileges` and empty capability sets prevent gaining privilege through
exec. These settings do not isolate the daemon from root, the same UID or an
administrator. Namespaces/kernel support must be measured, not assumed from a
successful unit parse. Required bind sources have **no optional `-` prefix**:
a missing floor folder must fail namespace setup, never hide existing authority
and create a fresh registry. Do not “fix” that refusal by deleting the floor,
moving it into the board, or bypassing protected startup.

The service starts under `multi-user.target`, without a login, and restarts
failures after five seconds, at most five starts in a minute. A clean stop does
not restart it. Output goes to the journal, not `--log-dir`; configure bounded
journald retention as an administrator. The log-dir argument remains explicit
for command parity with Mac, but grants no Linux writable path.

#### Linux daily backup

First configure the existing SSH backup as the service account. Then print
`dibs backup schedule --system-service` with the same account, HOME and board,
and the absolute root-controlled **CLI** path. This planner reads the current
backup configuration and SSH path metadata, refusing missing configuration,
symlinked paths or non-private/non-service-owned key and known-hosts files.
It does not contact the receiver or verify that a transfer will succeed.

Stdout is `org.agenxy.dibs.backup.system.service`. Save the separately labelled
timer block from stderr as `org.agenxy.dibs.backup.system.timer`, **not appended
to the service file**. Validate both, install root:root 0644 after explicit
absence checks, compare exact bytes, then daemon-reload. Enable the timer, not
the oneshot service. `Persistent=yes` catches a missed calendar run; scheduled
backup still skips a verified transfer already stored that UTC day.

The backup must write its board: its lock, `.backup-work` pending ciphertext
and upload receipt, `backup-status.json` via atomic temporary records, and the
temporary plaintext verification stage. It cannot operate on a read-only board.
Its floor registry and upgrade copies stay **read-only**. Its exact SSH key,
known-hosts file and `/usr/bin/ssh` are exposed read-only, and network access
stays available for SSH. There is no local-destination `--write-dir` option:
today's configuration has no such destination. `DIBS_SERVICE_LOG` is absent;
output and failures go to the journal.

#### Linux checks, upgrade and removal

Follow the printed exact administrator procedure. Require absent files **and**
an explicitly not-found loaded label before a new install. An arbitrary error
does not prove absence. Compare reviewed and installed bytes, validate the
effective unit and reject unknown settings or unexpected drop-ins. Doctor
checks the root-owned generated file, loaded fragment/staleness, observed
account and sandbox properties; unavailable owner/ACL/process evidence remains
unverified, never inferred safe. It never repairs or starts a unit.

`stop`, per-user configure/backup scheduling and upgrade mutations refuse when
the selected board has a system plan. A modified file, stale loaded fragment,
drop-in or unavailable system-manager evidence cannot authorize a per-user
replacement. Stop the timer **and any running backup job**, then disable/stop
the daemon. Require explicit inactive state, MainPID=0 and no board-lock owner.
Do not merely kill a restarting process or install a competing user service.

For an upgrade, retain the existing candidate-check-before-stop, whole stopped
board copy and hash comparison, matching root-owned binary pair, outside-floor
preservation, authenticated restart and `serving-build.json` rules above.
Rollback restores the **whole** saved board and matching build while retaining
the newer cold state; it does not splice ledgers or replace authority. Removal
deletes only exact reviewed unit/timer files after stop/absence proof, followed
by daemon-reload. It preserves board, HOME, keys, floor, archives and binaries.

Before a real move, use a disposable Linux system-manager fixture to measure
both HOME layouts, actual sandbox write/privilege/temporary-directory limits,
crash/restart limits, clean stop, missing/hidden floor refusal and duplicate
supervisor rejection. Require a real SSH upload **including local archive
verification**, plus a mismatched host-key refusal with a visible failed job.
Hosted fixture proof is not a production installation, physical reboot or WAN
wake acceptance. The real host still needs every joined-computer and offline
recovery acceptance item above. No real service installation is implied here.
