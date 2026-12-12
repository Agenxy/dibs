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
METRIC = "8badaf72e346267591e6d019d827281bc9030bfa"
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


def metric_overlay(source, work, with_leak=False):
    replaces = {}
    for name in ("mail_history_production_probe_test.go", "mail_history_warming_probe_test.go"):
        path = Path("internal/ledger") / name
        text = subprocess.check_output(["git", "show", f"{METRIC}:{path}"], text=True)
        if with_leak and name == "mail_history_production_probe_test.go":
            start = "\tif l.mail != nil {\n\t\twarmSeconds, peak, peakGoal, p99 = measureProductionWarm"
            assert text.count(start) == 1
            text = text.replace(start, """\tif l.mail != nil {
\t\tretained := make([]byte, 3<<20)
\t\tfor page := 0; page < len(retained); page += 4096 {
\t\t\tretained[page] = 1
\t\t}
\t\twarmSeconds, peak, peakGoal, p99 = measureProductionWarm""")
            original = "\t\twarmSeconds, peak, peakGoal, p99 = measureProductionWarm(t, ctx, eng, l, peak, peakGoal)"
            assert text.count(original) == 1
            text = text.replace(original, original + "\n\t\truntime.KeepAlive(retained)")
        replacement = work / name
        replacement.write_text(text)
        replaces[str(source / path)] = str(replacement)
    overlay = work / "metric-overlay.json"
    overlay.write_text(json.dumps({"Replace": replaces}))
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
    return status, output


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
        metric = work / f"{label}-metric"
        metric.mkdir()
        build(sources[label], binaries[label], metric_overlay(sources[label], metric))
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
        status, output = arm(binaries[label], fixture, trial, "production")
        assert status == 0 and "metric=next_gc" in output, output

    for label, source in sources.items():
        restore_baselines(label)
        leak = work / f"{label}-leak-overlay"
        leak.mkdir()
        binary = work / f"{label}-leak"
        build(source, binary, metric_overlay(source, leak, with_leak=True))
        trial = report / f"{label}-retained-3mib"
        trial.mkdir()
        status, output = arm(binary, fixture, trial, "production")
        assert status == 1 and "warming heap goal exceeds steady heap" in output and "metric=next_gc" in output, output


if __name__ == "__main__":
    main()
