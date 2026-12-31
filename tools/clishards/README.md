# Complete CLI race gate

`go run ./tools/clishards` compiles the CLI race test binary once, asks that
binary for its platform-specific runnable inventory, and partitions it across
three processes. Each process has a private short TMPDIR, runs with
`-test.parallel=1 -test.count=1 -test.timeout=15m`, and retains every product
wait and assertion. Tests, runnable examples and fuzz targets participate;
the normal Go test runtime runs each fuzz target's code and disk seed corpus.
Benchmarks are listed but not enabled, matching ordinary `go test`.

`-stamp 0.0.10` selects the existing release-version regression fixture.
`-others` runs `go test -race -count=1 -timeout=15m` for **every** package
reported by `go list ./...` except the CLI; it refuses an incomplete inventory.
Taskfile's ordinary and release gates and the hosted Linux job use these same
entry points. The Mac hosted job continues to run `task ci`.

Weights are scheduling estimates from a recorded passing Go 1.27.5 Mac CLI
race run at `037efc13` (703.107 seconds), plus credential-custody timings from
the Pro's focused race run at `35c92335`. Parallel descendants' waits are
included because workers now run serially. Unknown/new tests have a one-second
default weight. Neither a weight nor a successful process exit proves coverage:
the plan must partition the compiled inventory exactly once, and each listed
test must emit exactly one run and one completion. Missing, duplicate or
unexpected cases, test failures, crashes, malformed JSON and output-drain
failure all fail the tool. The runner uses the pinned Go toolchain's
`test2json` framing and preserves the actual test binary's failure/crash exit.

## Shared-host audit

- TCP fixtures use ephemeral listeners/reservations, including explicit
  connection-refused setup controls. Literal fixed-port strings in config
  projection tests are data, not listeners.
- `TestMain` isolates HOME and service paths before fixtures run. Joined
  Claude/Codex fixture files are written under that private home, not the
  person's application data. Go module/compiler caches remain available.
- Unix socket helpers use random temporary directories. Each worker gets a
  distinct short TMPDIR so the macOS 104-byte socket path limit still holds.
  The older helper explicitly using `/tmp` also uses `MkdirTemp`, not a shared
  filename.
- App-service doubles are fenced by `TestMain`; an unfaked service diagnostic
  or app open panics. The one real launchd restart test uses a throwaway label
  containing its PID and a nonce and cleans up that exact label. It and native
  process/footprint probes are grouped in worker zero, never spread across
  workers. No installed Dibs app, live profile or bridge is used by the tool.

JSON logs and the compiled test binary live in a private run directory.
The runner prints test output and failure excerpts before removing that
directory, on success and failure. Capture the console output to retain a
failure receipt. A later run reclaims real directories with the test-run prefix that belong to the same
user and have been untouched for more than 24 hours.
