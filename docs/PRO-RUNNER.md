# Protected macOS CI runner

The Pro can run the same `task ci` macOS gate as GitHub-hosted macOS. Pull
requests keep the hosted gate. The repository variable
`DIBS_PRO_ROUTING_ENABLED` defaults to off. Keep it off until the group rules,
account isolation and shared lease pass their checks in the actual job account.

## GitHub admission and fallback

An organization administrator creates the `dibs-pro` runner group, allows only
`Agenxy/dibs`, and selects only
`Agenxy/dibs/.github/workflows/pro-gate.yml@refs/heads/main`. The repository is
public, so public-repository access must be enabled for this restricted group.
Register only the intended macOS runner in that group with the `dibs-pro` label.
The group enforces the selected workflow before scheduling. The reusable
workflow requires a protected ref on this repository, the expected dispatch
workflow, and a dispatch event. Its first step verifies those conditions and
the commit before checkout. The gate checks the admission deadline before
taking the lease and again after acquiring it.
[GitHub runner-group access](https://docs.github.com/en/enterprise-cloud@latest/actions/how-tos/manage-runners/self-hosted-runners/manage-access)

Set `DIBS_PRO_RUNNER_ID` to the configured runner ID. Set up the
`pro-runner-router` deployment environment with ref rules allowing main and
protected version tags and no approval wait. Store `DIBS_PRO_STATUS_TOKEN`
only in that environment.
It is a fine-grained credential with `Administration: read` for this repository,
used by the GitHub-hosted routing job to read that runner's status.
The runner receives the workflow's read-only checkout token. Only the hosted
router has the workflow token with `actions: write` for dispatch and
cancellation. An absent credential, a failed status probe, a busy runner, or an
offline runner selects hosted macOS.
[Runner status API](https://docs.github.com/en/rest/actions/self-hosted-runners#get-a-self-hosted-runner-for-a-repository)

The router dispatches a separate workflow and observes the returned run ID.
The Pro may enter the gate only in the first 100 seconds after the dispatch
request. After a further 15 seconds for job status to settle, the router
cancels a still-queued run and selects hosted macOS. An assigned job reports
an expired deadline or a busy host lease as unavailable. The exact commit's
successful Pro gate satisfies the existing `gate` check. Test failures,
setup failures and an indeterminate result after dispatch fail that check.
An operator can rerun with the repository variable disabled if dispatch
status is unavailable. The worker's deadline still fences a late start.
[Workflow dispatch API](https://docs.github.com/en/rest/actions/workflows#create-a-workflow-dispatch-event),
[GitHub runner queue behavior](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#routing-precedence-for-self-hosted-runners)

The router runs on a protected main push or manual dispatch, or a manual
dispatch of `ci.yml` at a protected `v*` tag. Release publication, signing
and install checks continue to run in their existing workflows with their
existing permissions. A protected tag can request this test-only gate
without giving the Pro publication credentials.

## Account and host lease

Use a dedicated standard account that owns only the runner, workspace and CI
toolchain. macOS standard users share `staff`; protect each other user's home
and the private gate checkout with owner-only directory access. Review ACLs
and explicit private paths outside those homes. Preserve existing deny entries.
Use the owner and limited-job proofs in
[HUB-MOVE.md](HUB-MOVE.md#isolation-gate-run-as-the-actual-limited-ci-job)
for board data, keys, harness transcripts and live listeners. Add the private
gate checkout and every other user's home as denied directories. Use the
limited-job environment of the intended service, after owner preflight verifies
the exact paths exist. File and directory denials and a non-admin account are
activation prerequisites.

An administrator provisions `/var/db/dibs-pro-gate/lock` as a persistent
regular file on the local filesystem. Root owns the directory and file, and
only the runner and agent gate identities receive the read access required by
macOS `lockf`. Neither can replace or unlink the inode. Both acquire the same
lease with `/usr/bin/lockf -k -n -t 20 /var/db/dibs-pro-gate/lock <command>`.
The command keeps the lease through dependency setup and the full gate, and
exits after its children. Agent gates continue to declare
`lock:pro-dibs-gate` in Dibs for human-visible coordination. The runner uses
the filesystem lease without board credentials. Before activation, both
launch paths must demonstrate cross-user exclusion, timeout and release
after the command exits. [macOS lockf manual](https://keith.github.io/xcode-man-pages/lockf.1.html)

Provision the pinned mise and uv binaries for the runner at
`$HOME/.local/bin/mise` and `$HOME/.local/bin/uv`, and an offline-ready Python
interpreter satisfying the worker's uv script metadata. Confirm the dedicated
launchd service starts without an interactive login and stays in the intended
UID. Keep the service and
routing disabled while the actual account and group controls await proof.
