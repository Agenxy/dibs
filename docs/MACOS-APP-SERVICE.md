# macOS app identity and protected-folder access

This is the implementation design for the 2026-10-22 operator request. Source,
fixture measurements, installed migration, and pane acceptance are distinct.
The app-service layout is installed in production. Native scratch measurements
below do not establish production acceptance of a later recovery change.

## Selected layout

Keep `Dibs.app`, bundle ID and notifier main code ID `org.agenxy.dibs`, with
`dibs-notify` as its main executable. Place `dibd` and `dibs-presence` beside it
under `Contents/MacOS`. The daemon's code ID remains distinct from the notifier.
Both helper resolvers must understand the bundle layout; moving the daemon
alone would lose notifications and Touch ID.

Ship `Contents/Library/LaunchAgents/org.agenxy.dibs.daemon.plist`, using
`BundleProgram = Contents/MacOS/dibd` and `AssociatedBundleIdentifiers` naming
the outer app. The app's main executable performs SMAppService registration,
status observation and unregistering. Registration is subject to macOS approval;
`requiresApproval` must be visible in doctor and is not successful daemon start.
Install and upgrade must unregister/re-register changed executable/plist bytes.

The former user LaunchAgent must be unloaded before registering the new one.
Its exact `-dir` is retained, and its file is removed only through the migration
path. Failure must never create a second daemon or start a new empty board.

The archive retains a regular root `dibd` for existing installers and manual
entry points. It replaces itself with the paired app daemon in the same PID,
preserving argv and environment. The bundled location prevents an exec loop.
A present incomplete or stale app is refused with the compared paths and
Mach-O section fingerprints. Pairing applies to the distributed root name
`dibd`; deliberately differently named builds such as `dibd-dev` run standalone
even beside a release app. A root with no paired app also remains standalone.
Homebrew's moved app is considered only for a Caskroom entry point.
The archive guard compares the same sections and reconstructs the full app to
verify its deep/strict seal. Detached verification of a bundle main executable
is invalid because its signature also seals its Info.plist.

## Directory selection

Use one private service configuration at
`~/Library/Application Support/org.agenxy.dibs/service.toml`, mode 0600. It is
outside the signed app and independent of the selected data directory. One
resolver serves daemon, CLI and stdio bridge: explicit `DIBS_DIR`, service
configuration, then existing current/legacy directory preference. The bridge
reads the configuration per request. A malformed configuration refuses loudly;
a service start requiring a pin also refuses a missing pin. Neither falls back
to an empty board. Doctor reports the source that selected the directory.

The same private file may carry `service_path` and `service_path_source`
(`migrated` or `configured`). Migration retains the legacy unit's PATH verbatim,
including an explicitly empty value. Only `dibd -app-service` applies it; CLI
and bridge lookups never change their environment. With no path field the
service uses `/usr/bin:/bin:/usr/sbin:/sbin`. Doctor names the value and source.
Unsupported legacy flags or environment keys must be named and refused before
the old service is stopped, with a corrective step.

`dibs configure --service` explicitly authorizes registration. On an existing
service it uses upgrade's replay preflight and fleet confirmation. The private
pin is written before registration; the old plist remains until the new board
answers. Failed registration is normally unregistered before restoring the old
pin and supervisor; the positively observed code-signing refusal has the bounded
recovery described below. Uncertain removal refuses a second supervisor. A private `.migrated`
receipt retains the old plist bytes. Unsupported custom stdout/stderr paths,
restart policies, flags and environment variables are refused, never dropped.
Directory renaming is refused during app migration; the existing directory is
retained. No installed service is created merely by upgrading a manual daemon.

Source installation invokes the explicit service command. The cask installs
files; the person runs configure once, and upgrade after subsequent cask updates.
`dibs configure --service --remove` unregisters the service and retains board
data and the directory pin. The current Homebrew flight-block adapter discards
upgrade/reinstall context before invoking an uninstall hook, so an unconditional
unregister hook would stop the old service before replay preflight. The cask therefore prints an explicit pre-uninstall removal command. If the
app was already removed, restore it through the same install channel, run the
removal command, then uninstall again. Restoration briefly enables the service
and can request folder reads. The leftover background row can be switched off
in Settings meanwhile. Doctor inspects only its own loaded launchctl job and checks for a missing
canonical app program. It cannot inspect unloaded background-item history
without authorization and says so, naming Settings instead. It never queries
the privileged background-item database, resets background items or changes consent. A provably current registration is a no-op on repeat
postflight, without another folder-read request. The first background-history
diagnostic caused an administrator dialog on a real doctor call and was removed.
Tests isolate the reader at startup and inspect the actual command constructed
by doctor before execution; no test reaches the developer's service registry.

