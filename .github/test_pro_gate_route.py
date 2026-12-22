#!/usr/bin/env -S uv run --script
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright 2026 Agenxy
#
# /// script
# requires-python = ">=3.12"
# dependencies = []
# ///

import unittest
from unittest.mock import patch

import pro_gate_route as router


class RouteTest(unittest.TestCase):
    def setUp(self):
        config = {
            "GH_TOKEN": "workflow-fixture",
            "DIBS_PRO_STATUS_TOKEN": "status-fixture",
            "DIBS_PRO_RUNNER_ID": "23",
            "GITHUB_SHA": "a" * 40,
            "GITHUB_REF_NAME": "main",
        }
        self.enterContext(patch.dict(router.os.environ, config, clear=True))
        self.request = self.enterContext(patch.object(router, "request"))
        self.output = self.enterContext(patch.object(router, "output"))
        self.clock = self.enterContext(patch.object(router.time, "time", return_value=1_800_000_000))
        self.enterContext(patch.object(router.time, "sleep"))
        self.runner = {
            "id": 23, "os": "macOS", "status": "online", "busy": False,
            "labels": [{"name": "dibs-pro"}],
        }
        self.job = {
            "status": "completed", "conclusion": "success", "head_sha": config["GITHUB_SHA"],
            "runner_id": 23, "steps": [{"name": router.GATE_STEP, "conclusion": "success"}],
        }

    def test_missing_probe_credential_stays_hosted(self):
        del router.os.environ["DIBS_PRO_STATUS_TOKEN"]
        self.assertEqual(router.route(), "hosted")
        self.request.assert_not_called()

    def test_busy_offline_or_unexpected_runner_stays_hosted(self):
        for update in [{"busy": True}, {"status": "offline"}, {"id": 24}, {"labels": []}]:
            with self.subTest(update=update):
                self.request.reset_mock()
                self.request.return_value = self.runner | update
                self.assertEqual(router.route(), "hosted")
                self.request.assert_called_once_with("status-fixture", "GET", "/actions/runners/23")

    def test_queued_after_online_probe_is_cancelled_before_fallback(self):
        self.clock.side_effect = [1_800_000_000, 1_800_000_116]
        self.request.side_effect = [
            self.runner, {"workflow_run_id": 907}, {"jobs": [{"status": "queued"}]},
            {"status": "queued"}, {},
        ]
        self.assertEqual(router.route(), "hosted")
        self.request.assert_called_with("workflow-fixture", "POST", "/actions/runs/907/cancel")
        self.output.assert_called_once_with("run_id", 907)

    def test_busy_shared_lease_selects_hosted(self):
        job = self.job | {
            "conclusion": "failure", "steps": [{"name": router.UNAVAILABLE_STEP, "conclusion": "success"}],
        }
        self.request.side_effect = [self.runner, {"workflow_run_id": 907}, {"jobs": [job]}]
        self.assertEqual(router.route(), "hosted")

    def test_completion_racing_cancel_is_checked_before_fallback(self):
        self.clock.side_effect = [1_800_000_000, 1_800_000_116]
        self.request.side_effect = [
            self.runner, {"workflow_run_id": 907},
            {"jobs": [{"status": "queued"}]}, {"status": "queued"},
            router.APIError(409), {"status": "completed"}, {"jobs": [self.job]},
        ]
        self.assertEqual(router.route(), "pro-passed")

    def test_dispatch_receipt_can_precede_jobs(self):
        self.request.side_effect = [
            self.runner, {"workflow_run_id": 907}, router.APIError(404), {"jobs": [self.job]},
        ]
        self.assertEqual(router.route(), "pro-passed")

    def test_test_failure_is_not_retried_on_hosted(self):
        job = self.job | {"conclusion": "failure", "steps": [
            {"name": router.GATE_STEP, "conclusion": "failure"},
        ]}
        self.request.side_effect = [self.runner, {"workflow_run_id": 907}, {"jobs": [job]}]
        self.assertEqual(router.route(), "pro-failed")

    def test_only_exact_pro_gate_can_pass_required_check(self):
        for verdict, job in [
            ("pro-passed", self.job),
            ("pro-failed", self.job | {"head_sha": "b" * 40}),
            ("pro-failed", self.job | {"runner_id": 24}),
            ("pro-failed", self.job | {"steps": []}),
        ]:
            with self.subTest(verdict=verdict):
                self.request.side_effect = [self.runner, {"workflow_run_id": 907}, {"jobs": [job]}]
                self.assertEqual(router.route(), verdict)


if __name__ == "__main__":
    unittest.main()
