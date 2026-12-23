# Test timings

This repository-local Go wrapper preserves the `go test` command's flags,
packages, environment and normal exit code, adding only `-json` reporting.
It adds no timeout, retry, skip, test selection or concurrency setting.
Start, signal, pipe-drain and reporting errors remain nonzero. A reporting
error cannot convert a missing result into success.

Build it for the **host**, before setting cross-compilation variables:

```bash
mise exec -- go build -o bin/testtimings ./tools/testtimings
CGO_ENABLED=0 GOOS=linux GOARCH=riscv64 mise exec -- bin/testtimings -json-out /tmp/riscv-tests.jsonl -- -exec qemu-riscv64 -count=1 -timeout=5m ./internal/core ./internal/ledger ./internal/boardconfig
```

`-json-out` must name a fresh file. The full JSON artifact is retained on both
pass and failure, with owner-only local permissions. Passing test chatter stays
in the artifact; package output remains visible. On failure the job also shows
failed-package test output and the ten slowest test instances in every observed
package. `-limit` changes the report length, never which tests execute.

Completed rows use Go's `Elapsed`. An `unfinished` row is a wall-time lower
bound through the last package event minus its `run` time, not CPU time; it may include pauses or waiting on
children. Missing timestamps remain `UNKNOWN`. Nested rows overlap: **do not
sum them**. The test active when a package times out need not have consumed the
earlier budget. Repeated test instances remain separate rows.

Read timings from a successful or failed CI artifact without running tests:

```bash
mise exec -- go run ./tools/testtimings -report /tmp/riscv-tests.jsonl
```

CI uploads that artifact even when the test step fails, so a passing main run
can be compared with a failing branch. The RISC-V job still tests the same three
packages with `-count=1`, its five-minute test timeout and fifteen-minute job
deadline. The wrapper itself is native; only the existing test binaries run
under QEMU.
