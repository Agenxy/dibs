// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import { mkdirSync } from "node:fs"
import { join } from "node:path"

// A temporary board directory alone still exposes installed client state.
// Keep the daemon's home inside the board fixture so restarts see the same
// synthetic clients and the fixture's normal cleanup removes them.
export function fixtureDaemonEnv(dir: string, env = process.env) {
  const home = join(dir, "home")
  mkdirSync(home, { recursive: true, mode: 0o700 })
  return {
    ...env,
    HOME: home,
    USERPROFILE: home,
    CODEX_HOME: join(home, ".codex"),
    CLAUDE_CONFIG_DIR: join(home, ".claude"),
  }
}
