// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { request } from "node:https"
import { createServer } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { daemonReady } from "./ready.ts"

const root = mkdtempSync(join(tmpdir(), "dibs-board-links-"))
const dibs = process.env.DIBS ?? "bin/dibs"
const dibd = process.env.DIBD ?? "bin/dibd"
const password = "isolated-link-fixture-password"
const children: ReturnType<typeof Bun.spawn>[] = []

async function freePort() {
  const server = createServer()
  await new Promise<void>((resolve, reject) => {
    server.on("error", reject)
    server.listen(0, "127.0.0.1", resolve)
  })
  const address = server.address()
  if (!address || typeof address === "string") throw new Error("expected a TCP address")
  await new Promise<void>((resolve) => server.close(() => resolve()))
  return "127.0.0.1:" + address.port
}

function check(condition: unknown, label: string) {
  if (!condition) throw new Error(label)
  console.log("✓ " + label)
}

async function cli(env: Record<string, string>, args: string[], input = password + "\n") {
  const child = Bun.spawn({
    cmd: [dibs, ...args], env: { ...process.env, ...env },
    stdin: Buffer.from(input), stdout: "pipe", stderr: "pipe",
  })
  const [status, stdout, stderr] = await Promise.all([
    child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
  ])
  return { status, stdout, stderr }
}

async function board(name: string) {
  const dir = join(root, name)
  mkdirSync(dir, { mode: 0o700 })
  const local = await freePort()
  const link = await freePort()
  const env = {
    DIBS_DIR: dir, DIBS_ADDR: "http://" + local, DIBS_ADMIN: "1", DIBS_HOST_ID: "link-fixture-" + name,
    DIBS_NOTIFY: "off", DIBS_ALLOW_PARALLEL: "1",
  }
  writeFileSync(join(dir, "dibs.toml"), `addr = "${local}"\n[link]\naddr = "${link}"\n`)
  const start = async () => {
    const proc = Bun.spawn({
      cmd: [dibd, "-dir", dir], env: { ...process.env, ...env },
      stdout: "ignore", stderr: Bun.file(join(dir, "daemon.log")),
    })
    children.push(proc)
    const secret = await daemonReady(dir, env.DIBS_ADDR, { proc, label: "board " + name })
    return { proc, secret }
  }
  const running = await start()
  const setup = await cli(env, ["admin", "set-password"], `${password}\n${password}\n`)
  check(setup.status === 0, "initialize private admin gate for " + name)
  return { dir, link, env, start, ...running }
}

async function stop(child: ReturnType<typeof Bun.spawn>) {
  if (child.exitCode !== null) return
  child.kill("SIGTERM")
  if (!await Promise.race([child.exited.then(() => true), Bun.sleep(2500).then(() => false)])) child.kill("SIGKILL")
  await child.exited
}

function linkRequest(
  target: Awaited<ReturnType<typeof board>>, source: Awaited<ReturnType<typeof board>> | undefined,
  path: string, headers: Record<string, string> = {},
) {
  const identity = (b: Awaited<ReturnType<typeof board>>) => readFileSync(join(b.dir, "link-identity.pem"))
  return new Promise<number>((resolve, reject) => {
    const req = request("https://" + target.link + path, {
      servername: "dibs-link.invalid", ca: identity(target),
      cert: source && identity(source), key: source && identity(source), headers,
    }, (res) => { res.resume(); resolve(res.statusCode ?? 0) })
    req.once("error", reject)
    req.setTimeout(5000, () => req.destroy(new Error("link request timed out")))
    req.end()
  })
}

try {
  const a = await board("alpha")
  const b = await board("beta")
  const list = await cli(a.env, ["link", "list"])
  check(list.status === 0 && JSON.parse(list.stdout).links.length === 0, "list through the real local admin command")
  const unauthorized = await fetch(a.env.DIBS_ADDR + "/api/admin/links", {
    method: "POST", headers: { "Content-Type": "application/json", "X-Dibs-Local": a.secret },
    body: JSON.stringify({ action: "list" }),
  })
  check(unauthorized.status === 401 || unauthorized.status === 403, "local coordination secret alone cannot administer links")
  const create = await cli(a.env, ["link", "create", "beta", "--peer", b.link])
  check(create.status === 0, "the operator creates a one-use invitation")
  const { code, id, pin } = JSON.parse(create.stdout)
  check(typeof code === "string" && typeof id === "string" && /^[0-9a-f]{64}$/.test(pin), "create returns code, generation and pin")
  const wire = JSON.parse(Buffer.from(code.split(".").at(-1), "base64url").toString("utf8"))
  wire.pin = "0".repeat(64)
  const wrong = code.slice(0, code.lastIndexOf(".") + 1) + Buffer.from(JSON.stringify(wire)).toString("base64url")
  check((await cli(b.env, ["link", "accept", wrong, "--as", "alpha"])).status !== 0, "a wrong server pin refuses enrollment")
  check((await cli(b.env, ["link", "accept", code, "--as", "alpha"])).status === 0, "the second board accepts the pinned invitation")
  check((await cli(b.env, ["link", "accept", code, "--as", "alpha"])).status === 0, "the same identity can retrieve its original enrollment")
  const c = await board("gamma")
  check((await cli(c.env, ["link", "accept", code, "--as", "alpha"])).status !== 0, "another board cannot redeem the spent invitation")
  const headers = { "X-Dibs-Link": id }
  check(await linkRequest(a, b, "/v1/directory", headers) === 200, "the enrolled certificate authorizes directory transport")
  check(await linkRequest(b, a, "/v1/directory", headers) === 200, "both boards recorded the other verifier")
  check(await linkRequest(a, b, "/mcp", { ...headers, "X-Dibs-Local": a.secret }) === 403, "link authority cannot reach the local MCP route")
  check(await linkRequest(a, c, "/v1/directory", headers) === 401, "generation alone gives another certificate no authority")
  await stop(a.proc)
  await a.start()
  check(await linkRequest(a, b, "/v1/directory", headers) === 200, "pin and enrollment survive a daemon restart")
  check((await cli(a.env, ["link", "revoke", "beta"])).status === 0, "admin revokes the local link")
  check(await linkRequest(a, b, "/v1/directory", headers) === 401, "the next request refuses the revoked link")
} catch (failure) {
  console.error(String(failure))
  for (const name of ["alpha", "beta", "gamma"]) {
    const path = join(root, name, "daemon.log")
    try { console.error(readFileSync(path, "utf8")) } catch { /* the fixture never started this board */ }
  }
  process.exitCode = 1
} finally {
  for (const child of children) await stop(child)
  rmSync(root, { recursive: true, force: true })
}
