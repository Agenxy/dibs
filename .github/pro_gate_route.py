#!/usr/bin/env -S uv run --script
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright 2026 Agenxy
#
# /// script
# requires-python = ">=3.12"
# dependencies = []
# ///

"""Route the protected macOS gate from a GitHub-hosted job."""

import http.client
import json
import os
import time

REPO = "/repos/Agenxy/dibs"
WORKFLOW = "/actions/workflows/pro-gate-dispatch.yml"
GATE_STEP = "Run task ci under the shared lease"
UNAVAILABLE_STEP = "Pro admission unavailable"
START_WINDOW = 100
OBSERVATION_GRACE = 15
RESULT_WINDOW = 26 * 60


class APIError(Exception):
    def __init__(self, status):
        super().__init__(f"GitHub Actions API HTTP {status}")
        self.status = status


def request(token, method, path, data=None):
    connection = http.client.HTTPSConnection("api.github.com", timeout=8)
    try:
        connection.request(
            method,
            REPO + path,
            body=None if data is None else json.dumps(data),
            headers={
                "Accept": "application/vnd.github+json",
                "Authorization": f"Bearer {token}",
                "Content-Type": "application/json",
                "User-Agent": "Agenxy-dibs-ci",
                "X-GitHub-Api-Version": "2026-03-10",
            },
        )
        response = connection.getresponse()
        if not 200 <= response.status < 300:
            raise APIError(response.status)
        raw = response.read()
        return json.loads(raw) if raw else {}
    finally:
        connection.close()


def output(key, value):
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as stream:
        stream.write(f"{key}={value}\n")


def online_idle(runner, runner_id):
    return (
        runner.get("id") == runner_id
        and runner.get("os", "").lower() == "macos"
        and runner.get("status") == "online"
        and runner.get("busy") is False
        and any(label.get("name") == "dibs-pro" for label in runner.get("labels", []))
    )


def cancel(token, run_path):
    try:
        request(token, "POST", run_path + "/cancel")
        return True
    except APIError as error:
        # GitHub reports 409 when there is no active run left to cancel.
        if error.status != 409:
            raise
        run = request(token, "GET", run_path)
        if run.get("status") != "completed":
            raise
        return False


def wait_for_result(token, run_path, sha, runner_id, start_before):
    result_deadline = time.monotonic() + RESULT_WINDOW
    while time.monotonic() < result_deadline:
        try:
            jobs = request(token, "GET", run_path + "/attempts/1/jobs")["jobs"]
        except APIError as error:
            if error.status != 404 or time.time() >= start_before:
                raise
            # The dispatch receipt can arrive before its first attempt is visible.
            time.sleep(5)
            continue
        if len(jobs) > 1:
            raise ValueError("expected one job in the Pro workflow")
        job = jobs[0] if jobs else {}
        steps = {step["name"]: step for step in job.get("steps", [])}
        gate = steps.get(GATE_STEP, {})
        unavailable = steps.get(UNAVAILABLE_STEP, {})
        if job.get("status") == "completed":
            if unavailable.get("conclusion") == "success":
                return "hosted"
            if (
                job.get("conclusion") == "success"
                and job.get("head_sha") == sha
                and job.get("runner_id") == runner_id
                and gate.get("conclusion") == "success"
            ):
                return "pro-passed"
            return "pro-failed"
        if time.time() >= start_before + OBSERVATION_GRACE and job.get("status") in (
            None,
            "queued",
            "pending",
            "waiting",
            "requested",
        ):
            run = request(token, "GET", run_path)
            if run["status"] in (
                "queued",
                "pending",
                "waiting",
                "requested",
            ) and cancel(token, run_path):
                return "hosted"
            if not job and run["status"] == "completed":
                return "pro-failed"
        time.sleep(5)
    cancel(token, run_path)
    return "pro-failed"


def route():
    token = os.environ["GH_TOKEN"]
    status_token = os.environ.get("DIBS_PRO_STATUS_TOKEN")
    runner_id = os.environ.get("DIBS_PRO_RUNNER_ID", "")
    if not status_token or not runner_id.isascii() or not runner_id.isdecimal():
        return "hosted"
    runner_id = int(runner_id)
    try:
        runner = request(status_token, "GET", f"/actions/runners/{runner_id}")
        if not online_idle(runner, runner_id):
            return "hosted"
    except (APIError, OSError, ValueError, http.client.HTTPException) as error:
        print(
            f"Runner status unavailable ({type(error).__name__}); using hosted macOS."
        )
        return "hosted"

    sha = os.environ["GITHUB_SHA"]
    start_before = int(time.time()) + START_WINDOW
    try:
        dispatch = request(
            token,
            "POST",
            WORKFLOW + "/dispatches",
            {
                "ref": os.environ["GITHUB_REF_NAME"],
                "inputs": {"expected_sha": sha, "start_before": str(start_before)},
            },
        )
    except APIError as error:
        if error.status in (401, 403, 404, 422):
            print(f"Pro dispatch refused ({error.status}); using hosted macOS.")
            return "hosted"
        raise
    run_id = dispatch["workflow_run_id"]
    if type(run_id) is not int or run_id < 1:
        raise ValueError("no valid workflow run ID in dispatch receipt")
    output("run_id", run_id)
    print(f"Pro workflow run {run_id} for {sha}.")
    run_path = f"/actions/runs/{run_id}"
    try:
        return wait_for_result(token, run_path, sha, runner_id, start_before)
    except Exception:
        cancel(token, run_path)
        raise


if __name__ == "__main__":
    decision = route()
    print(f"macOS gate route: {decision}")
    output("route", decision)
