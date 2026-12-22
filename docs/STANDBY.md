# A cold standby and fenced promotion

Dibs is one writer by design (NETWORK.md §1). It has no replication, no
quorum and no witness, and this document does not add any. What it gives a
hub that must survive the loss of its machine is a **cold standby**: a second
machine holding a recent, consistent copy of the data directory, and a
procedure for promoting that copy which guarantees the old primary can never
write again. Mail, claims and declarations written after the last copy are
lost on promotion. That is the price of one writer, and the procedure
says so rather than hiding it.

Status: a runbook, rehearsed on a scratch hub before it is trusted with a real
one. Automatic failover needs a lease and fencing that Dibs does not have; see
"What this does not do".

## What a copy is

For routine encrypted copies of a running board, see [Daily encrypted board
backups](BACKUP.md). For raw copies, keep the whole data directory as a unit.
None of these files can be substituted from anywhere else:

| File | Why it must come along |
|---|---|
| `node_id` | the ledger's identity; the ledger refuses to open under another |
| `key` | the at-rest key every ledger record and blob is encrypted with |
| `ledger.jsonl`, `snapshot.dibs` | the state; the snapshot plus the ledger tail is the board |
| `blobs/` | attachment bytes, outside the replay model |
| `local.secret` | the credential every joined machine already holds |
| `tls-ca.pem`, `tls-ca-key.pem`, `tls-cert.pem`, `tls-key.pem` | the board CA every joined machine has pinned |
| `invites.json`, `admin.hash`, `dibs.toml` | issued invitations, the board's admin password, its configuration |

**Take a raw directory copy while `dibd` is stopped or from an atomic
filesystem snapshot.** Never `rsync` a running board. Compaction writes the snapshot and
then trims the ledger, so a live copy can catch one without the other: a
snapshot newer than its ledger, or a ledger trimmed past its snapshot.
Neither is a board. The two safe forms:

- **Stopped copy.** On the primary: `dibs stop`, then
  `rsync -a --delete <dir>/ standby:<dir>/`, then start it again through its
  service (never `launchctl kickstart`). The board is down for the length of
  the rsync, which after the first copy is seconds.
- **Filesystem snapshot.** On ZFS, btrfs or APFS, an atomic snapshot of the
  volume holding the directory is a consistent copy without stopping, because
  the snapshot and ledger are each written with fsync and rename. Send the
  snapshot, not the live directory.

Exclude `lock`, `dibd.sock` and `dibd.log` from the copy. A dead daemon's
`lock` is harmless, but the standby should start from a clean one.

For a scheduled live capture, use the daily backup job. The interval
between verified cuts bounds the data you are prepared to lose.

## Keeping the standby cold

The standby holds the directory and **does not run `dibd` on it**. Two daemons
on copies of one directory are two writers of one ledger: each appends records
the other never sees, under the same `node_id`, and the hash chains fork. No
later step can merge them. Nothing in Dibs can detect two daemons on two
machines that share a `node_id`; the per-machine `~/.dibs-run` check sees
only its own host. The procedure is the guard.

On the standby, install the same Dibs version as the primary, and do not
enable a service for that directory.

## Fencing, then promotion

Promotion is two steps, and the order is the whole procedure: **fence the old
primary, then start the standby.** Never the reverse, and never the second
step without proof of the first.

**1. Fence.** Make it impossible for the old primary to write to its board
again. Use whichever of these is available, strongest first:

- The primary is reachable. Disable or unregister its supervisor so the
  daemon cannot restart. Stop the writer if it is still running, verify it
  has exited, then move its data directory aside
  (`mv <dir> <dir>.fenced-<date>`).
- The primary is unreachable but its power is controllable: power it off at
  the PDU, hypervisor or IPMI, and keep it off until the move-aside above
  has been done.
- If you can only isolate the primary from the network, wait until you can
  fence its writer. Local processes may still write while it is isolated.

Record which fence was used and when. If none can be applied, **do not
promote**: a board that is down is recoverable, and a forked board is not.

**2. Promote.** On the standby:

1. If the latest copy is a filesystem snapshot, restore it to the data
   directory. If it is a stopped copy or a verified encrypted restore,
   place the cold directory at its intended destination.
