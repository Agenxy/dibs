// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import { createHash } from "node:crypto"
import { createServer } from "node:net"
import { join } from "node:path"

export type ReadyOpts = {
  proc?: { exitCode: number | null }
  timeoutMs?: number
  label?: string
}

/** Let the OS choose a secondary fixture port. Readiness still checks its owner
 * after the probe releases it and the child binds. */
export async function freeLoopbackPort(): Promise<number> {
  const server = createServer()
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject)
    server.listen(0, "127.0.0.1", resolve)
  })
  try {
    const address = server.address()
    if (!address || typeof address === "string") throw new Error("expected a TCP address")
    return address.port
  } finally {
    await new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve()))
  }
}

// Match boardconfig.BoardFingerprint. The local coordination refusal exposes
// this diagnostic fingerprint without asking the caller to send credentials.
function boardFingerprint(node: string): string {
  return createHash("sha256").update("dibs-board-identity\0" + node).digest("hex").slice(0, 32)
}

/** Return the fixture secret only once OUR listener is answering. HTTPS
 * fixtures prove possession of a certificate under their generated CA.
 * Plain loopback fixtures prove the board fingerprint from their data dir. */
export async function daemonReady(dir: string, base: string, opts: ReadyOpts = {}): Promise<string> {
  const timeoutMs = opts.timeoutMs ?? 10_000
  const who = opts.label ?? base
  const deadline = performance.now() + timeoutMs
  const url = new URL(base)
  const tls = url.protocol === "https:"
  const identityFile = Bun.file(join(dir, tls ? "tls-ca.pem" : "node_id"))
  const secretFile = Bun.file(join(dir, "local.secret"))
  let detail = "fixture identity files unavailable"

  while (performance.now() < deadline) {
    const code = opts.proc?.exitCode
    if (code !== undefined && code !== null) {
      throw new Error(`dibd (${who}) exited with status ${code} before its listener was verified at ${base}`)
    }
    try {
      const [identity, secret] = (await Promise.all([identityFile.text(), secretFile.text()])).map((s) => s.trim())
      if (identity && secret) {
        if (detail === "fixture identity files unavailable") detail = "fixture listener did not answer"
        const signal = AbortSignal.timeout(Math.max(1, Math.min(1000, Math.ceil(deadline - performance.now()))))
        const response = await fetch(new URL(tls ? "/livez" : "/mcp", url), {
          method: tls ? "GET" : "POST",
          redirect: "error",
          signal,
          ...(tls ? { tls: { ca: identity } } : {}),
        })
        const verified = tls
          ? response.ok && (await response.text()) === "ok\n"
          : response.status === 401 && response.headers.get("X-Dibs-Board") === boardFingerprint(identity)
        if (!response.bodyUsed) await response.body?.cancel()
        if (verified && opts.proc?.exitCode == null) return secret
        detail = `HTTP ${response.status} did not verify the fixture identity`
      }
    } catch {
      // File creation, bind or TLS may still be in progress. An unrelated
      // listener's reply can never satisfy the identity check.
    }
    await Bun.sleep(25)
  }
  throw new Error(`dibd (${who}) could not verify its listener at ${base} within ${timeoutMs}ms: ${detail}`)
}