An enabled service is current only when the board's live registry PID is also
the running native job's PID. A manual daemon serving the same build beside an
enabled but failing job is not a supervised-service no-op.

A running bridge re-reads the directory pin per attempt. Its destination, trust
roots and credential come from one selected directory; refreshing only the
credential can disclose the new board's secret to the old endpoint. Address
discovery remains cached until a directory change or a refused dial.

## Service ownership and scratch safety (#869)

Ordinary `appbundle` outputs use path-isolated `org.agenxy.dibs.preview.*`
identities, including their service labels and parent associations. Production
identity is selected explicitly at source-install and release entry points;
archives and MCP bundles must still carry the production identity. Building a
preview does not register it with LaunchServices or ServiceManagement.

The explicit configure/upgrade cutover records the canonical selected app path
in private `~/Library/Application Support/org.agenxy.dibs/service-owner.json`.
First configuration of an older install creates it without an extra user step.
All service calls, **including status**, check that owner before constructing
SMAppService. The native production guard locates the receipt through the OS
account home, not an overridden HOME. A copied production app cannot authorize
itself with a scratch HOME receipt. This prevents accidental relocation, not a
new security boundary between processes of the same trusted OS account.

A cask and source install can coexist, but share one production service identity.
Configure or upgrade explicitly chooses its owner. A non-owner doctor's report
names the selected app without invoking ServiceManagement, and never adopts a
copy on a read. The owner receipt records intent; it is not a read of BTM's
persisted location. No supported prompt-free BTM-location lookup is used here;
unloaded background history remains unknown. No `sfltool dumpbtm`, privileged
database read or consent prompt is part of diagnosis. Current process location
can be checked from the loaded job PID, but does not prove a later login launch.
Copies predating these guards do not honor the receipt: update or remove such
copies before relying on coexistence. This change cannot constrain an older
executable or another same-account caller that invokes Apple's API directly.

Explicit removal decides ownership before stopping the board. A restored copy
can adopt a missing receipt or a receipt whose app no longer exists; another
existing owner's receipt refuses without stopping anything. The receipt is
cleared only after the job's absence is positively confirmed. Uncertain removal
keeps it and returns a corrective error; removal does not register a replacement.

On 2026-12-20 the operator's unified logs established that a scratch production-ID
app caused BTM to replace the installed record's URL with its temporary path.
After restart and temporary-directory cleanup, launchd retained a failed job;
BTM garbage collection then removed the record. Thus status no longer enabled
did not imply that no loaded job remained. The initial stale-cdhash and boot-load
hypotheses were not the cause established by those logs.

Configure and upgrade route that missing-record/loaded-job state through the
shared cutover, classifying it before stopping anything. It tries
unregister and confirms absence; if the failed job remains, recreates the record
and unregisters again, then confirms absence. Only then may it boot out the exact
current user's service label, after a fresh known failed/nonrunning, no-PID check
while holding the board's exclusive directory lock. A live PID, unreadable job,
held board lock or unconfirmed removal refuses with a corrective hint. No
wildcard or kickstart is used. Replacement is registered only after removal and
must serve the board with its registered PID running the selected bundled daemon.
Failure remains nonzero. The native unregister helper waits for Apple's
completion boundary, at most eight seconds, before another registration.
The helper pumps its main runloop while waiting instead of blocking the queue
that may deliver the callback. Initial registration uses the same 90-second
board-readiness budget and fresh-launch-refusal checks as upgrade. The separate
folder-acquisition helper's readiness wait remains bounded to ten seconds.

Private configure fixtures and native throwaway-ID guard tests exercise these
branches without touching the production job/profile. They are not a real
restart, installed migration or always-on hub acceptance receipt.

### Preview lifecycle, measured 2026-12-20

On a second Mac running macOS 27.2, the shipping notifier source was built
ad-hoc with preview identity `org.agenxy.dibs.preview.083f966464a7dafaa1253ca1`
and a harmless bundled receipt-writing worker. Register → unregister → register
→ unregister completed successfully, with two actual worker launches from the
selected app. Both unregister completion waits returned `not-registered` in
about 0.1 seconds. A copied app's status call refused at the owner guard before
ServiceManagement. Go's `/private` path spelling and Foundation's normalized
spelling were compared symmetrically; different-copy refusal remained intact.

The notifier SHA-256 was
`9d02ceebf6424e31cc923563eca0626909e77e34e16f1a4d4669c78e12ddb71e`.
Both exact preview jobs were confirmed absent before the owned fixture files
were removed (including the first guard-refused setup). No production label or
board profile was touched. Background-item history was not queried or claimed
removed. This proves the preview API lifecycle, not production restart recovery.

