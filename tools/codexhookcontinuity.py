#!/usr/bin/env -S uv run --script
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright 2026 Agenxy
# /// script
# requires-python = ">=3.12"
# dependencies = []
# ///
"""Check a captured Codex configuration across an isolated Dibs upgrade."""

import argparse
import http.server
import json
import queue
import shutil
import socket
import subprocess
import tempfile
import threading
import time
from contextlib import contextmanager
from pathlib import Path


class Responses(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        if self.path != "/v1/responses":
            self.send_error(404)
            return
        events = (
            {"type": "response.created", "response": {"id": "fixture"}},
            {
                "type": "response.output_item.done",
                "item": {
                    "type": "message",
                    "role": "assistant",
                    "id": "fixture-message",
                    "content": [{"type": "output_text", "text": "Fixture complete."}],
                },
            },
            {
                "type": "response.completed",
                "response": {
                    "id": "fixture",
                    "usage": {
                        "input_tokens": 0,
                        "output_tokens": 0,
                        "total_tokens": 0,
                        "input_tokens_details": None,
                        "output_tokens_details": None,
                    },
                },
            },
        )
        body = "".join(f"data: {json.dumps(event)}\n\n" for event in events).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


class App:
    def __init__(self, process, project):
        self.process = process
        self.project = project
        self.incoming = queue.Queue()
        self.pending = []
        self.request_id = 0
        threading.Thread(target=self.read, daemon=True).start()
        self.call(
            "initialize",
            {
                "clientInfo": {"name": "dibs-hook-continuity", "version": "1"},
                "capabilities": {"experimentalApi": True},
            },
        )
        self.send({"method": "initialized"})

    def read(self):
        try:
            for line in self.process.stdout:
                self.incoming.put(json.loads(line))
        finally:
            self.incoming.put(None)

    def send(self, message):
        self.process.stdin.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
        self.process.stdin.flush()

    def wait(self, matches):
        for index, message in enumerate(self.pending):
            if matches(message):
                return self.pending.pop(index)
        deadline = time.monotonic() + 30
        while (remaining := deadline - time.monotonic()) > 0:
            try:
                message = self.incoming.get(timeout=remaining)
            except queue.Empty:
                break
            if message is None:
                raise RuntimeError("private Codex app-server closed")
            if matches(message):
                return message
            self.pending.append(message)
        raise TimeoutError("private Codex app-server call or turn did not complete")

    def call(self, method, params):
        self.request_id += 1
        self.send({"id": self.request_id, "method": method, "params": params})
        reply = self.wait(lambda message: message.get("id") == self.request_id)
        if "error" in reply:
            raise RuntimeError(f"{method}: {reply['error']}")
        return reply["result"]

    def new_thread(self):
        return self.call(
            "thread/start",
            {
                "cwd": str(self.project),
                "model": "mock-model",
            },
        )["thread"]["id"]

    def turn(self, thread, prompt):
        turn = self.call(
            "turn/start",
            {
                "threadId": thread,
                "input": [{"type": "text", "text": prompt, "text_elements": []}],
            },
        )["turn"]["id"]
        event = self.wait(
            lambda message: (
                message.get("method") == "turn/completed"
                and message["params"]["turn"]["id"] == turn
            )
        )
        assert event["params"]["turn"]["status"] == "completed", event

    def tools(self, thread):
        rows = self.call(
            "mcpServerStatus/list",
            {
                "threadId": thread,
                "serverName": "dibs",
            },
        )["data"]
        assert len(rows) == 1 and not rows[0].get("toolsError"), rows
        return rows[0]["tools"]


@contextmanager
def launch(args, project, env, log, **pipes):
    with log.open("w") as err:
        proc = subprocess.Popen(
            args,
            cwd=project,
            env=env,
            stderr=err,
            stdout=pipes.pop("stdout", err),
            text=True,
            **pipes,
        )
        try:
            yield proc
        finally:
            if proc.stdin:
                proc.stdin.close()
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


def wait_listener(proc, address):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f"private Dibs daemon exited with {proc.returncode}")
        try:
            with socket.create_connection(address, timeout=0.2):
                return
        except OSError:
            time.sleep(0.05)
    raise TimeoutError("private Dibs daemon did not listen")


def hook_events(log, thread):
    return [
        line.split(" event=", 1)[1].split()[0]
        for line in log.read_text().splitlines()
        if "Codex hook receipt" in line and f"session_id={thread} " in line
    ]


