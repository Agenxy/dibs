# Codex hook approval and plugin identity

Codex approves plugin content, not a Dibs release. Dibs must preserve an approval
when the approved bytes are unchanged and must disclose the need for a new
review when they change. It never copies approval to changed content.

## Measured contract

On 2026-10-29, the bundled ChatGPT CLI at
`codex-cli/CodexCLI.app/Contents/MacOS/codex` reported
`0.165.0-alpha.1.2`. A private HOME/CODEX_HOME fixture used the actual plugin
installer and supported app-server trust operation. Changing only the old Dibs
build stamp left all three hook keys and declaration-hash halves unchanged;
the shared bundle-content hash changed and each trusted hook became modified.
This measured metadata approval, not hook execution or mail delivery. No app
thread or agent turn was started.

The inspected upstream revision is
[`4bc746c94fce95ec7ca5f1a91a786156d240c8a2`](https://github.com/openai/codex/tree/4bc746c94fce95ec7ca5f1a91a786156d240c8a2):

- [Plugin keys](https://github.com/openai/codex/blob/4bc746c94fce95ec7ca5f1a91a786156d240c8a2/codex-rs/hooks/src/declarations.rs#L35)
  use plugin ID and relative source path, followed by event/group/handler indices.
- [Declaration hashing](https://github.com/openai/codex/blob/4bc746c94fce95ec7ca5f1a91a786156d240c8a2/codex-rs/hooks/src/engine/discovery.rs#L981)
  uses the event and normalized matcher/handler declaration.
- [The listing identity](https://github.com/openai/codex/blob/4bc746c94fce95ec7ca5f1a91a786156d240c8a2/codex-rs/hooks/src/engine/discovery.rs#L838)
  combines that declaration hash with the plugin content hash.
- [Bundle fingerprinting](https://github.com/openai/codex/blob/4bc746c94fce95ec7ca5f1a91a786156d240c8a2/codex-rs/hooks/src/engine/plugin_fingerprint.rs#L15)
  includes relative names, entry types, sizes and file bytes, with explicit
  exclusions for generated Python/runtime artifacts.
- [Execution verification](https://github.com/openai/codex/blob/4bc746c94fce95ec7ca5f1a91a786156d240c8a2/codex-rs/hooks/src/engine/plugin_trust.rs#L28)
  compares freshly measured content with approval; changed content is refused.

Consequently, changing a versioned root alone does not explain the finding.
The old installer changed `plugin.json` and `.dibs-tools.json` on each Dibs
build. Fixing only the hook body or command cannot undo those content changes.

## Dibs content identity

The installer stamps new roots with the plugin contents and the tool schema
fingerprint at installation. The fingerprint in a verified root is provenance.
For a subsequent install, Dibs reconstructs the expected bundle using that
root's existing stamp and verifies its receipt, exact file inventory and
every byte. When the result matches, the installer keeps the original
`dibs@dibs` root and its approval. Doctor uses the same comparison.

A modified hook, skill, README, MCP command or other payload input still
changes the plugin version. Codex controls approval of those bytes. A configured
marketplace source outside the verified install remains an explicit conflict.
The legacy build-stamped bundle still follows its migration and review path.

### Verify a thread loaded before the install

On bundled Codex `0.174.0-alpha.17`, the running app-server builds plugin
selection from the configuration its thread captured when it started.
A thread configured with `dibs@dibs` alone cannot discover a second plugin
added later. The regression probe starts the first thread and verifies its
Stop hook before running the updated Dibs installer. Afterward it requires a
Stop receipt on each task in that same thread. It starts the first task in a
second thread that loaded before the install and requires one SessionStart
and one Stop. A fresh thread must fire both hooks once and see the updated
tool definition. This passed on bundled
Codex `0.174.0-alpha.17` and standalone Codex `0.165.0`. It also checks the
original directory identity, exact bytes and saved hook approval. The model
response comes from an isolated loopback fixture.

Use two directories containing `dibs` and `dibd` builds with the same plugin
payload and a different served tool schema:

```sh
uv run tools/codexhookcontinuity.py --codex "$CODEX_BIN" \
  --before "$BEFORE_BIN_DIR" --after "$AFTER_BIN_DIR" --tool "$CHANGED_TOOL"
```

If both catalogs have the tool, pass `--description-contains` with text from
its changed description. Pass `--historical-split` with the directory containing
the #728 `dibs` binary to exercise its real install and rollback before the
upgrade. The original app-server and threads stay loaded through the rollback.
The probe fails if setup already sees the updated definition. Its private
directory contains the daemon and app-server logs.

## Stalled work notices

Dibs can tell a coordinator about declared work after an observed wake offer
when work has aged past the board's stalled threshold and no finishing hook
has been observed for that session. The notice reports the declaration and
its age. An authenticated check-in or a committed lifecycle event can observe
this condition. On a quiet board it waits for the next such event. A pending
observation survives a daemon restart. Observations first made after restart
require fresh wake evidence.

The notice points the coordinator to `diagnose_wake(agent:...)`. Its
`finishing_hook` field compares the current binding's last observed Stop or
SessionEnd with the latest Dibs wake offer. `not_observed` means the daemon
has a wake offer and has seen no finishing hook since that offer. `unknown`
means it lacks a comparable wake offer. Hook installation and approval
require separate evidence. If an expected hook is confirmed missing, the
person can inspect the harness on that machine with `dibs codex-hooks`.
