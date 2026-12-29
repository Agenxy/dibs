# Explicit early retirement of old recovery entries

This is a local human/admin command, not automatic compaction. It changes
implicit recovery for one explicitly selected registered name. Keep its private
recovery copy. Never put that file, a nonce, or a token into a report or message.

`dibs recovery-cache` reports bytes, the 160 MiB write limit, and each exact name's
scope count, use-record count and distinct-value count. `--json` provides the
same counts for tools. Reporting does not change the file. Doctor warns above
40,000,000 bytes and identifies the name with the most untracked scopes.

After reviewing the counts and the board, the administrator can run:

```
dibs recovery-cache --retire NAME
```

Zero-row retirement and restore exit successfully but explicitly say that nothing
was retired/restored for the selected name. JSON receipts name the operation and
give zero affected-row counts.

The command takes the existing cache writers' lock, re-reads the file, and asks
the local board at execution time. An open seat, including an archived but
resumable seat, refuses retirement. A name alias/ID also counts as a match.
`--allow-board-unavailable` explicitly accepts an unavailable board; it does
not override a known open seat, wrong board identity or authentication refusal.
This is not a fleet freeze: an identity can change after the board snapshot.

Only recognized scoped rows for that exact name with NO use record are eligible.
Any use-record presence, even damaged/unknown, protects the scope. Owner fences
and every scope they reference remain. Other names, managed records and unknown
rows remain. Removed credential values remain under a retention-only reserved
key, which is never an automatic credential pool for other scopes.

Before replacing anything, the command writes and syncs a 0600 private copy beside
the cache, checks its bytes and hash, and syncs the directory. It prints the copy's
path and the exact undo command before replacing the cache. The receipt contains
counts and hashes, never values. No program path deletes that private copy,
including a failed operation. Interrupted/incomplete copies must be reviewed,
not treated as verified copies merely because a pathname exists.

The printed command uses `--restore` with the copy's full absolute path and
`--name NAME` for the exact retired name. Under the writer lock it recomputes that
name's eligible removed rows from the copy and ONLY adds those that are missing.
If one of those rows now has a different value, the entire restore refuses.
Unrelated sweep/use records can change normally; unrelated rows removed by
housekeeping do not come back. Every row saved since retirement remains;
retirement markers remain too, and
the restored scopes' own rows take priority over them. The copy is retained.
Do not replace the whole live file with the copy: that could erase later saves.
When this name's marker identifies the selected copy, restore verifies its full
hash before changing anything. A later or otherwise unrecorded private copy is
explicitly reported as `copy_identity: "not-recorded"`, not marker-verified.

An updated bridge with no own-scope credential for a retired name refuses the
implicit registration before forwarding it. Supply the existing nonce/pin if
you have it, or ask the administrator to use the printed recovery command.
Existing own-scope credentials and explicitly supplied credentials still work.
The marker keeps the first recovery-copy identity; a later explicit retirement
prints its own newer copy/undo command without replacing the original marker.

**Known old-client limit:** a bridge older than this version preserves but does
not understand the marker and could register a second seat for this name. The
preview and receipt disclose that limit and report known older attached bridges,
or unknown when there is no adequate board evidence. That count never blocks the
command and is not proof that every dormant client has upgraded. Old writers may
reintroduce entries. This command does not impose a new daemon admission rule.

The raw undo copy is omitted from ordinary filtered board backups, whose
credential-selection policy is unchanged. Keep the raw copy privately if you
need exact undo. Real-cache retirement is an explicit operator action after
review; building or installing this command never runs it.