def cache_snapshot(cache):
    entries = list(cache.iterdir())
    assert len(entries) == 1 and entries[0].is_dir(), entries
    root = entries[0]
    files = {
        path.relative_to(root): path.read_bytes()
        for path in root.rglob("*")
        if path.is_file()
    }
    return root, root.stat().st_ino, files


def install(cli, codex, project, env):
    return subprocess.run(
        [cli, "codex-plugin", "install", "--codex", codex],
        cwd=project,
        env=env,
        capture_output=True,
        text=True,
        check=True,
        timeout=40,
    ).stdout


def approve_combined_hooks(app):
    listing = app.call("hooks/list", {"cwds": [str(app.project)]})["data"]
    hooks = [
        hook
        for group in listing
        for hook in group["hooks"]
        if hook.get("pluginId") == "dibs@dibs"
    ]
    assert {hook["eventName"] for hook in hooks} == {
        "sessionStart",
        "stop",
        "subagentStop",
    }
    app.call(
        "config/batchWrite",
        {
            "edits": [
                {
                    "keyPath": "hooks.state",
                    "mergeStrategy": "upsert",
                    "value": {
                        hook["key"]: {"trusted_hash": hook["currentHash"]}
                        for hook in hooks
                    },
                }
            ],
            "reloadUserConfig": True,
        },
    )


def stage_cli(binary, dst):
    staging = dst.with_name("new-dibs")
    shutil.copy2(binary, staging)
    staging.replace(dst)


def round_trip_split(args, cli, app, env, before_log):
    companion_cache = Path(env["CODEX_HOME"]) / "plugins/cache/dibs/dibs-hooks"
    stage_cli(args.historical_split / "dibs", cli)
    install(cli, args.codex, app.project, env)
    assert companion_cache.is_dir(), "historical split did not install the companion"
    companion_thread = app.new_thread()
    app.turn(companion_thread, "confirm the companion runs before rollback")
    assert hook_events(before_log, companion_thread) == ["SessionStart", "Stop"]
    stage_cli(args.before / "dibs", cli)
    install(cli, args.codex, app.project, env)
    subprocess.run(
        [args.codex, "plugin", "remove", "dibs-hooks@dibs"],
        cwd=app.project,
        env=env,
        capture_output=True,
        text=True,
        check=True,
        timeout=40,
    )
    assert not companion_cache.exists(), (
        "historical rollback left the hook companion active"
    )
    with launch(
        [args.codex, "app-server"],
        app.project,
        env,
        Path(env["CODEX_HOME"]) / "rollback-approval.log",
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
    ) as process:
        approve_combined_hooks(App(process, app.project))


