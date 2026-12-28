## Install

Listed in the official [MCP Registry](https://registry.modelcontextprotocol.io)
as `io.github.Agenxy/dibs`, which is where a harness or an agent looks up a
server it has not been told about:

```sh
curl 'https://registry.modelcontextprotocol.io/v0/servers?search=dibs'
```

Two static binaries: `dibd` (daemon, MCP server and web board) and `dibs`
(the CLI). Both `CGO_ENABLED=0`, byte-for-byte reproducible. No database, no
Node, no runtime dependencies.

The macOS binaries are code-signed with a stable Agenxy identity, so macOS
sees one program across versions rather than a new one at every release: a
firewall allowance or a folder permission you grant once keeps applying. The
certificate is self-signed, which means Gatekeeper still asks the first time
and `spctl` still refuses; a Developer ID and notarization are what would
remove that, and Dibs does not have one yet. Signing is deterministic, so the
reproducibility above holds for anyone holding the same certificate, and
everyone else can reproduce the unsigned binaries and compare everything but
the signature.

### Homebrew (macOS and Linux)

```sh
brew update
brew tap agenxy/tap
brew trust agenxy/tap
brew install --cask dibs
dibs configure --service
```

Run the service setup once, from your own terminal. On Linux, then run
`systemctl --user enable --now dibs`; desktop notifications need `notify-send`
(`libnotify`, or `libnotify-bin` on Debian/Ubuntu). On macOS, approve the app's
background service when requested. Homebrew's sandbox has a temporary home,
so the cask installs files and leaves service setup to this explicit command.
For an existing service, use `brew upgrade dibs`, then `dibs upgrade`; ordinary
updates do not need another configure. Locally tuned units are preserved.

Homebrew 7 is required for declarative install steps. `brew update` also brings
older Homebrew versions forward before `brew trust`, which arrived in Homebrew 6.
Tap trust is a one-time step: loading an untrusted tap fails before installation.

On Linux, one measured cause of `Broken pipe` during cask installation is an
[upstream GitHub credential probe](https://github.com/Homebrew/brew/blob/9226bdf05510313eb45e6c5e78b304e5a1ddec4b/Library/Homebrew/utils/github/api.rb#L199)
in Homebrew's analytics tap-privacy check. The error can occur after Homebrew
has written the cask's files and registration. An optional workaround uses
Homebrew's documented [`HOMEBREW_NO_GITHUB_API`](https://docs.brew.sh/Manpage#environment)
setting, scoped to the affected command:

```sh
HOMEBREW_NO_GITHUB_API=1 brew install --cask agenxy/tap/dibs
```

If Homebrew registered the cask despite the error, recover with
`brew upgrade --cask agenxy/tap/dibs` rather than another install. The same
optional workaround applies to that upgrade:

```sh
HOMEBREW_NO_GITHUB_API=1 brew upgrade --cask agenxy/tap/dibs
```

Matched five-install groups on Ubuntu 22.04 arm64 with Homebrew 7.0.11 observed
1/5 failures without this setting and 0/5 with it; both groups already set
`HOMEBREW_NO_ANALYTICS=1`. This finite measurement supports a workaround for
that cause, not an installation requirement or a guarantee against other failures.

`agenxy/tap` is one tap for every Agenxy project, so the third component is the
only part that changes. `agenxy/lanes/lanes` still works: GitHub redirects the
old repository name, and the tap maps the old cask to this one, so an install
from before the rename upgrades in place on the next `brew update`.

Installs both binaries. The cask TRIES to clear the macOS quarantine flag on
install: the binaries are cosign-signed for provenance but not Apple-notarised,
and without that step macOS refuses to run them after a successful install,
which looks like a broken product rather than an unsigned one.

It is not treated as fatal, because `xattr` exits non-zero in ordinary cases
and failing the install over that would be worse than the warning it prevents.
So if macOS still says the developer cannot be verified, it did not work, and
the following finishes the job (use your chosen app folder if it differs):

```sh
xattr -dr com.apple.quarantine "$(brew --prefix)/bin/dibd" "$(brew --prefix)/bin/dibs" "/Applications/Dibs.app"
```
Saying it always works would leave you meeting a dialog the documentation calls
impossible.

### Go

```sh
go install github.com/agenxy/dibs/cmd/dibs@latest
go install github.com/agenxy/dibs/cmd/dibd@latest
```

Go's module proxy is its package registry: there is nothing to publish and no
account to create. Any tagged, public repository is installable by path, and
[pkg.go.dev](https://pkg.go.dev/github.com/agenxy/dibs) indexes it
automatically. The catch is that this needs a Go toolchain, so it suits
contributors more than users.

**On macOS this gives you two of the four artifacts.** `go install` builds Go
programs, and the Touch ID helper is Swift and the notifier is an app bundle:
without them `dibs web` falls back to asking for an admin password and
notifications are posted by `osascript` under Script Editor's name, with no
buttons. Neither failure says "you installed it wrong", which is why it is said
here. `dibs doctor` reports both. Use Homebrew or the release archive if you
want the whole thing, or build the other two from a checkout as
[From source](#from-source) describes.

### From source

The toolchain is pinned with [mise](https://mise.jdx.dev), so a checkout builds
the same way everywhere. mise will not read a config file it has not been told to
trust, which means a fresh clone needs one command first:

```sh
mise trust && mise install   # pinned Go/Task/lint/release toolchain
task install                 # build + install to ~/.local/bin
```

Skip the trust step and `task build` fails with `No version is set for shim:
task`, which reads like a missing install rather than an untrusted config. If you
would rather not use mise at all, `go build ./cmd/...` needs nothing but Go
1.27.5, including its standard-library security fixes. On a restricted-egress
network, `GOTOOLCHAIN=local go build ./cmd/...` skips the toolchain download;
use an installed patched toolchain because earlier patches may compile while
retaining the security findings.

#### Without mise or task

On a network that allows the Go module proxy but not the object store it
redirects to, neither tool installs, and the failure reads like a broken
toolchain rather than a blocked host. Dibs itself still builds: its own
dependencies resolve from the proxy, and every build step is a `go build` or a
`go run ./tools/...` in this tree.

```sh
go build -o bin/dibd ./cmd/dibd
go build -o bin/dibs ./cmd/dibs
swiftc -O -o bin/dibs-presence internal/humanauth/presence_darwin.swift   # macOS
go run ./tools/appbundle -o bin/Dibs.app -daemon bin/dibd -presence bin/dibs-presence -version 0.0.0 # macOS
```

Four artifacts get installed, not two: `dibd`, `dibs`, and on macOS
`dibs-presence` and `Dibs.app`. The daemon resolves the last two relative to its
own executable, so they belong beside it. Copying only the binaries leaves the
daemon reporting a fault it cannot fix.

Then install them, which is its own step: the commands above only produce
`bin/`, so running `dibd` before this gets command-not-found on a fresh machine
and the PREVIOUS build on a machine that has one.

```sh
mkdir -p ~/.local/bin
rm -rf ~/.local/bin/dibs ~/.local/bin/dibd ~/.local/bin/dibs-presence ~/.local/bin/Dibs.app
cp bin/dibs bin/dibd ~/.local/bin/
```

and on macOS, the two artifacts that only exist there:

```sh
cp bin/dibs-presence ~/.local/bin/
cp -R bin/Dibs.app ~/.local/bin/
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f ~/.local/bin/Dibs.app
```

That last line registers the bundle with Launch Services. Without it macOS does
not know it exists and refuses it notification authorisation, which presents as
a notifier that posts nothing and reports "cannot notify".

Two more install rules are not obvious from the commands:

- **Remove before copying.** macOS caches a binary's signature verdict against
  its inode. `cp` over a running executable reuses the inode with new content,
  and every later run is SIGKILLed with no message, from a file that is
  byte-identical to a working one. `rm` first gives a fresh inode.
- **Set the identifiers when signing.** The Go toolchain leaves them as `a.out`:

  ```sh
  codesign --force -i org.agenxy.dibs.daemon -s - ~/.local/bin/dibd
  codesign --force -i org.agenxy.dibs.cli -s - ~/.local/bin/dibs
  ```

  `-s -` is ad-hoc, which is fine to build with and costs a re-granted macOS
  privacy prompt on every install, because the system keys the grant to the
  signature. `go run ./tools/signcheck` says how to make a stable identity once
  and stop that.

On macOS, `task install` registers the app's background service. For Homebrew
and manual installations, run `dibs configure --service` once from your terminal.
On Linux, start `dibd &` for a first look, or use the systemd unit below. Then:

```sh
dibs mcp-config          # print the MCP host config (add to e.g. .mcp.json)
dibs admin set-password  # only where Touch ID is unavailable: see below
dibs web                 # print the live board URL
dibs board               # the same board, in the terminal
dibs doctor              # what is quietly broken, and how to fix it
```

A board can have a name. Dibs does not resolve names itself: that is
[Remap](https://github.com/Agenxy/remap), the Agenxy name plane, and when it is
installed `dibs configure` offers to register one (`remap set dibs
http://127.0.0.1:4777/`), writes it to `dibs.toml` as `name`, and the board is
then at `http://dibs/`: `dibs web` prints that link beside the address, and the
daemon accepts the name as its own origin.

### Shell completions

The binary generates its own completion scripts, from the same verb table the
CLI dispatches on, so the completions cannot drift from the verbs (and no shell
script has to live in the tree). Write one to wherever your shell loads
completions from:

```sh
dibs completion bash > /usr/local/etc/bash_completion.d/agents    # bash
dibs completion zsh  > ~/.zsh/completions/_dibs                 # zsh (a dir on your $fpath)
dibs completion fish > ~/.config/fish/completions/agents.fish     # fish
```

### Keeping it running

`dibd &` ties the daemon to the shell that started it: close the terminal or
reboot and the fleet loses its board. For anything beyond a first look, run it
under your init system.

**macOS (Dibs.app background service)**: registers the installed app's service
to start at login and restart on a crash:

```sh
dibs configure --service
```

macOS may require approval in **System Settings → General → Login Items &
Extensions → Allow in the Background → Dibs**. The command preserves the
existing board directory and service PATH. Unsupported legacy settings are
refused before the old service is stopped. Moving the daemon into Dibs.app can
need one fresh Desktop/Documents/Downloads grant; the command requests reads
once, and `dibs doctor` reports the measured result. Requested is not granted.
Changing between source and release signing identities can also need a fresh grant.

Source and cask copies share one macOS service identity. Configure or upgrade
explicitly selects the owning installed app and records it outside the signed
bundle. Other copies' doctor commands report that owner without querying
ServiceManagement. Ordinary build outputs are isolated previews, not service
owners; install/release entry points deliberately select the production identity.
If the board is down and doctor reports a failed service spawn, run
`dibs configure --service` from the intended installed copy, then doctor again.
See [macOS service ownership and recovery](MACOS-APP-SERVICE.md#service-ownership-and-scratch-safety-869)
for the removal checks and the limits of prompt-free registration diagnosis.

### Private service diagnostics

The macOS daemon and service-managed host bridge open their own logs instead
of asking launchd to open data paths. New and existing ordinary logs are made
0600 through a verified owner descriptor. A symlink, hard link, foreign owner
or unsafe ACL is never repaired or written: the process uses a fresh private
`dibd.fallback-*.log` or `host-bridge.fallback-*.log` beside it when possible.
If no safe log can be opened it still serves, with diagnostics discarded.
Logging is not permission to take the board down. stderr and the Go runtime's
independent [crash output](https://pkg.go.dev/runtime/debug#SetCrashOutput)
point at the safe file, so panic traces survive too.

The normal `dibd.log` and `host-bridge.log` each rotate after **20 MiB** and
keep three numbered archives, with `.1` the newest. The current file keeps
its name.
Rotation checks size at startup before appending, and after each managed log
write, without a timer or relay process. It rebinds stdout, stderr and the
runtime's independent crash descriptor. A write already in progress can
finish in the old file. This is a threshold, **not a strict byte ceiling**:
raw descriptor output counts at the next managed line or process start, and
a single large write or concurrent burst can overshoot. An already oversized
file is archived at startup and ages out after three further rotations.
Unsafe archive ownership, links, modes or ACLs refuse rotation, not serving;
the current sink remains open and gets one warning until rotation recovers.
Each log's private `.lock` gives one process rotation ownership until exit,
without waiting in a log handler. Another startup can reach logging before
it is refused by the board lock; nonholders only append, retry ownership
at their next managed check, and reopen the current file when ownership
changes rather than filling an old archive.
Only those exact archive names are replaced; operator lookalikes are left
alone. Fallback, host-bridge and backup logs are not rotated by this policy.
Console/journal logging is unchanged. Linux uses this policy only with the
existing `DIBS_SERVICE_LOG=1` opt-in or an inherited data log.

`dibs doctor` reports exposed private data and unsafe old log paths without
changing their modes or stripping ACLs. It audits the selected profile,
default/joined profiles, service settings and the current project's Dibs
monitor state. Add custom monitor/credential paths or backup archives with
repeatable `--private-path <absolute-private-Dibs-path>`. The metadata scan
groups problems by cause and folder. Each finding shows up to eight names and
the number of other affected objects.
It also reports byte sizes for the current daemon log and its three retained
files, without reading contents or rotating them. Unsafe or unreadable logs
make the size report PARTIAL with an UNKNOWN total, never zero.
Retained software rollback directories use the backup inventory: their
top-level owner/type and private parent are checked, and their public program
contents are summarized without consuming the private-state scan budget.
An operator-retained Dibs `.plist` copy is a warning, not active private state.
Credentials, nonce staging, logs, settings backups and actual backup archives
remain strict, including items omitted from a live-board backup. External
`--private-path` trees never inherit the software exception. The private-state
scan stops at 4096 entries and reports INCOMPLETE, not healthy, if more remain.
This is a private-data audit, not a scan of arbitrary home files or a claim
that unlisted exports are safe.

Old loaded jobs keep their old launchd settings until explicitly refreshed
and loaded. For the daemon, run `dibs configure --service`. For the host
bridge, use its joined profile's environment with `dibs host-bridge --service`,
then follow the printed unload/load instructions. Only an exact generated
Mac bridge unit can refresh; its recorded binary, board and data directory
are preserved, a private `.replaced` copy is kept, and hand edits refuse.
A current generated unit says nothing changed. No bridge job reloads itself.
An old unit whose unusable log path prevents spawn cannot be repaired by code
that never starts; doctor identifies the unit and its refresh/load steps.

Errors before the safe log is open may have no file trace. Diagnose the same
profile without starting another writer using `dibd -check -dir <data-dir>`.
For an executable/launchd spawn failure, inspect `launchctl print` for the
owner's job and macOS unified logs (`log show`) as described in the service
recovery document. A quiet/missing log is not a startup-success receipt.

### Removing the background service

Before removing the installed app, run `dibs configure --service --remove` to
unregister its background service. This keeps the board and its directory pin.
Removal refuses another existing owner before stopping the board. A restored
copy can adopt absent ownership or a missing former app; its owner receipt is
cleared only after confirmed job removal.
If you already removed the Homebrew app, restore it with
`brew install --cask agenxy/tap/dibs`, run the removal command, then
`brew uninstall --cask dibs`. Restoration briefly starts the service. A leftover
background row can be switched off in the same Settings pane; doctor detects
an enabled registration whose app program is missing.

### Linux service

For a dedicated always-on server, use the **print-only system plan** instead of
the user unit below:

```sh
dibs configure --system-service --help
dibs backup schedule --system-service --help
```

An administrator reviews the generated systemd service (and separate backup
timer), prepares its dedicated nologin account and private persistent paths,
and installs the exact files. Dibs does not run `sudo` or `systemctl` for this
mode. It uses `ProtectSystem=strict`, narrowly bound service paths, an outside
incident-floor registry and journal output. A missing required mount source
refuses startup. See [the Linux system-service procedure](HUB-MOVE.md#linux-system-service)
for prerequisites, update/rollback steps and the distinction between printed
settings and measured runtime enforcement. Never supervise one board with both
the user and system services.

**Linux (systemd user unit)**:

```sh
dibs configure --service     # writes ~/.config/systemd/user/dibs.service
systemctl --user enable --now dibs
```

**On an always-on host, read the line the command prints after that.** Both
units are USER scoped, so both come back with your session rather than with
the machine: a LaunchAgent lives in the `gui/<uid>` domain, which exists while
you are logged in at the screen, and a systemd user manager is torn down when
your last session ends. On a laptop that is exactly right. On a Mac mini in a
cupboard that somebody logged into once, it means the board survives a crash
and not a power cut. `dibs configure --service` says which of the two this
machine is and names the one setting that changes it (automatic login, or a
system LaunchDaemon; `loginctl enable-linger` on Linux), and `dibs doctor`
re-checks it.

To stop the daemon for this data directory, and only that one:

```sh
dibs stop
```

Not `pkill dibd`. Dibs is built to let several isolated daemons coexist on a
machine, and a kill by name takes down whichever fleets happen to share the
name.

### Upgrading a running fleet

One command moves the daemon onto a new build, and a flag goes and gets one:

```sh
dibs upgrade --check     # is there a newer release? changes nothing
dibs upgrade --fetch     # get it, prove it, install it, then do the move
dibs upgrade             # just the move, onto the build you already installed
```

`--fetch` verifies the cosign signature over the release's checksums, checks
the archive against its digest, and installs the whole payload beside the
daemon this machine runs: both binaries, the Touch ID helper and the notifier
bundle. It refuses three things on purpose. A **Homebrew** install it leaves to
Homebrew, because replacing a file brew owns makes brew and the disk disagree
and the next `brew upgrade` puts the old build back. Without **cosign** it
refuses rather than warning, because a checksum served beside the file it
describes proves the download arrived intact and nothing about who produced it
(`--allow-unsigned` is there if a machine genuinely cannot have it). And a
cosign that is present but cannot run is reported as a missing tool, not as a
failed verification, because those mean opposite things.

`dibs doctor` asks the same question as a warning. Nothing runs on a timer and
the daemon never checks: every request Dibs makes to the network is one
somebody asked for, and `DIBS_NO_UPDATE_CHECK=1` stops doctor asking too.

The rest of this section is what the move itself does, with or without a fetch.

It is deliberately not `dibs stop && dibd &`, because three things go wrong
there and all three are silent. The service unit pins an absolute path, so a
daemon installed somewhere new leaves the service starting a build from months
ago forever. A daemon started by hand comes back on the default loopback
address, which takes every remote agent off a board that was serving a fleet
across machines. And a new binary that cannot fold the ledger the old one wrote
is only discovered *after* the daemon that could serve the board has been
stopped.

So `dibs upgrade` runs the new binary against the ledger first (`dibd -check`,
which replays without serving and is safe to run against a board another daemon
is currently holding), and stops nothing unless that passes. Then it repoints a
service unit that pins the wrong daemon, restarts through the service manager
where there is one and directly where there is not, restores the address the
daemon was bound to, and waits for the board to answer before reporting the
serial and the agent count it came back with. Anything that fails between the
stop and the start starts the daemon again on the build just installed, waits
for the board to answer (starting again while the old process drains if it
does not), and says so. That is not a rollback: the previous binary is not
retained, so if the new build itself is the failure, install the previous one.

Nothing about this asks agents to re-register: `state == fold(ledger)`, so a
restarted daemon rebuilds the board rather than losing it, and the stdio bridge
waits the window out (REQUIREMENTS.md R12). `dibs upgrade -n` says what it would
do and changes nothing; with `--fetch` it stops after installing, so you can
look at what landed before a fleet moves onto it.

For an already installed, enabled `dibs@dibs`, upgrade also installs this build's
versioned Codex plugin through Codex's own installer. Plugin refresh failures
warn and fail `dibs doctor`, while the daemon upgrade continues; rerun
`dibs codex-plugin install` to repair it. If Codex has a saved Dibs marketplace
source pointing elsewhere, installation, upgrade and doctor name that source
and preserve it: Codex's next sync would replace the installed build again.
To choose this binary's plugin instead, run `codex plugin marketplace remove dibs`,
then `dibs codex-plugin install`. A home with no saved source needs no change.
A tool-schema-only upgrade retains the verified `dibs@dibs` plugin root and
its hook approval. Fresh chats can discover the current schema through MCP.
Loaded chats keep their effective tool list until Codex refreshes it. When
plugin files change, the installer reports whether the new hooks need review
through `dibs codex-hooks --trust` or Codex `/hooks`. See
[Codex hook approval and verification](CODEX-HOOK-TRUST.md).

### Verifying what you downloaded

Release artifacts are signed with [cosign](https://docs.sigstore.dev) in the
Sigstore bundle format: signature, certificate and transparency-log entry in
one file, and every archive ships an SPDX SBOM.

```sh
TAG=v0.0.1   # the release you downloaded
cosign verify-blob checksums.txt \
  --bundle checksums.txt.bundle \
  --certificate-identity "https://github.com/Agenxy/dibs/.github/workflows/release.yml@refs/tags/$TAG" \
  --certificate-oidc-issuer 'https://token.actions.githubusercontent.com'
```

The identity names the workflow AND the tag, so it has to match the release you
downloaded. `Verified OK` means the checksums file was produced by this
repository's release workflow at that tag. Compare your downloaded archive's
SHA-256 with its exact filename in that verified file. Releases carrying guest
CLI evidence additionally name `members/<os>_<arch>/dibs`: these describe the
executable bytes inside the archive, not separate downloadable assets. A blanket
`sha256sum -c checksums.txt` reports those member paths missing unless you have
also laid out the extracted executables at those paths.

The browser board shows decrypted mail and can act as you, so it is gated on
something the agents do not have: every agent holds the coordination secret, and
none of them is you. **On a Mac with Touch ID that gate is the sensor**, and
`dibs web` uses it first: there is nothing to set up and no password to store.

`admin set-password` is what you set when there is no sensor to ask, which means
Linux, a Mac without Touch ID, or a session that is not at the keyboard.
Setting one anyway is a way in that does not depend on the hardware; it is not
required, and it is a weaker credential than the one it stands in for. `dibs
doctor` says which of the two applies on this machine.

`dibs board` in the terminal needs neither: it shows only what the board shows.

Agents then coordinate through MCP tools: `register` → `check_in` →
`declare` / `claim` / `send` / `await_events`. The server's instructions
teach the protocol, so agents need no other documentation.

**New here?** [docs/TUTORIAL.md](TUTORIAL.md) walks the whole thing in
fifteen minutes: daemon, two agents, and a duplicate-work collision caught in
the act.
