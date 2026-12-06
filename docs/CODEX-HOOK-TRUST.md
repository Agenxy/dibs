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

The MCP plugin, `dibs@dibs`, is versioned by its payload and tools fingerprint.
The hook component, `dibs-hooks@dibs`, contains the three lifecycle
declarations. Its version derives from that component's bytes. The Codex
approval hash also covers those bytes, so changing the MCP plugin's skill,
server configuration, or tools no longer changes the hook hash. A change
to the hook component still requires a review.

The installer replaces the combined MCP plugin before activating the
companion. During migration it reads approval through Codex and carries it
over only for matching declarations in the verified companion with the same
MCP wiring. It uses Codex's current config version as a write precondition.
It preserves explicit disabled choices and respects an existing companion
decision. `dibs codex-hooks --trust` and Codex `/hooks` remain the review paths
for new or changed hooks.

## Loaded thread boundary

An isolated fixture used ChatGPT's bundled Codex `0.174.0-alpha.17` and its
normal plugin installer, with a local model response fixture and an MCP
hook receipt recorder. After replacing the combined plugin, the already-loaded
thread stopped calling Stop. A separate app-server could save approval for
the new bundle and a new thread ran SessionStart and Stop. The original
thread still missed Stop until the same approval write was submitted to its
own app-server. The runtime could list the new root as trusted while actual
hook execution was blocked.

For the split fixture, an already-loaded thread ran Stop after the
versioned MCP root changed. The same approved hook root remained in use.
A fresh thread reported the updated MCP tools and ran SessionStart and Stop.
The desktop app owns its loaded thread configurations over stdio. The initial
migration therefore cannot restore hooks for threads loaded before the
companion existed. New threads use the saved approval, and
`dibs doctor` reports the migration boundary after a verified installation.

The installed runtime matched
[upstream Codex revision 097a2c3a](https://github.com/openai/codex/tree/097a2c3a077df104c771fd85e4707ed8030b0579).
It checks for external plugin changes at turn construction, uses the loaded
thread's configuration when rebuilding its hook runtime, and rechecks the
selected bundle's content at execution. `config/batchWrite` with
`reloadUserConfig` reloads threads owned by the app-server that received it.
[Hook rebuild on turn entry](https://github.com/openai/codex/blob/097a2c3a077df104c771fd85e4707ed8030b0579/codex-rs/core/src/session/plugin_selection.rs#L22-L30),
[approval enforcement](https://github.com/openai/codex/blob/097a2c3a077df104c771fd85e4707ed8030b0579/codex-rs/hooks/src/engine/plugin_trust.rs#L28-L49),
[configuration reload](https://github.com/openai/codex/blob/097a2c3a077df104c771fd85e4707ed8030b0579/codex-rs/app-server/src/request_processors/config_processor.rs#L443-L467).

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