def exercise(root, args, response_port):
    project = root / "project"
    project.mkdir()
    data = root / ".dibs"
    data.mkdir(mode=0o700)
    with socket.socket() as port:
        port.bind(("127.0.0.1", 0))
        address = port.getsockname()
    board_addr = f"{address[0]}:{address[1]}"
    env = {
        "HOME": str(root),
        "CODEX_HOME": str(root),
        "DIBS_DIR": str(data),
        "DIBS_ADDR": board_addr,
        "DIBS_ADMIN": "1",
        "DIBS_NOTIFY": "off",
        "PATH": f"{root}:/usr/bin:/bin:/usr/sbin:/sbin",
        "HTTPS_PROXY": "http://127.0.0.1:1",
        "HTTP_PROXY": "http://127.0.0.1:1",
        "ALL_PROXY": "http://127.0.0.1:1",
        "NO_PROXY": "127.0.0.1,localhost",
    }
    (data / "dibs.toml").write_text(f'addr = "{board_addr}"\n')
    config = root / "config.toml"
    config.write_text(f"""model = "mock-model"
model_provider = "fixture"
approval_policy = "never"
sandbox_mode = "read-only"
[features]
plugins = true
hooks = true
mcp_2026_07_28 = true
[model_providers.fixture]
name = "Fixture"
base_url = "http://127.0.0.1:{response_port}/v1"
wire_api = "responses"
request_max_retries = 0
stream_max_retries = 0
""")
    dibs = root / "dibs"
    shutil.copy2(args.before / "dibs", dibs)
    install(dibs, args.codex, project, env)
    cache = root / "plugins/cache/dibs/dibs"

    def daemon(binary, log):
        return launch(
            [binary, "-dir", data, "-addr", board_addr, "-allow-parallel"],
            project,
            env,
            log,
        )

    def has_current_catalog(tools):
        if args.tool not in tools:
            return False
        return args.description_contains in tools[args.tool]["description"]

    with launch(
        [args.codex, "app-server"],
        project,
        env,
        root / "app.log",
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
    ) as process:
        app = App(process, project)
        approve_combined_hooks(app)
        before_log = root / "before.log"
        with daemon(args.before / "dibd", before_log) as before:
            wait_listener(before, address)
            loaded = app.new_thread()
            app.turn(loaded, "complete a turn before upgrade")
            assert hook_events(before_log, loaded) == ["SessionStart", "Stop"]
            if args.tool:
                assert not has_current_catalog(app.tools(loaded)), (
                    "catalog fixture did not change"
                )
            preloaded = app.new_thread()
            assert hook_events(before_log, preloaded) == [], (
                "preloaded thread already started a task"
            )
            if args.historical_split:
                round_trip_split(args, dibs, app, env, before_log)
                app.turn(loaded, "confirm the original thread recovered after rollback")
                assert hook_events(before_log, loaded) == [
                    "SessionStart",
                    "Stop",
                    "Stop",
                ]
        original = cache_snapshot(cache)
        approved_config = config.read_bytes()
        stage_cli(args.after / "dibs", dibs)
        upgrade_cli = dibs
        if args.alternate_entry:
            alternate = root / "alternate"
            alternate.mkdir()
            upgrade_cli = alternate / "dibs"
            upgrade_cli.symlink_to(dibs)
            env["PATH"] = f"{alternate}:{env['PATH']}"

        after_log = root / "after.log"
        with daemon(args.after / "dibd", after_log) as after:
            wait_listener(after, address)
            upgrade_output = install(upgrade_cli, args.codex, project, env)
            assert "Restart ChatGPT" not in upgrade_output, upgrade_output
            assert "need re-trust" not in upgrade_output, upgrade_output
            check = subprocess.run(
                [upgrade_cli, "codex-hooks", "--install-check"],
                cwd=project,
                env=env,
                capture_output=True,
                text=True,
                check=True,
                timeout=25,
            )
            assert "approved and on" in check.stdout, check.stdout
            assert "Restart ChatGPT" not in check.stdout, check.stdout
            app.turn(loaded, "complete a turn in the same pre-upgrade thread")
            fresh = app.new_thread()
            app.turn(fresh, "inspect a fresh thread while the old thread stays loaded")
            assert hook_events(after_log, loaded) == ["Stop"], (
                "the pre-upgrade thread lost Stop"
            )
            app.turn(
                preloaded, "start the first task in a thread loaded before upgrade"
            )
            assert hook_events(after_log, preloaded) == ["SessionStart", "Stop"], (
                "the preloaded thread lost SessionStart or Stop"
            )
            app.turn(loaded, "complete another task in the original thread")
            assert hook_events(after_log, loaded) == ["Stop", "Stop"], (
                "a later task lost Stop or ran it more than once"
            )
            assert hook_events(after_log, fresh) == ["SessionStart", "Stop"]
            if args.tool:
                assert has_current_catalog(app.tools(fresh)), (
                    "fresh thread retained the old schema"
                )
            assert cache_snapshot(cache) == original, (
                "installer changed the original approved plugin root"
            )
            assert config.read_bytes() == approved_config, (
                "installer changed the saved approval"
            )
    print(
        "Original thread kept Stop. Preloaded and fresh threads each fired SessionStart and Stop once."
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--codex", required=True, type=lambda value: Path(value).resolve(strict=True)
    )
    parser.add_argument(
        "--before", required=True, type=lambda value: Path(value).resolve(strict=True)
    )
    parser.add_argument(
        "--after", required=True, type=lambda value: Path(value).resolve(strict=True)
    )
    parser.add_argument(
        "--historical-split",
        type=lambda value: Path(value).resolve(strict=True),
        help="directory containing the #728 dibs binary, to exercise a prior split and rollback",
    )
    parser.add_argument(
        "--alternate-entry",
        action="store_true",
        help="invoke the upgraded binary through a different path to the same file",
    )
    parser.add_argument("--tool", help="tool added or changed by the after build")
    parser.add_argument(
        "--description-contains",
        default="",
        help="optional distinguishing text for a changed tool",
    )
    args = parser.parse_args()
    root = Path(tempfile.mkdtemp(prefix="dibs-codex-hook-continuity-"))
    print(f"Private fixture: {root}", flush=True)
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Responses) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            exercise(root, args, server.server_port)
        finally:
            server.shutdown()


if __name__ == "__main__":
    main()
