# Daily encrypted board backups

Schedule backups on the hub under the account already running the board.
A daemon-owned Unix socket captures a committed ledger prefix and its matching
snapshot without a service outage. The capture keeps referenced blobs available
until copied, verifies replay and blob contents, and retains recovery credentials
for live mailboxes. Configuration and board credentials travel inside the
encrypted archive. Logs, rollback directories, plaintext attachment copies,
temporary files and client caches stay on their original machine. The manifest
counts unclassified top-level entries and includes a short sample of names.

## Enroll three computers

1. **Hub and archive receiver.** On each, obtain its fingerprint with
   `dibs backup machine-id`. On the hub, run `dibs backup signing-key`
   with the normal board data directory selected. Record the public signing
   key on the recovery computer using the operator's authenticated channel.
   Keep this exchange independent of the archive receiver.
2. **Recovery computer.** Use a separate computer for the private recovery key.
   Pass the two fingerprints and the hub's public signing key to:

   ```console
   dibs backup keygen --hub HUB_ID --storage ARCHIVE_ID --signer HUB_PUBLIC_KEY --out RECOVERY_DIRECTORY
   ```

   Copy only `backup-recipient.json` from that directory to the hub. Keep
   the original enrollment alongside `backup-recovery.agekey`, with an
   optional offline copy of both. Restore uses this original enrollment to
   verify the archive's author. Keep the private key off both the hub and
   the archive receiver. Dibs checks the enrolled fingerprints and warns
   if the standard recovery key file appears in the board directory.
