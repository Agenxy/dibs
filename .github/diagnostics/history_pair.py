#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright 2026 Agenxy

import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


REVISIONS = {
    "main": "febf8d85170687bfe643389c092570410f90f73e",
    "enrollment": "b6a91e906bcf8d9ace329521854343396548a99e",
}
BASELINES = ("baseline", "baseline-repeat-1", "baseline-repeat-2")
ENV = os.environ | {
    "DIBS_HISTORY_PROBE_RECORDS": "100000",
    "DIBS_HISTORY_PROBE_CASE": "large-body",
}


def logged(command, cwd, log, env=ENV):
    with log.open("w") as output:
        result = subprocess.run(command, cwd=cwd, env=env, stdout=output, stderr=subprocess.STDOUT)
    return result.returncode


def build(source, binary, overlay=None):
    command = ["go", "test", "-trimpath", "-c", "-o", str(binary)]
    if overlay is not None:
        command.extend(["-overlay", str(overlay)])
    subprocess.run([*command, "./internal/ledger"], cwd=source, check=True)


def profile_overlay(source, report):
    path = source / "internal/ledger/mail_history_warming_probe_test.go"
    code = path.read_text()
    code = code.replace('\t"runtime"\n', '\t"runtime"\n\t"runtime/pprof"\n', 1)
    old = "\tvar mem runtime.MemStats\n\tfor {"
    assert code.count(old) == 1
    code = code.replace(old, """\tvar mem runtime.MemStats
\tsample := 0
\tstages := []uint64{20000, 60000, 90000}
\tfor {""")
    hook = "\t\tm := l.mail.Measurement()\n"
    assert code.count(hook) == 1
    code = code.replace(hook, hook + """\t\tif sample < len(stages) && m.BuiltSerial >= stages[sample] {
\t\t\tpaths := []string{os.Getenv("HISTORY_WARM_HEAP_20"), os.Getenv("HISTORY_WARM_HEAP_60"), os.Getenv("HISTORY_WARM_HEAP_90")}
\t\t\tfile, err := os.Create(paths[sample])
\t\t\tif err != nil {
\t\t\t\tt.Fatal(err)
\t\t\t}
\t\t\tif err := pprof.WriteHeapProfile(file); err != nil {
\t\t\t\tt.Fatal(err)
\t\t\t}
\t\t\tif err := file.Close(); err != nil {
\t\t\t\tt.Fatal(err)
\t\t\t}
\t\t\tt.Logf("HISTORY_HEAP_SAMPLE serial=%d heap=%d alloc=%d next_gc=%d gc=%d", m.BuiltSerial, mem.HeapAlloc, mem.TotalAlloc, mem.NextGC, mem.NumGC)
\t\t\tsample++
\t\t}
""")
    edited = report / "profile-probe.go"
    edited.write_text(code)
    overlay = report / "profile-overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(path): str(edited)}}))
    return overlay


def arm(binary, fixture, report, mode, env=ENV, args=()):
    status = logged([str(binary), "-test.run=^TestMailHistoryProductionProbe$", "-test.count=1", "-test.v", *args],
                    fixture, report / f"{mode}.log", env | {"DIBS_HISTORY_PROBE_ARM": mode})
    output = (report / f"{mode}.log").read_text()
    if mode != "production" and status != 0:
        raise RuntimeError(output)
    if mode != "generate":
        assert "HISTORY_PRODUCTION_MEASUREMENT" in output, output
        receipt = fixture / ".history-production-probe" / f"{mode}.json"
        shutil.copy2(receipt, report / receipt.name)
    for line in output.splitlines():
        if any(marker in line for marker in ("HISTORY_WARM_PEAK_BOUND", "HISTORY_HEAP_SAMPLE")):
            print(report.name, status, line.strip(), flush=True)


def main():
    work = Path(tempfile.mkdtemp(prefix="history-pair-", dir=os.environ["RUNNER_TEMP"]))
    report = Path(os.environ["RUNNER_TEMP"]) / "history-pair-report"
    report.mkdir()
    fixture = work / "fixture"
    fixture.mkdir()
    sources = {}
    binaries = {}
    for label, revision in REVISIONS.items():
        sources[label] = work / f"{label}-source"
        binaries[label] = work / label
        subprocess.run(["git", "worktree", "add", "--detach", str(sources[label]), revision], check=True)
        build(sources[label], binaries[label])
    arm(binaries["main"], fixture, report, "generate")
    original = fixture / ".history-production-probe" / "ledger.jsonl"
    with original.open("rb") as ledger:
        digest = hashlib.file_digest(ledger, "sha256").hexdigest()
    (report / "fixture-digest.txt").write_text(digest + "\n")
    print(f"Identical fixture sha256 {digest}", flush=True)

    baseline_reports = {}
    for label, binary in binaries.items():
        baseline = report / f"{label}-baseline"
        baseline.mkdir()
        for step in BASELINES:
            arm(binary, fixture, baseline, step)
        baseline_reports[label] = baseline

    def restore_baselines(label):
        for step in BASELINES:
            receipt = f"{step}.json"
            shutil.copy2(baseline_reports[label] / receipt, fixture / ".history-production-probe" / receipt)

    for count, label in enumerate(("main", "enrollment", "enrollment", "main", "main", "enrollment"), 1):
        restore_baselines(label)
        trial = report / f"{count:02d}-{label}"
        trial.mkdir()
        arm(binaries[label], fixture, trial, "production")

    for label, source in sources.items():
        restore_baselines(label)
        profile = report / f"{label}-profile"
        profile.mkdir()
        binary = work / f"{label}-profile"
        build(source, binary, profile_overlay(source, profile))
        env = ENV | {f"HISTORY_WARM_HEAP_{stage}": str(profile / f"warm-{stage}.pb.gz") for stage in (20, 60, 90)}
        env |= {"GODEBUG": "gctrace=1"}
        arm(binary, fixture, profile, "production", env, ("-test.memprofilerate=32768",))
        for stage in (20, 60, 90):
            sample = profile / f"warm-{stage}.pb.gz"
            assert sample.is_file(), sample
            for metric in ("inuse_space", "alloc_space"):
                command = ["go", "tool", "pprof", "-top", "-nodecount=28", f"-{metric}", str(binary), str(sample)]
                status = logged(command, fixture, profile / f"warm-{stage}-{metric}.txt")
                assert status == 0, command


if __name__ == "__main__":
    main()
