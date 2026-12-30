# Private-data audit

`dibs doctor` audits metadata, not private contents, and never repairs permissions
or removes retained copies. `--private-path` adds custom backups, monitor state or
credentials to the normal automatic coverage. It does not waive the checks on
those paths, even if they happen to be named `rollback-*`.

The selected board is checked first, followed by explicit paths and other known
state locations, then sibling `HOME/.dibs-*` profiles. Retained program directories
receive their existing owner/type/private-parent boundary check **after** current
private state. Their intentionally public software contents are not credentials
and are not traversed. Private backups and credentials have no such exception.

Traversal reads at most 64 names per directory batch, holds at most 64 directory
descriptors for a tree, and remembers at most 256 root scopes. It does not build a
whole-directory listing or a set of every visited file. Finding detail is limited
to 128 folder/cause groups and eight example names per group. Additional unsafe
objects are still counted and reported as problems, not silently discarded.
Fallback-log notes are bounded the same way.

The work guard is 1,000,000 metadata/discovery entries; the time guard is 30 seconds,
checked between metadata operations. Time is cooperative: an operating-system
filesystem operation that itself blocks cannot be preempted by this check. There
is no helper process or abandoned scanning goroutine. Directory order is the
filesystem's order, not a sorted list. The audit is not a filesystem snapshot.

JSON and the existing `--verbose`/`-v` text mode retain every root's private scan
and retained-program boundary status, along with checked counts. Default text
summarizes completed folders, metadata checks and retained program copies in one
line; only partial, unstarted or failed scopes are listed separately. Absent
optional roots are silent in default text, but still distinguished from failed
lookups or explicit missing paths in the full record. A budget, vanished folder or failed
enumeration sets `incomplete` in JSON, adds a problem, and prevents a healthy
verdict. The report names the unfinished directory chain/next entry when stopped
by a guard; unenumerated sibling profiles and their unknown remaining count are
explicit. A completed scope is evidence only for that scope at scan time.

For a partial scan, inspect the named failed paths' ownership, modes, links and
ACLs using the operating system's tools without following links. Correct an
identified access or directory-change problem and rerun. For a large tree, audit
the unfinished folders separately; `--private-path` puts additional detail after
the selected board, so it does **not** promise to bypass an oversized selected
board or make an otherwise partial global scan complete. Do not delete old copies
just to silence a warning.

## The configuration exception

The audit reads `dibs.toml` once, outside traversal, only to discover the configured
external TLS-key **path**. It checks that configuration's metadata first, opens a
no-follow descriptor for the same owned regular file, and reads at most 1 MiB plus
one overflow-detection byte. An already oversized file is not opened. An unsafe,
unreadable or undecodable configuration has its own finding; the rest of the scan
continues and states that the external TLS key was not checked. Parser errors are
not echoed, because they can contain values.

The audit uses the shared configuration type but does not validate a certificate
pair or read any key, ledger, credential, mail, blob or log contents. Normal doctor
configuration checks outside this audit and the daemon's configuration loader are
unchanged. There is no retention or cleanup policy implemented by this change.
