## Protocol versions

Dibs speaks **MCP 2026-07-28** (stateless core) and the legacy **2025-11-25**
path, answering whichever the client offers. Tool behavior is the same on both.

Survey refreshed **2026-12-08 (UTC)** before v0.0.20. Source predicates came
from the fetched `origin/HEAD` of each checkout. Installed versions and wire
evidence were checked separately. Rows retain their earlier wire dates where
no new session was measured.

Re-checked **2026-12-11 (UTC)** before v0.0.22 at Codex `02bf7236a`,
opencode `f7c122cc8`, pi-mono `9f219245b`, Gemini `3b93d2ada`, Hermes
`02011950f`, ext-apps `ceb8dba53` (still 2.1.0) and ext-tasks `09781e83a`:
every row's source predicate reads as before (Codex still gates on
`mcp_2026_07_28`, pi keeps `LATEST_PROTOCOL_VERSION` at 2025-11-25, opencode
has no non-test 2026-07-28 client path, Hermes still pins `mcp==2.3.0`), and
the installed versions below are unchanged. No wire session was re-measured,
so the rows keep their dates.

Re-checked **2026-12-13 (UTC)** before v0.0.27 at Codex `9596d6e4c`,
opencode `27c5682eff`, pi-mono `8c7aea3f5`, Gemini `1ae374f`, Hermes
`7de6470a1d`, ext-apps `ceb8dba` (still 2.1.0) and ext-tasks `09781e8`.
Every row's source predicate reads as before. Codex still gates on
`mcp_2026_07_28` and keeps `CoreHookMcpExecutor`. pi keeps
`LATEST_PROTOCOL_VERSION` at 2025-11-25. Hermes still pins `mcp==2.3.0`.
opencode's only new 2026-07-28 hits are type definitions in its
`packages/cli-rs` port, repeating the `auto`/`legacy` protocol option the row
already describes. Installed versions are unchanged except the ChatGPT app's
Codex CLI, now **0.177.4** (ChatGPT **26.1209.41427**). On that build, loaded
threads did not pick up re-approved Dibs hooks without an app restart, and
the app's owner IPC socket refused connections. That was measured on
2026-12-13 and is why `dibs codex-hooks` now says to restart ChatGPT. No wire
session was re-measured, so the rows keep their dates.

The fetched revisions are Codex `48c7f84d7`, opencode `e1ab2c8e9`,
pi-mono `cb8a92f81`, Gemini `47337ee`, Hermes `65fec565f5`, ext-tasks
`09781e8` and ext-apps `87bcdc8`.

| harness | protocol evidence | source and installed-build evidence |
|---|---|---|
| Claude Desktop | 2025-11-25, measured **2026-09-15** on 1.52386.6 | Its chat and local-agent clients sent `initialize`. **2026-12-08 installed bundle: 18.35363.2.** Claude Code on PATH reported **2.1.310**. The running Desktop app and its config were left alone under the owner's earlier deferral. An app-level Dibs entry shadows the Code plugin. See [plugins/claude-desktop](../plugins/claude-desktop) |
| Codex | **2026-12-08 isolated catalogs:** PATH default `initialize` 2025-06-18. App CLI default `server/discover` 2026-07-28 | PATH **0.165.0**, app CLI **0.174.0-alpha.17** (ChatGPT **26.1201.41126**). All seven `mcpServerStatus/list` probes returned 56 Dibs tools. With sharing disabled on the app CLI, the modern flag alone left stdio on legacy. The flag and per-server marker selected modern stdio, and the flag alone selected modern HTTP on both binaries. `CoreHookMcpExecutor` remains wired in fetched source, where sharing is now stable and enabled by default. Each binary's disposable `codex exec` session sent zero untrusted polls and two reviewed polls (SessionStart and Stop) against the scratch board. That measured invocation, with no registered recipient or live app wake. See [plugins/codex](../plugins/codex) |
| opencode | 2025-11-25 on historical **1.18.4** | Installed `opencode --version` reported **local** on **2026-12-08**. Fetched `e1ab2c8e9` defaults configured servers to `protocol: auto` (modern probe with legacy fallback). Attached connections without a protocol still default to `legacy`. The installed wire behavior was not re-measured |
| pi-mono | 2025-11-25 in source | Installed `pi --version` reported **0.84.2** on **2026-12-08**. The fetched hand-written client in `packages/mcp` keeps `LATEST_PROTOCOL_VERSION` at 2025-11-25. The `modelcontextprotocol` dependency-name grep under `packages/*/src` is empty. Installed wire behavior remains unmeasured. See [plugins/pi](../plugins/pi) |
| Antigravity desktop | Stdio MCP calls carrying the conversation ID, measured **2026-11-21** | Antigravity 2.34.0 read `~/.gemini/config/mcp_config.json`. An authenticated check-in enrolled an existing conversation, and a native mail wake reached that conversation while Safari stayed frontmost. The measurement did not establish a negotiated MCP version. See [setup](../plugins/antigravity/) and [delivery measurements](ANTIGRAVITY-APP-DELIVERY.md) |
| Gemini CLI | 2025-06-18 over `httpUrl`, session measured **2026-09-12**. Isolated `mcp list` connectivity probe confirmed that revision **2026-12-08** | Installed **0.54.0-nightly.20260722.gf743ab579** connected with the `mcp-test-client/0.0.1` helper (`initialize`, `notifications/initialized`, `ping`). Fetched source still defines command/runtime hooks, `session_id` and `transcript_path` inputs, and BeforeAgent additional context. This probe exercised only the installed CLI's MCP connection check. Dibs's [Gemini plugin](../plugins/gemini-cli) remains command/SessionStart-only |
| Hermes | **2026-12-08 adapter probe:** `initialize` 2025-11-25 over HTTP | Local launcher reported **0.20.2 (2026.8.16)**. In a disposable Python environment supplying **MCP SDK 1.28.1**, its `register_mcp_servers` sent `initialize`, `notifications/initialized` and `tools/list`. It registered 60 names (56 Dibs tools and four resource/prompt helpers). Sampling was disabled and no model session ran. Fetched source pins `mcp==2.3.0` |