2. Start `dibd` with the same `-dir`, the address clients will reach, and
   `-relocate`. The directory records the computer that served it, and a
   daemon that finds itself on another one refuses to start without that
   flag: every id the copy remembers names the OLD computer, and a daemon
   that adopted them would serve as that computer, reading its agents as
   local here. `-relocate` records those ids as departed instead, so the
   old computer's agents stay its own and it can rejoin as a joined host
   under the same id (NETWORK.md §6). Agents may still carry the ledger's
   node ID on the original hub. The destination proves its own HostID with
   its machine-local binding. A fresh answer from a running local Supgang
   can seed that binding if none exists. A container whose
   machine-id is regenerated on every recreation should set
   `DIBS_MACHINE_ID` to something stable, or each recreation reads as a move.
   If that address differs from the primary's, `dibd` issues a new leaf
   certificate for it from the copied CA. Joined machines pinned the CA, not
   the leaf, so they trust it without a new `dibs trust`.
3. Run `dibs doctor` there. It must report the ledger chain intact.
4. Install the service for the directory, so the promoted board survives a
   reboot.

**3. Repoint clients.** How depends on how they named the hub:

- **By Supgang peer name** (`dibs mcp-config --board <peer>`): if the standby
  is the same Supgang peer, nothing changes. Otherwise rejoin with the new name.
- **By an address that moved with the hub** (a floating IP, or the same
  IP reassigned to the standby): nothing changes.
- **By a fixed address that did not move**: rejoin each machine with
  `dibs mcp-config --board <new host:port>`. Its data directory is named
  after the address, so this is a new directory: copy `local.secret` and
  `trusted-certs.pem` into it from the old one.

A floating address or a Supgang name is worth arranging before the day it is
needed.

**4. Verify.** From one joined machine, check in, send mail to an agent on
another machine, and take and release a claim. Then read the board and
confirm the agents and open requests you expected, as of the last copy, are
there.

## Rejoin the former primary with its default profile

After promotion, the former hub can join as a client while keeping the
profile path its plugins and hooks already use. Disable its service, stop
its old daemon and verify it is gone, record the selected directory (`dibs doctor`), and move that
whole directory to a fenced sibling path. On macOS, keep the bundled service's
`data_dir` pin pointing at the original path. Disable the daemon background
item before moving the directory. The pin still selects the client profile.

On the former hub, run the following with the address visible on that machine
and the board key pin from the promoted hub. Give `--from` a working copy of the immutable retained source because
the command writes the join fence there. For a forwarded `[join]` listener,
use the local HTTPS address and the pin from `dibs fingerprint --join`.

```console
dibs mcp-config --board https://127.0.0.1:5779 --default --from <working-copy-of-fenced-dir> --pin <hub-key-pin>
```

An agent holding the hub board's **admin** role can mint the credential without
a human join step: call `host_credentials(token, action: "add", host_id:
<printed former-hub HostID>, label: <label>)` on the hub. The existing human CLI
route, `dibs host add … --host-id …`, remains available. Use the former hub's
recorded HostID so existing rows continue to belong to that machine. The admin
agent receives the secret once; transfer it directly to the protected importer,
never through Dibs mail or logs. Repeat the printed joining command with
`--credential-stdin` and pass the credential on stdin. The command checks the
pinned HTTPS service and reads the credential’s HostID and hub node ID. Upgrade
the hub first if the command reports that either identity is unavailable.
Before publishing the client profile, the command records the verified hub URL,
key pin, node ID and stopped ledger serial in `relocated-hub.json` inside the
fenced directory. A daemon refuses to serve that directory while the marker
exists. If profile publication is interrupted after the marker is saved, retry
the join with the same fenced directory. The command copies the saved harness
nonces and local wake commands from the fenced directory. It refuses any live
daemon on the selected path and any directory that still contains a board. A bundled
daemon restarted against the joined path refuses to serve there.

Run `dibs doctor` from the normal environment and restart the harnesses so
long-lived bridges reconnect to the hub. Use `dibs host-bridge` on the former
hub if it should receive joined-host wakes.

