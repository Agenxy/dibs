import hashlib
import json
import os
from pathlib import Path
import subprocess

head = "3f525712926e59bf6e0583d0f0b62d1dcd4325a6"
root = Path.cwd()
evidence = root / "evidence-716406"
evidence.mkdir()
source = evidence / "source"
normal = evidence / "exact.test"
retained = evidence / "retained.test"
old_clock = evidence / "old-clock.test"

subprocess.run(["git", "fetch", "--no-tags", "origin", head], check=True)
subprocess.run(["git", "worktree", "add", "--detach", str(source), head], check=True)
subprocess.run(["go", "version"], check=True)
print("CPUs", os.cpu_count(), "affinity", len(os.sched_getaffinity(0)), flush=True)


def build(binary, replacements=()):
    args = ["go", "test", "-c", "-o", str(binary)]
    if replacements:
        original = source / "internal/ledger/mail_history_warming_probe_test.go"
        fixture = evidence / (binary.stem + "_test.go")
        code = original.read_text()
        for old, new in replacements:
            assert code.count(old) == 1
            code = code.replace(old, new)
        fixture.write_text(code)
        overlay = evidence / (binary.stem + ".json")
        overlay.write_text(json.dumps({"Replace": {str(original): str(fixture)}}))
        args += ["-overlay", str(overlay)]
    subprocess.run(args + ["./internal/ledger"], cwd=source, check=True)


build(normal)
build(retained, [
    ("var mem runtime.MemStats", "var mem runtime.MemStats\n\tretained := make([]byte, 3<<20)"),
    ("return warm\n", "runtime.KeepAlive(retained)\n\treturn warm\n"),
])
build(old_clock, [
    ("\t\tcheckInsAllowed := 1 + min(m.BuiltSerial, records)/recordsPerCheckIn\n", ""),
    ('if token != "" && uint64(len(latencies)) < checkInsAllowed {', 'if token != "" {'),
])


def run(binary, arm, label, expected_error=None):
    args = [str(binary), "-test.run=^TestMailHistoryProductionProbe$", "-test.v",
            "-test.count=1", "-test.timeout=10m"]
    env = dict(os.environ, DIBS_HISTORY_PROBE_ARM=arm)
    log = evidence / (label + ".log")
    with log.open("w") as out:
        rc = subprocess.run(args, env=env, cwd=evidence, stdout=out, stderr=subprocess.STDOUT).returncode
    lines = log.read_text()
    print(label, "exit", rc, flush=True)
    for line in lines.splitlines():
        if any(label in line for label in ("HISTORY_WARM_PEAK_BOUND", "HISTORY_WARM_MARKED_BOUND",
                                          "HISTORY_WARMING_COORDINATION", "warming marked heap exceeds",
                                          "warming observed heap exceeds", "check-in budget")):
            print(line, flush=True)
    if arm == "production":
        assert "HISTORY_WARM_PEAK_BOUND" in lines and "HISTORY_WARM_MARKED_BOUND" in lines, lines
    if expected_error:
        assert rc == 1 and expected_error in lines, lines
    else:
        assert rc in (0, 1) if arm == "production" else rc == 0, lines
    return rc == 0


run(normal, "generate", "generate")
with (evidence / ".history-production-probe" / "ledger.jsonl").open("rb") as fixture:
    print("Encrypted fixture sha256", hashlib.file_digest(fixture, "sha256").hexdigest(), flush=True)
for arm in ("baseline", "baseline-repeat-1", "baseline-repeat-2"):
    run(normal, arm, arm)
outcomes = [run(normal, "production", f"exact-{n + 1}") for n in range(6)]
run(retained, "production", "retained", "warming marked heap exceeds")
run(old_clock, "production", "old-clock", "check-in budget")
assert all(outcomes), outcomes