### Harness survey, 2026-12-24 UTC

The source column records the freshly fetched `origin/HEAD` revisions. The
installed column records executable inspection on the same date. The wire
measurements above retain their original dates.

| Harness | Fetched source | Installed inspection |
|---|---|---|
| Codex | `c38deaad74` has `mcp_2026_07_28`, `codex_apps_mcp_2026_07_28`, and the wired `CoreHookMcpExecutor`. [Feature definitions](https://github.com/openai/codex/blob/c38deaad741577294d6fc4769532ec6c3d07dc79/codex-rs/features/src/lib.rs) · [Hook executor](https://github.com/openai/codex/blob/c38deaad741577294d6fc4769532ec6c3d07dc79/codex-rs/core/src/session/session.rs) | PATH **0.177.4**. ChatGPT **26.1218.51550** bundles **0.180.0-alpha.5.1**. Queue help still accepts `--thread` and `--message`. In an empty `CODEX_HOME`, the bundled CLI listed `hooks` as stable and enabled, `plugin_hooks` as removed, `mcp_connection_sharing` as stable and enabled, and `mcp_2026_07_28` as disabled by default. |
| opencode | `f75967e54b` declares `auto` as the configured MCP protocol default and lists `legacy` and `2026-07-28`. [MCP schema](https://github.com/sst/opencode/blob/f75967e54b625a24c62559073c33ae483ab0ff00/packages/schema/src/mcp.ts) | `opencode --version` reported **local**. |
| pi-mono | `a6f957f279` defines `LATEST_PROTOCOL_VERSION` as `2025-11-25`. [Protocol constants](https://github.com/badlogic/pi-mono/blob/a6f957f279b5ae6285b0e72070719d962ba17c20/packages/mcp/src/protocol/types.ts) | `pi --version` reported **0.84.2**. |
| Gemini CLI | `65067659da` pins `@modelcontextprotocol/sdk` **1.32.2**. The literal `2026-07-28` search under `packages/core/src` had zero hits. [Core dependencies](https://github.com/google-gemini/gemini-cli/blob/65067659da4db7a7f354379b7aa118b3cf2b749a/packages/core/package.json) | `gemini --version` reported **0.54.0-nightly.20260722.gf743ab579**. |
| Hermes | `02ab9d952e` pins `mcp==2.3.0`. [Dependency manifest](https://github.com/NousResearch/hermes-agent/blob/02ab9d952e4d39236f5c7d88e04b5b64df03b294/pyproject.toml) | `command -v hermes` found no launcher on the survey shell's PATH. |

Re-checked **2026-12-27 (UTC)** before v0.0.51 at Codex `b78f3a165`,
opencode `51b58b1b98`, pi-mono `295ba95ef`, Gemini `6506765`, Hermes
`95e707d1a2`, ext-apps `28501ce` and ext-tasks `09781e8`. Every source
predicate above reads as before, and the installed versions are unchanged.
No wire session was re-measured, so the rows keep their dates.

Re-checked **2026-12-28 (UTC)** before v0.0.52 at Codex `966b4b198`,
opencode `d538749b77`, pi-mono `295ba95ef`, Gemini `6506765`, Hermes
`fe37c106ab`, ext-apps `28501ce` and ext-tasks `09781e8`. Every source
predicate above reads as before, and the installed versions are unchanged.
No wire session was re-measured, so the rows keep their dates.

Re-checked **2026-12-28 (UTC)** before v0.0.53 at Codex `8eb11e410`,
opencode `beca26e8e1`, pi-mono `d5c6ac060`, Gemini `6506765`, Hermes
`da55a1bea6`, ext-apps `28501ce` and ext-tasks `09781e8`. Every source
predicate above reads as before, and the installed versions are unchanged.
No wire session was re-measured, so the rows keep their dates.

#### Codex delivery probe, 2026-12-24 UTC

I ran each installed CLI against Dibs built from `ee2aee2f`, using a private
`HOME`, `CODEX_HOME`, and loopback board and model fixtures. With
`mcp_2026_07_28` explicitly enabled, both CLIs sent `server/discover` and
`tools/list` at 2026-07-28. The following observations cover disposable
app-server threads and a cold queue admission. GUI delivery remains outside
this probe.

- **Queue admission.** After the owning scratch app-server exited, the
  exact `codex queue --thread UUID --message TEXT` form exited 0 on each
  binary. A second app-server found one matching input in
  `thread/queue/list`, with `data` and `nextCursor` in the response.
- **Rollout events.** Successful turns wrote `task_started` and
  `task_complete` with the same turn ID. A loopback HTTP 429
  `usage_limit_reached` reply produced a failed terminal turn and a
  `task_complete` record with `error.codex_error_info` set to
  `usage_limit_exceeded`.
- **Hook trust.** An unapproved scratch thread produced zero Dibs hook
  receipts. After the owner app-server saved the reviewed hashes, a fresh
  thread produced `SessionStart` and `Stop` on the scratch board. These
  receipts exercise trust and tool execution before mailbox registration.

### Harness survey, 2026-12-26 UTC

Source entries use the checkouts' fetched `origin/HEAD`. Installed versions
come from the local CLI or app bundle inspection. The earlier wire and
delivery rows keep their measurement dates.

| Harness | Fetched source | Installed inspection |
|---|---|---|
| Codex | `2c3aa99b28` retains the separate `mcp_2026_07_28` and `codex_apps_mcp_2026_07_28` flags and the wired `CoreHookMcpExecutor`. [Features](https://github.com/openai/codex/blob/2c3aa99b28a441c46d5ccff3deb0e794d7cef93b/codex-rs/features/src/lib.rs) · [Hook wiring](https://github.com/openai/codex/blob/2c3aa99b28a441c46d5ccff3deb0e794d7cef93b/codex-rs/core/src/session/session.rs) | PATH **0.177.4**. ChatGPT **26.1218.51550** bundles **0.180.0-alpha.5.1**. See the scratch rollout probe below. |
| Claude Desktop | Installed bundle inspection | Claude Desktop **19.56994.1**. Claude Code on PATH **2.1.310**. |
| opencode | `749499592f` still defaults configured servers to `auto` and attached connections without a protocol to `legacy`. The configured negotiation probes 2026-07-28 before legacy fallback. [Client](https://github.com/sst/opencode/blob/749499592f03a9d566f94e3a5feadb7f13cef7a8/packages/core/src/mcp/client.ts) · [Schema](https://github.com/sst/opencode/blob/749499592f03a9d566f94e3a5feadb7f13cef7a8/packages/schema/src/mcp.ts) | **local**. |
| pi-mono | `32ce1851c8` keeps `LATEST_PROTOCOL_VERSION = "2025-11-25"` for `initialize`. Its client also supports explicit 2026-07-28 discovery and tries it after a qualifying `initialize` rejection in `auto` mode. That path was already present at the December 24 revision. [Client](https://github.com/badlogic/pi-mono/blob/32ce1851c8520a089e300bfad3570d29b02f0fe4/packages/mcp/src/client.ts) | **0.84.2**. The installed CLI's MCP behavior remains unmeasured. |
| Antigravity desktop | Installed bundle inspection | **2.43.1**. |
| Gemini CLI | `65067659da` still pins `@modelcontextprotocol/sdk` **1.32.2**. The literal `2026-07-28` search under `packages/core/src` still has zero hits. [Core dependencies](https://github.com/google-gemini/gemini-cli/blob/65067659da4db7a7f354379b7aa118b3cf2b749a/packages/core/package.json) | **0.54.0-nightly.20260722.gf743ab579**. |
| Hermes | `1d72dad181` still pins `mcp==2.3.0`. [Dependency manifest](https://github.com/NousResearch/hermes-agent/blob/1d72dad181d9413455b90e8fa876a21a63c9d4ae/pyproject.toml) | The survey shell found no `hermes` launcher on PATH. |

Extension source checked separately. [ext-apps `28501ce9f6`](https://github.com/modelcontextprotocol/ext-apps/blob/28501ce9f6db6f3adf170915ebdbb2dac6915da3/package.json)
declares package **2.2.0** and keeps the split client, core and server SDK
2.x peers. ext-tasks remains at `09781e83a0`.

#### Codex open-tool rollout probe, 2026-12-26 UTC

The Codex [response-item schema](https://github.com/openai/codex/blob/2c3aa99b28a441c46d5ccff3deb0e794d7cef93b/codex-rs/protocol/src/models.rs),
[event schema](https://github.com/openai/codex/blob/2c3aa99b28a441c46d5ccff3deb0e794d7cef93b/codex-rs/protocol/src/protocol.rs)
and [rollout persistence policy](https://github.com/openai/codex/blob/2c3aa99b28a441c46d5ccff3deb0e794d7cef93b/codex-rs/rollout/src/policy.rs)
match the December 24 revision. The recorder change tightens Unix
permissions on new files and directories. The existing paginated policy
persists `event_msg/item_completed` in place of the legacy MCP completion
event. Dibs's [open-call reader](../internal/harnessenv/wake_tool_calls.go)
ignores `item_completed` and `thread_settings_applied`. It can close the
call from the matching `response_item/function_call_output`.

I ran a read-only stub MCP tool behind a barrier with private app-servers
and a loopback model fixture. Both installed CLIs selected paginated history
by default. While the tool was blocked, each rollout contained
`task_started` and `function_call`. After it returned, each contained
`item_completed` with a nested `McpToolCall` and a `function_call_output`
with the original `call_id`. A second run on the bundled CLI using explicit
legacy history wrote `mcp_tool_call_end` and the same response-item pair.
Each run ended with `task_complete`.

On the captured files, the Dibs 0.0.49 candidate reader at `6461de23`
reported an open call while the barrier was held, cleared it after the
reply before turn completion, and recognized the terminal event. Both the
snapshot and append paths agreed. The runtime measurement covers the stdio
MCP function call in a private `CODEX_HOME`.

### Harness survey, 2026-12-27 UTC

For the 0.0.50 release, the source column records the fetched `origin/HEAD`
revisions. The installed column records CLI version output from temporary
profiles and version metadata from the installed desktop bundles.
Wire and wake measurements retain their original dates.

| Harness | Fetched source | Installed inspection |
|---|---|---|
| Codex | `57b4f222c3` retains the separate third-party and hosted-app flags, `mcp_2026_07_28` and `codex_apps_mcp_2026_07_28`. The session still wires `CoreHookMcpExecutor`. The rollout schemas and persistence policy match the December 26 survey. [Features](https://github.com/openai/codex/blob/57b4f222c3bfeef192c998d28e20a769d102f86e/codex-rs/features/src/lib.rs) · [Hook wiring](https://github.com/openai/codex/blob/57b4f222c3bfeef192c998d28e20a769d102f86e/codex-rs/core/src/session/session.rs) | PATH **0.177.4**. ChatGPT **26.1218.51550** bundles CLI **0.180.0-alpha.5.1**. |
| Claude Desktop | Installed bundle inspection | Claude Desktop **19.56994.1**. Claude Code on PATH **2.1.310**. |
| opencode | `feb5081958` keeps `auto` for configured servers and `legacy` for attached connections without a protocol. Configured `auto` probes 2026-07-28 before legacy fallback. [Client](https://github.com/sst/opencode/blob/feb5081958f5aa1bc909d1153dcca5b7487799a3/packages/core/src/mcp/client.ts) · [Schema](https://github.com/sst/opencode/blob/feb5081958f5aa1bc909d1153dcca5b7487799a3/packages/schema/src/mcp.ts) | `opencode --version` reported **local**. |
| pi-mono | `295ba95efc` still requests 2025-11-25 when it sends `initialize`. The client supports explicit 2026-07-28 discovery and tries discovery after a qualifying initialization rejection in `auto` mode. [Protocol constants](https://github.com/badlogic/pi-mono/blob/295ba95efc37a1096fe9aea1f6ee518447968008/packages/mcp/src/protocol/types.ts) · [Client](https://github.com/badlogic/pi-mono/blob/295ba95efc37a1096fe9aea1f6ee518447968008/packages/mcp/src/client.ts) | **0.84.2**. |
| Antigravity desktop | Installed bundle inspection | **2.43.1**. |
| Gemini CLI | `65067659da` pins `@modelcontextprotocol/sdk` **1.32.2**. A literal `2026-07-28` search under `packages/core/src` found zero hits. The hook types carry `session_id` and `transcript_path` and expose BeforeAgent additional context. [Core dependencies](https://github.com/google-gemini/gemini-cli/blob/65067659da4db7a7f354379b7aa118b3cf2b749a/packages/core/package.json) · [Hook types](https://github.com/google-gemini/gemini-cli/blob/65067659da4db7a7f354379b7aa118b3cf2b749a/packages/core/src/hooks/types.ts) | **0.54.0-nightly.20260722.gf743ab579**. |
| Hermes | `9365f4c0ff` still pins `mcp==2.3.0`. [Dependency manifest](https://github.com/NousResearch/hermes-agent/blob/9365f4c0ff07ca48fd4aada27f4c186cfee82788/pyproject.toml) | No runnable `hermes` launcher on the survey shell's PATH. |

Extension source was checked separately. [ext-apps `28501ce9f6`](https://github.com/modelcontextprotocol/ext-apps/blob/28501ce9f6db6f3adf170915ebdbb2dac6915da3/package.json)
declares **2.2.0** and keeps split client, core and server SDK 2.x peers.
[ext-tasks](https://github.com/modelcontextprotocol/ext-tasks/commit/09781e83a0ff0367b7df591ceb21ad9562d0e229)
remains at `09781e83a0`.

### Codex hook continuity during upgrades, 2026-12-15

The isolation test used Dibs 0.0.27, a main build, a private `CODEX_HOME`,
and local mock model responses. Codex 0.177.4 and the bundled
0.178.0-alpha.5 kept the saved approval and delivered hooks to a thread that
had already run, a preloaded thread on its first turn, and a fresh thread.
The verified plugin root stayed byte-identical. The installer also keeps
that root when another path points to the same upgraded Dibs executable.

Changing the actual bridge path in `.mcp.json` changed the plugin bundle
hash. The hook keys and declaration hashes stayed the same. Both builds
reported the three hooks modified. After the operator approval was written
through a separate app-server, newly created threads fired hooks and
already-loaded threads remained stale. `config/mcpServer/reload` did not
restore their hooks. A `config/batchWrite` with empty edits and
`reloadUserConfig: true` on the owning app-server refreshed the loaded
threads without changing the already-approved configuration. This was
measured in the isolated app-server on 0.178.0-alpha.5. On both builds,
writing the reviewed approval through the owning server also refreshed them.

Codex main at `3c28c5550` hashes relative bundle paths and file contents.
A directory rename alone leaves the contents fingerprint unchanged, while
shipping a different manifest version or MCP command changes the bytes
included in it. Ordinary Dibs releases preserve the approved bundle when its
contents and executable entry remain valid. The operator still reviews an
actual bridge or hook change. The restart-free migration for an already
changed bundle depends on reaching the owning app-server's config reload.
The isolated test covers that RPC. A follow-up inspected the bundled desktop
transport and tested both launch modes in scratch profiles. The desktop
defaults to a private stdio child. Its opt-in Unix control socket can carry
the reload when it belongs to the thread owner. [Codex owner reload transports](NATIVE-APP-DELIVERY.md#codex-owner-reload-transports-2026-12-15)

Run [the continuity probe](../tools/codexhookcontinuity.py) with the
`--before` and `--after` binary directories and a Codex binary. Use
`--alternate-entry` to exercise the changed invocation and PATH.

The related **ext-apps** source was checked on **2026-12-08** at package
**2.1.0**. It declares the split client/core/server 2.x SDK peers. The
ext-tasks entry records its fetched revision. Both are extension-source checks.

**With connection sharing disabled, the explicit Codex stdio configuration
uses both parts.** On the app CLI, the modern flag alone left stdio on legacy
2025-06-18 on 2026-12-08. The flag and per-server marker selected modern discovery.
`dibs mcp-config` prints both parts:

```toml
[features]
mcp_2026_07_28 = true

[mcp_servers.dibs]
command = "/absolute/path/to/dibs"
args = ["mcp-stdio"]
env = { CODEX_MCP_PROTOCOL_VERSION = "2026-07-28" }
```

The similarly named `codex_apps_mcp_2026_07_28` governs the host-owned apps
server. For an HTTP `url`, the Dibs feature alone selected modern discovery on
both installed Codex binaries in the 2026-12-08 probe.
`mcp_connection_sharing = true` selects `DiscoverLocalStdio` for eligible local
stdio servers. The bundled app CLI now enables it by default, and the probe
observed modern discovery without the feature or marker. Resource tools can
issue real reads. Explicit catalog queries and automatic startup are separate
measurements.

The private app-server probes explicitly requested the full
`mcpServerStatus/list` catalog. Both protocol paths sent `resources/list` and
`resources/templates/list`. The separate lifecycle probes ran disposable CLI
sessions with a loopback model fixture. Each test used a private Codex home
and a scratch board.

**If you are an agent reading this:** do not edit your operator's harness
configuration. Mention a relevant limitation once and continue; Dibs serves
both paths, and your own tool calls do not depend on a migration.

### Cloud workers

**Guest access is shipped but not yet supported.** Invites remain `INCOMPLETE`
until a supporting bridge minimum is set in a later release. No installed cloud
harness or WAN deployment has been accepted; the instructions below describe
the implemented scope, not a ready-to-use provisioning recipe.

Do not put the board's shared secret into a cloud container. Configure a
separate invite-only listener once: `dibd --public-url https://board.example.com`
behind a TLS proxy forwards to loopback `127.0.0.1:4778`, NOT the private board
port. Alternatively use `--public-host board.example.com --acme-accept-terms`
with public port 443 reachable for ACME. That explicit flag is the operator's
acceptance of the CA terms; live certificate issuance is not tested locally.

A local agent calls `invite(token)` to issue a worker and its paste-ready
configuration. Default policy permits four live children, own-ID-prefixed names
and seven days; coordinators can choose new unprivileged names. The CLI uses
`DIBS_TOKEN` for the same authority (`dibs invite <name>`); without it the human
must prove admin access. Allow the recipe's host in the cloud network allowlist.
Register with its exact name and your retained nonce, and keep its returned
agent token. The public surface is POST `/mcp` plus scoped `/files/`
capabilities, always remote and pull-only; it never exposes private board
routes or hub paths. Revoke
with `dibs invite revoke <name>` or `--issued-by <issuer>`; closing the issuer
also revokes its children. [Deployment and scope](NETWORK.md#9-agents-in-the-cloud).

**If you are the operator:** there is no urgency. Dibs serves both paths, all 66
tools behave identically on either, and deprecated features are guaranteed for at
least twelve months from the 2026-07-28 publication.

The practical consequence for Dibs is that the legacy path is **load-bearing,
not vestigial**, and removing it would break legacy-only hosts and default
configurations still using it.

### What Dibs implements from the 2026-07-28 core

Verified against a running daemon, not assumed:

- **No handshake required.** `tools/list` and `tools/call` work with no
  `initialize` at all, which is the point of the stateless core.
- **`server/discover`** for capabilities and instructions.
- **Per-request protocol version and client identity**, by header or in `_meta`.
- **The handshake/stateless split kept honest.** `initialize` negotiates only
  versions the handshake can carry; a client that offers `2026-07-28` there gets
  a counter-offer of `2025-11-25` rather than agreement, because that revision
  *retired* the handshake. The reference SDKs encode the same split
  (`HANDSHAKE_PROTOCOL_VERSIONS` vs `MODERN_PROTOCOL_VERSIONS`).
- **Cacheable list results**: `ttlMs` and `cacheScope` on `server/discover`,
  `tools/list`, `resources/list` and `resources/read`. Dibs has more to re-fetch
  than most servers: 66 tools whose descriptions carry real corrective detail, re-fetched on every
  cold path once there is no session to hold them. Static results are hinted for
  an hour and marked `public`; the board is hinted for two seconds; **an agent's
  mailbox is `private`**, because `public` would let a shared gateway serve one
  agent's mail to another.
- **Subscriptions** (SEP-2575) on both paths, so a client learns about a change
  immediately rather than waiting out a TTL.
