import hashlib
import os
from pathlib import Path
import subprocess

root = Path.cwd()
evidence = root / "evidence-716406"
evidence.mkdir()
base = evidence / "baseline.test"
scratch = evidence / "buffer.test"
patch = root / ".github/workflows/history-cipher-buffer-716406.patch"
binary_args = ["go", "test", "-c", "-o"]
subprocess.run(["go", "version"], check=True)
print("CPUs", os.cpu_count(), "affinity", len(os.sched_getaffinity(0)), flush=True)
subprocess.run([*binary_args, str(base), "./internal/ledger"], check=True)
subprocess.run(["git", "apply", str(patch)], check=True)
subprocess.run([*binary_args, str(scratch), "./internal/ledger"], check=True)


def run(binary, arm, label, profile=False):
    args = [str(binary), "-test.run=^TestMailHistoryProductionProbe$", "-test.v",
            "-test.count=1", "-test.timeout=10m"]
    env = dict(os.environ, DIBS_HISTORY_PROBE_ARM=arm)
    profile_path = evidence / (label + ".pprof")
    if profile:
        env.update(DIBS_GC_EVIDENCE_PROFILE=str(profile_path), GODEBUG="memprofilerate=16384")
    log = evidence / (label + ".log")
    with log.open("w") as out:
        rc = subprocess.run(args, env=env, cwd=evidence, stdout=out, stderr=subprocess.STDOUT).returncode
    lines = log.read_text()
    print(label, "exit", rc, flush=True)
    for line in lines.splitlines():
        if any(marker in line for marker in ("HISTORY_WARM_PEAK_BOUND", "HISTORY_WARMING_COORDINATION",
                                             "GC_EVIDENCE", "GC_PROFILE_CAPTURED")):
            print(line, flush=True)
    if arm == "production":
        assert "GC_EVIDENCE" in lines and "HISTORY_WARM_PEAK_BOUND" in lines, lines
        assert rc == 0 or (rc == 1 and "warming heap goal exceeds steady heap" in lines), lines
    elif rc != 0:
        raise RuntimeError(lines)
    if profile_path.exists():
        for index in ("inuse_space", "alloc_space"):
            with (evidence / f"{label}-{index}.log").open("w") as report:
                subprocess.run(["go", "tool", "pprof", "-top", "-nodecount=35",
                                "-sample_index=" + index, str(binary), str(profile_path)],
                               check=True, stdout=report)


run(base, "generate", "generate")
with (evidence / ".history-production-probe" / "ledger.jsonl").open("rb") as source:
    print("Encrypted fixture sha256", hashlib.file_digest(source, "sha256").hexdigest(), flush=True)
for arm in ("baseline", "baseline-repeat-1", "baseline-repeat-2"):
    run(base, arm, arm)
for n in range(4):
    arms = [(base, "baseline"), (scratch, "buffer")]
    for binary, label in arms[::1 if n % 2 == 0 else -1]:
        run(binary, "production", f"{label}-{n + 1}")
for binary, label in [(base, "baseline"), (scratch, "buffer")]:
    run(binary, "production", label + "-profiled", profile=True)