## Measurements on macOS 27.0, build 26A428, Darwin 27.0.0

Three isolated apps with unique IDs were built: secondary daemon, nested daemon
app, and daemon as the main executable. Each passed `codesign --verify --deep
--strict` and reported `Bundle.main` name Dibs. Those are metadata and signature
measurements, not evidence of a pane label.

| Observation | Result and limit |
| --- | --- |
| Secondary daemon, real launchd folder read | Desktop/Documents reads completed; TCC's unified log selected the outer unique bundle ID as its authorization subject. No permission prompt was answered by the agent. |
| Daemon-main folder read | Remained pending until the fixture job was stopped. No access or pane-name claim follows. |
| Manual legacy bootstrap | Fixture jobs ran, but the BTM dump had no corresponding records. This fixture did not prove Login Items attribution. |
| SMAppService, ad-hoc signed secondary layout | Register returned enabled; launchctl showed a running ServiceManagement-owned job with the outer parent bundle and a BTM UUID. BTM named the parent app Dibs. |
| Login Items after that registration | Accessibility and a screenshot both showed Dibs with the actual three-dot icon and Running in background. The legacy production dibd row remained alongside it. This name and icon are measured. |
| SMAppService, local certificate | The same layout signed with the existing Dibs Local Codesign identity passed strict/deep verification and registration returned enabled. |
| Files & Folders, Firewall, Notifications naming | Still open. No attributable fixture Files & Folders row was established; bundle metadata alone cannot close these pane checks. |

The isolated `org.agenxy.dibs.layout273257.*` jobs were unregistered or booted
out, all their user/temp LaunchAgent plists removed, and their apps unregistered
from LaunchServices. Each job was verified absent. Login Items retained a Dibs
historical row reading Last ran in background today. It identifies the unique
secondary fixture, not a running service. No Settings entry was toggled/deleted;
the operator may tidy that history. Existing production dibd rows were untouched.

### First registration, measured 2026-10-26

Two new, uniquely identified ad-hoc signed fixture apps used the same secondary
executable layout and `SMAppService.agent(plistName:)`. Their worker was a
no-op executable, never `dibd`; no production board, pin or service was touched.
Both complete apps passed deep/strict signature verification before observation.

| Observation | Actual result on macOS 27.0, build 26A428 |
| --- | --- |
| Intact app, before its first registration | `notFound` |
| `register()`, followed by a new process reading status | `enabled`, then `enabled` |
| `unregister()`, followed by a new process reading status | `notRegistered`, then `notRegistered` |
| Embedded plist removed, app re-signed and deep/strict verification passed | `notFound` |
| `unregister()` before the first registration (second unique fixture) | Refused: `SMAppServiceErrorDomain` code 1, Operation not permitted; subsequent registration still succeeded |

`notFound` therefore cannot distinguish a complete, never-registered app from a
missing service payload. Signature verification alone cannot distinguish them
either: an app signed without a service plist still has a valid seal. Configure
and upgrade now validate the embedded plist independently (regular bounded XML
dictionary, correct label, bundled program and arguments, and enclosing bundle
association), then treat `notFound` as needing registration. An invalid or missing
payload still refuses before stopping the old service. Doctor distinguishes
incomplete payload from a registration that has not happened.

Removal and cutover must also avoid calling `unregister()` blindly on that
initial state. Skipping it requires both a valid embedded payload and positive
absence of this user's canonical job from `launchctl print`; a loaded job or
unavailable observation refuses. Failed-registration rollback retains the same
no-second-supervisor rule: uncertain removal never restores another supervisor.

The fixture IDs ended in `a32365dd3cfd4f29ac3ad02a31f7801f` and
`f2803430ee564bb6afef1f23cb1f63e1`, under `org.agenxy.dibs.probe341410`.
Both were unregistered, their exact jobs were verified absent (`launchctl`
exit 113), and their temporary app directories were removed. LaunchServices
unregister returned -10814 (not scanned); no LaunchServices registration was
performed by the probe. Background-item history was not read, reset or claimed
removed. This measures the API lifecycle, not production cutover or pane consent.

### Updated executable launch refusal, measured 2026-10-27

On macOS 27.0 (26A428), replacing the secondary executable under the same
local signer can make registration return enabled while launchd refuses the
first launch with `OS_REASON_CODESIGNING` (Launch Constraint Violation).
Waiting for the board previously hid that refusal for 90 seconds. Removing the
failed registration immediately and merely waiting before another configure did
not repair the observed production failure: failed-job residence matters.

