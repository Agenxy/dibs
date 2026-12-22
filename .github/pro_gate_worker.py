#!/usr/bin/env -S uv run --script
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright 2026 Agenxy
#
# /// script
# requires-python = ">=3.12"
# dependencies = []
# ///

"""Run the macOS gate under the Pro's cross-account lease."""

import os
import re
import subprocess
import sys
import time
from pathlib import Path

LOCK = "/var/db/dibs-pro-gate/lock"
UNAVAILABLE = 75


def run_gate(deadline):
    if time.time() >= deadline:
        print("The Pro admission deadline has expired.")
        return UNAVAILABLE
    mise = str(Path.home() / ".local/bin/mise")
    for arguments in (
        ["trust"],
        ["install"],
        ["exec", "--", "task", "e2e:deps"],
        ["exec", "--", "task", "ci"],
    ):
        result = subprocess.run([mise, *arguments], check=False)
        if result.returncode != 0:
            print(
                f"mise {' '.join(arguments)} exited {result.returncode}.",
                file=sys.stderr,
            )
            return 1
    return 0


def under_lease(deadline_text):
    if (
        not re.fullmatch(r"[0-9]{10}", deadline_text)
        or int(deadline_text) > time.time() + 120
    ):
        raise ValueError("Invalid Pro admission deadline")
    deadline = int(deadline_text)
    if time.time() >= deadline:
        status = UNAVAILABLE
    else:
        command = [
            "/usr/bin/lockf",
            "-k",
            "-n",
            "-t",
            "20",
            LOCK,
            sys.executable,
            __file__,
            "--locked",
            deadline_text,
        ]
        status = subprocess.run(command, check=False).returncode
    if status == UNAVAILABLE:
        with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as stream:
            stream.write("unavailable=true\n")
    return status


if __name__ == "__main__":
    if sys.argv[1:2] == ["--locked"]:
        sys.exit(run_gate(int(sys.argv[2])))
    sys.exit(under_lease(os.environ["START_BEFORE"]))