3. **Archive receiver.** Create a 0700 archive directory for this board under
   the existing receiver account. Generate a dedicated OpenSSH transport key
   on the hub and enroll only its public key on the receiver. Apply a fixed
   command and OpenSSH's `restrict` option on that key's `authorized_keys` entry.
   Use absolute paths for the binary and archive directory.

   ```text
   restrict,command="/path/to/dibs backup receive --dir /path/to/archive --keep 30" ssh-ed25519 PUBLIC_TRANSPORT_KEY
   ```

   That key can add and list backups. The configured receiver controls pruning.
   Obtain the receiver's SSH host key through a trusted channel and put it
   in a dedicated `known_hosts` file on the hub. [OpenSSH authorized_keys format](https://man.openbsd.org/sshd.8#AUTHORIZED_KEYS_FILE_FORMAT)
4. **Hub.** Use the public enrollment, dedicated transport key and pinned host key.

   ```console
   dibs backup configure --recipient PUBLIC_ENROLLMENT --host ACCOUNT@ARCHIVE_HOST --ssh-key /path/to/transport-key --known-hosts /path/to/known-hosts
   dibs backup run
   dibs backup list
   dibs backup schedule --install
   ```

   Use `--port` if the receiver uses a separate SSH port. The daily job starts
   at 03:30 local time by default. Run the installer again with `--hour` and
   `--minute` to change it. The previous generated unit is kept as `.replaced`.
   That last command is for a per-user installation only. For the dedicated
   macOS system account, use the print-only plan below instead.
   The per-user job uses a user LaunchAgent or a persistent
   systemd user timer and makes no agent wake calls. On macOS the account
   needs a logged-in user session. On Linux the timer needs an active user
   manager. [Apple launchd scheduling](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/ScheduledJobs.html) [systemd timer behavior](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)

The hub uses age to encrypt for the recovery key and a one-use verification
key. It decrypts the finished ciphertext with the one-use key and checks replay
and blobs in the private board directory before signing and sending it. The receiver fsyncs and hashes the
stored ciphertext before publication. A manual `dibs backup run` takes a
fresh cut, including on move day. The scheduled job reports a skip if the
enrolled hub already stored a verified copy that UTC day. The receiver keeps
the newest copy for each of the latest 30 successful UTC days, plus up to two
extra copies on the newest day. Additional runs leave the older dates intact.
`dibs doctor` reports a missing backup, the latest failure, or a verified cut
older than 36 hours. Check the private `backup.log` in the board directory after a failed scheduled
run.

One observed board's snapshot, ledger and referenced blob directories total
about 25 MB. That is roughly 25 MB sent daily and up to 800 MB for 32 copies,
plus filtered credentials, controls and archive overhead. A working daily schedule
puts about one day's writes at risk. Use the timestamp on the verified cut to
measure the actual loss window.

## Daily job for the macOS system service

Use the **same dedicated non-admin account, group, HOME and board directory**
as the server. Enroll and verify a manual backup under that account first.
Neither this command nor server configure installs anything or runs sudo:

```console
dibs backup schedule --system-service --user <service-account> --group <service-group> --home <absolute-service-home> --dir <absolute-board-dir> --program <absolute-root-controlled-dibs> --log-dir <absolute-root-controlled-private-log-dir> --hour 3 --minute 30
```

Save stdout as `org.agenxy.dibs.backup.system.plist` in the review directory.
Stderr says **nothing was checked on this computer** and prints the exact
administrator install, load, inspect, stop and remove commands. Review it with
the server plan using [the system-service procedure](HUB-MOVE.md#system-service-under-a-dedicated-account).
The separate system label prevents confusion with the per-user timer or
server. Its arguments are the absolute CLI, `backup run --scheduled`; its
calendar is daily at 03:30 local time by default. It has no KeepAlive loop,
shell or agent-wake call, and bootstrap does not request an immediate run.

The administrator verifies root control of the CLI and **every ancestor**,
the account's non-admin status and the loaded job. Prepare account-owned 0600
`backup.stdout.log` and `backup.stderr.log` under a protected private log
parent. Keep the board and home 0700, and the backup configuration, signing
key, SSH key and dedicated known_hosts private without extra ACL grants.
The recovery private key stays on the separate recovery computer, never in
the service account's board or home. `doctor` reports whatever it can read
without root; missing account, loaded-job, ACL or key evidence is not checked.
Do not relax permissions to make another account's diagnostic pass.

Boot service does not make a powered-off Mac back up. launchd coalesces a
calendar event missed during sleep when the computer wakes; a powered-off
computer must reach a later schedule. Qualify volume unlock, networking and
receiver availability, and measure an actual scheduled result. See
[Apple's scheduling guide](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/ScheduledJobs.html).
`--scheduled` still skips an already verified UTC day; a manual run still
takes a fresh cut. Before server update or rollback, bootout this exact backup
job as administrator, then stop the server. Reload backup only after the board
is verified again. Remove only the reviewed plist after successful bootout;
retain its keys, board, logs and archives.

## Restore and promote

On the recovery computer, obtain the chosen `.age` and matching
`.age.receipt.json` using the receiver account's ordinary authorized file
access. `dibs backup list` returns the archive filename. The restricted upload key has no download command. Use the original
key and enrollment from the recovery directory.

```console
dibs backup restore --archive BOARD.age --receipt BOARD.age.receipt.json --identity RECOVERY_DIRECTORY/backup-recovery.agekey --out NEW_BOARD_DIRECTORY
```

Restore verifies the pinned hub signature, archive length and SHA-256, then
decrypts and strictly replays the archive and verifies the retained blobs. It
shows the timestamp and serial of the verified cut. An earlier genuine archive
is still valid, so compare its timestamp and serial with the recovery point you
expect before promoting. Copy the verified cold directory to the destination
using a private, authenticated transport. Its files contain live credentials.
Keep the working copy and any cold rollback copy private.

A protected board requires the
[offline signed restore procedure](HUB-MOVE.md#restore-a-protected-board-after-ordinary-hub-loss).
For a legacy board, use the relocation procedure below.

Follow [Fencing, then promotion](STANDBY.md#fencing-then-promotion). Disable
automatic restart on the old primary, stop and verify the writer is gone, move
its directory aside and record the fence before starting the replacement with
`dibd -relocate`. If you later use `mcp-config --from`, give it a working
copy of the fenced source directory. It writes a join marker into that copy.

A promoted hub needs its own backup enrollment and signing key before its
daily job can run. Set up a separate archive folder for the promoted hub
so its move-day uploads cannot prune the old hub's final copy. Configure the
job on the promoted hub. Keep the prior public enrollment with the recovery
key for any retained archive made by the previous signer.