Scratch experiments used distinct bundle/service IDs, the existing local
signer, a v1 worker that first had to launch, and a replaced v2 worker whose
actual process receipt was required. Each case attempted only one registration
after its measured hold; every exact job was confirmed absent after cleanup.

| Failed registration kept loaded before the single retry | v2 launched |
| --- | --- |
| 3 seconds | 0/3 |
| 6 seconds | 0/3 |
| 9 seconds | 0/3 |
| 12 seconds | 3/3 |
| 15 seconds | 10/10 |
| 20 seconds | 10/10 |

Ten further fresh refusals were observed for 30 seconds without retry: the BTM
UUID and `needs LWCR update` field did not change. Run counts advanced at about
10-second intervals, without a worker receipt. Those observations supply no
visible refresh signal in that window. The 20-second hold is an empirical bound,
not an OS guarantee or a promise that a later retry succeeds on every machine.
The scratch measurements do not establish production cutover acceptance.

After a positively fresh code-signing refusal during an existing app-service
cutover, configure leaves the failed job loaded and starts the installed daemon
detached, using the same board directory and address. It verifies the board
before announcing the 20-second hold. The existing exclusive directory lock is
acquired before daemon registry publication and excludes a second ledger writer
if launchd tries again while manual recovery serves.

Only the short-lived installer waits; there is no daemon timer. At the end it
re-reads native and registry ownership. A native job already owning the verified
board needs no retry. Otherwise it stops the manual PID, unregisters/registers
exactly once, and verifies the board again. Another positively fresh refusal
leaves that failed registration loaded and restores verified manual serving;
the operation returns failure with the current unsupervised state and doctor/
configure remedy. Other uncertain registration failures still require confirmed
removal before manual restoration. No elapsed-minute promise is printed, and no
launch constraint, signing requirement or OS permission is relaxed.

### Unregister before replacing, measured 2026-11-30

A live source install on macOS 27.0 (26A428) stopped the old daemon and
unregistered its SMAppService job before replacing any installed files.
`launchctl print` returned 113 and reported that the exact job was absent.
The staged bundle was already signed. Its daemon's designated requirement
matched the previous daemon, and its CDHash changed from `04556c2d…` to
`2b28a331…`. The installer replaced the files, refreshed LaunchServices
registration, and ran the existing `dibs configure --service` route.

| ET | Observation |
| --- | --- |
| 12:42:54.213 | launchd removed the old job. |
| 12:42:54.262 | The exact job was absent before the file swap. |
| 12:42:55.053 | launchd accepted the replacement registration. |
| 12:42:55.075 | First spawn, PID 63421, failed with `OS_REASON_CODESIGNING` and `c[5]p[1]m[1]e[0]`. |
| 12:43:05.156 | The job reported `spawn failed` and `needs LWCR update`. |
| 12:43:08.054 | A second configure invocation brought up supervised PID 80207. |

Apple documents `c[5]` as a failing spawn constraint and `m[1]` as a
constraint mismatch. The job's generated LWCR contains a `cdhash` allowlist.
The logs omit the expected hash for the refused registration. This run
establishes that unloading the old job before replacing the binary still
allows the first spawn to fail. Keep the existing bounded recovery and its
install output. The experiment used the existing signer and service commands
without a kickstart or an admin or Keychain prompt.

## Access observations and acquisition

A real bounded directory read is the access measurement and may itself request
OS consent. Metadata checks cannot prove a grant. Do not inspect TCC databases
or use private TCC APIs. Keep at most one in-flight read per protected root; a
kernel call that outlives the bound is pending, not denied. Startup/registration
probe only roots containing local agents' directories. Explicit install primes
all three roots; human-present doctor/upgrade can request a fresh attempt where
access is not granted. Never add a periodic retry or claim a dialog appeared or
permission was granted merely because an attempt was requested.

Installation waits only for bounded board readiness, verifies the serving node
belongs to this machine, and posts one fixed-root request to the board selected
by the service's directory/configuration. A foreign `DIBS_ADDR` in the invoking
shell cannot redirect that acquisition or its credential. JSON doctor is read
only unless `--request-folder-access` is explicit. There is no permission-result
poll or automatic retry of a pending read.

The daemon publishes the observed per-root state and corrective System Settings
path. Source/release signing identities remain separate; switching channel can
require a fresh grant. Moving attribution to the final app may also need one
fresh grant, which must be announced before migration.

Apple references: [code signing requirements](https://developer.apple.com/documentation/technotes/tn3127-inside-code-signing-requirements),
[SMAppService](https://developer.apple.com/documentation/servicemanagement/smappservice),
[Files & Folders](https://support.apple.com/guide/mac-help/mchld5a35146/mac).