### Roll back to a local board

**To retain newer mail and claims, return the current board, not the original
fenced cut.** The order is:

1. Stop the joined host bridge and close the harness bridges on the returning
   computer. Retire its forward **before** stopping the promoted hub: an open
   forward must not lead a client back to a newly restored local listener.
2. Fence the promoted hub using the procedure above. Verify its daemon has
   exited; take the whole consistent stopped directory, excluding `lock`,
   `dibd.sock` and `dibd.log`. Do not mix individual identity, key, ledger or
   snapshot files from the original cut into it.
3. Move the returning computer's joined profile aside as a unit. Restore the
   **current** stopped board to the original path selected by its service pin.
   Adjust its configured listener address if necessary.
4. Verify that this computer has its machine-local binding for the board.
   Before moving profiles, enroll each existing computer with
   `dibs host bind --from <its-original-profile>`. A destination without an
   existing profile or HostID can create one with
   `dibs host bind --new-board <staged-stopped-copy>`. Keep the binding on
   the computer that created it, outside the copied board and its backups.
5. With the other hub still fenced, start once with:

```console
dibd -relocate -dir <restored-current-dir>
```

The freshly confirmed local HostID is removed from the departed set. When the
board returns to its original computer, its ledger node ID also becomes a local
alias. The first departure records that computer's fingerprint in
`ledger_host_machine`. It travels with the board and identifies the original
alias after the destination proves its own HostID. The computer being left is
recorded as departed so its agents stay remote. The returning agents keep
their mailboxes and claims, and any rows under the ledger alias adopt the
local HostID. Run `dibs doctor`, verify both periods' mail and
claims, then put the local service back into use. Do not run two writers.

#### Interrupted relocation

`relocation-pending.json` is a durable transaction marker, separate from the
join fence below. It preserves the source host ids before any identity file is
removed. A normal start, replay check, or `-unfence` refuses while this marker
exists; it names the exact `dibd -relocate -dir …` recovery command. Keep the
other hub fenced, verify the local binding, and repeat that command. It
also works when the machine fingerprint was already updated before the crash.
The marker is cleared last, after identity settles and before serving or
writing a ledger operation. An unreadable or malformed marker refuses; do not
guess its contents or remove it to make a daemon start.

**Use the same version on both computers. Older `dibd` versions ignore the
pending-relocation marker.** Downgrading a half-finished move is not a recovery
procedure, and no guard here can make an older reader honor a new marker.

A restore uses the credential pairs valid at the selected backup's cut.
Restoring an older backup can reactivate pairs that were rotated afterward.

#### Lossy fallback: the original fenced cut

If deliberately discarding post-promotion writes, restore the **original**
fenced directory instead. This is a lossy fallback, not the no-loss order
above: newer mail and claims are absent, and must be accounted for explicitly.
After the promoted hub is fenced, if that original cut carries
`relocated-hub.json`, clear only its join fence:

```console
dibd -unfence -dir <restored-dir>
```

This command clears only the join fence and exits; it cannot bypass a pending
relocation transaction. Start the local daemon through its service and run
`dibs doctor`. If abandoning the
joined profile permanently, revoke its enrollment on the hub before removing
its saved credential.

## Rehearse it on a copy

Run the whole procedure against a copy before relying on it:

1. Take a stopped copy of a scratch hub to a second machine.
2. Write some mail and a claim on the primary after the copy, so the loss is
   visible.
3. Disable the primary supervisor, stop and verify the writer, then move its directory aside.
4. Promote the standby, repoint one joined machine, and verify as above.
5. Confirm the post-copy mail and claim are absent. That is the loss window,
   measured.

## What this does not do

- **Automatic failover.** Promoting needs a person, or an agent the person
  has granted it, who can prove the fence. Making it automatic needs a lease
  the primary must renew to keep writing, and a fence the standby can apply
  without the primary's cooperation. Dibs has neither yet.
- **Zero data loss.** Everything written after the last copy is gone.
- **Detecting a fork.** Follow the order above. The local marker protects the
  directory named by the completed join. Copies made before the marker was
  written still need to be fenced by the operator.
