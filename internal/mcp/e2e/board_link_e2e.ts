// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { request } from "node:https"
import { createConnection, createServer } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { daemonReady } from "./ready.ts"
import { fixtureDaemonEnv } from "./daemon_env"

const root = mkdtempSync(join(tmpdir(), "dibs-board-links-"))
const dibs = process.env.DIBS ?? "bin/dibs"
const dibd = process.env.DIBD ?? "bin/dibd"
const password = "isolated-link-fixture-password"
const children: ReturnType<typeof Bun.spawn>[] = []
const relays: ReturnType<typeof createServer>[] = []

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

async function oneWayRelay(target: string) {
  let blocked = false
  let rejected = 0
  let forwarded = 0
  const server = createServer((incoming) => {
    incoming.on("error", () => incoming.destroy())
    if (blocked) {
      rejected++
      incoming.destroy()
      return
    }
    forwarded++
    const upstream = createConnection(Number(target.split(":").at(-1)), "127.0.0.1")
    upstream.on("error", () => incoming.destroy())
    incoming.on("close", () => upstream.destroy())
    upstream.on("close", () => incoming.destroy())
    incoming.pipe(upstream).pipe(incoming)
  })
  await new Promise<void>((resolve, reject) => {
    server.on("error", reject)
    server.listen(0, "127.0.0.1", resolve)
  })
  relays.push(server)
  const address = server.address()
  if (!address || typeof address === "string") throw new Error("expected a relay address")
  return {
    address: "127.0.0.1:" + address.port,
    block: (value: boolean) => { blocked = value },
    rejected: () => rejected,
    forwarded: () => forwarded,
  }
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
      cmd: [dibd, "-dir", dir], env: fixtureDaemonEnv(dir, { ...process.env, ...env }),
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

function linkExchange(
  target: Awaited<ReturnType<typeof board>>, source: Awaited<ReturnType<typeof board>> | undefined,
  path: string, headers: Record<string, string> = {}, body = "",
) {
  const identity = (b: Awaited<ReturnType<typeof board>>) => readFileSync(join(b.dir, "link-identity.pem"))
  return new Promise<{ status: number; body: string }>((resolve, reject) => {
    const req = request("https://" + target.link + path, {
      servername: "dibs-link.invalid", ca: identity(target),
      cert: source && identity(source), key: source && identity(source),
      method: body ? "POST" : "GET", headers: { ...headers, "Content-Type": "application/json" },
    }, (res) => {
      let response = ""
      res.setEncoding("utf8")
      res.on("data", (chunk) => { response += chunk })
      res.on("end", () => resolve({ status: res.statusCode ?? 0, body: response }))
    })
    req.once("error", reject)
    req.setTimeout(5000, () => req.destroy(new Error("link request timed out")))
    req.end(body || undefined)
  })
}

async function linkRequest(
  target: Awaited<ReturnType<typeof board>>, source: Awaited<ReturnType<typeof board>> | undefined,
  path: string, headers: Record<string, string> = {},
) {
  return (await linkExchange(target, source, path, headers)).status
}

async function call(target: Awaited<ReturnType<typeof board>>, name: string, args: Record<string, unknown>) {
  const response = await fetch(target.env.DIBS_ADDR + "/mcp", {
    method: "POST",
    headers: {
      "Content-Type": "application/json", "X-Dibs-Local": target.secret, "MCP-Protocol-Version": "2026-07-28",
    },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }),
  })
  const rpc = await response.json()
  return rpc.result?.content?.[0]?.text ? JSON.parse(rpc.result.content[0].text) : rpc
}

async function member(target: Awaited<ReturnType<typeof board>>, name: string) {
  const registration = await call(target, "register", { name, kind: "persistent", nonce: "fixture-" + name })
  check(registration.token && registration.agent_id, "register a real local mailbox for " + name)
  return registration
}

async function manager(target: Awaited<ReturnType<typeof board>>, name: string) {
  const agent = await member(target, name)
  const created = await call(target, "create_project", { token: agent.token, name: "tools", managers: [agent.agent_id] })
  check(created.ok && created.project_id, "publish a real manager address")
  return { ...agent, project: created.project_id }
}

async function eventually<T>(read: () => Promise<T>, ready: (r: T) => boolean): Promise<T> {
  const until = Date.now() + 8000
  for (;;) {
    const result = await read()
    if (ready(result)) return result
    if (Date.now() >= until) throw new Error("timed out waiting for the board-link result")
    await Bun.sleep(25)
  }
}

try {
  const a = await board("alpha")
  const b = await board("beta")
  const relay = await oneWayRelay(b.link)
  const list = await cli(a.env, ["link", "list"])
  check(list.status === 0 && JSON.parse(list.stdout).links.length === 0, "list through the real local admin command")
  const unauthorized = await fetch(a.env.DIBS_ADDR + "/api/admin/links", {
    method: "POST", headers: { "Content-Type": "application/json", "X-Dibs-Local": a.secret },
    body: JSON.stringify({ action: "list" }),
  })
  check(unauthorized.status === 401 || unauthorized.status === 403, "local coordination secret alone cannot administer links")
  const create = await cli(a.env, ["link", "create", "beta", "--peer", relay.address])
  check(create.status === 0, "the operator creates a one-use invitation")
  const { code, id, pin } = JSON.parse(create.stdout)
  const fingerprint = await cli(a.env, ["link", "fingerprint"])
  check(fingerprint.status === 0 && JSON.parse(fingerprint.stdout).key_pin === pin,
    "the advertised link fingerprint equals the dedicated invitation pin")
  check(typeof code === "string" && typeof id === "string" && /^[0-9a-f]{64}$/.test(pin), "create returns code, generation and pin")
  const wire = JSON.parse(Buffer.from(code.split(".").at(-1), "base64url").toString("utf8"))
  wire.pin = "0".repeat(64)
  const wrong = code.slice(0, code.lastIndexOf(".") + 1) + Buffer.from(JSON.stringify(wire)).toString("base64url")
  check((await cli(b.env, ["link", "accept", wrong, "--as", "alpha"])).status !== 0, "a wrong server pin refuses enrollment")
  check((await cli(b.env, ["link", "accept", code, "--as", "alpha"])).status === 0, "the second board accepts the pinned invitation")
  check((await cli(b.env, ["link", "accept", code, "--as", "alpha"])).status === 0, "the same identity can retrieve its original enrollment")
  const c = await board("gamma")
  check((await cli(c.env, ["link", "accept", code, "--as", "alpha"])).status !== 0, "another board cannot redeem the spent invitation")
  const checkForward = await cli(a.env, ["doctor", "--links", "--json"])
  check(checkForward.status === 0 && JSON.parse(checkForward.stdout).checks.some((row: any) =>
    row.level === "ok" && row.what.includes("reached the pinned TLS key")),
    "doctor checks pinned TLS through the configured forward")
  const headers = { "X-Dibs-Link": id }
  check(await linkRequest(a, b, "/v1/directory", headers) === 200, "the enrolled certificate authorizes directory transport")
  check(await linkRequest(b, a, "/v1/directory", headers) === 200, "both boards recorded the other verifier")
  check(await linkRequest(a, b, "/mcp", { ...headers, "X-Dibs-Local": a.secret }) === 403, "link authority cannot reach the local MCP route")
  check(await linkRequest(a, c, "/v1/directory", headers) === 401, "generation alone gives another certificate no authority")
  const alpha = await manager(a, "alpha-lead")
  const beta = await manager(b, "beta-lead")
  const queued = await call(a, "send", {
    token: alpha.token, to: beta.agent_id + "@beta", type: "notify", body: "hello from alpha", op_id: "alpha-1",
  })
  check(queued.ok && queued.msg_serial && queued.link_state === "queued", "the real send tool queues cross-board mail")
  const received = await eventually(
    () => call(b, "inbox", { token: beta.token }),
    (r) => (r.inbox ?? []).some((m: any) => m.body === "hello from alpha"),
  )
  check(received.inbox.filter((m: any) => m.body === "hello from alpha").length === 1, "beta receives exactly one alpha envelope")
  const receipt = await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: queued.msg_serial, include_body: true }),
    (r) => r.message?.link_mail?.state === "delivered",
  )
  check(receipt.message.link_mail.receipt_serial > 0, "the sender sees beta's recorded delivery receipt")
  const back = await call(b, "send", {
    token: beta.token, to: alpha.agent_id + "@alpha", type: "notify", body: "hello from beta",
  })
  check(back.ok && back.msg_serial, "the other board can send in the reverse direction")
  await eventually(
    () => call(a, "inbox", { token: alpha.token }),
    (r) => (r.inbox ?? []).some((m: any) => m.body === "hello from beta"),
  )
  const retry = await call(a, "send", {
    token: alpha.token, to: beta.agent_id + "@beta", type: "notify", body: "hello from alpha", op_id: "alpha-1",
  })
  check(retry.msg_serial === queued.msg_serial && retry.deduplicated, "sender op_id retry returns its original serial")
  const question = await call(a, "send", {
    token: alpha.token, to: beta.agent_id + "@beta", type: "question", body: "can responses cross the link?",
  })
  const addressed = await eventually(
    () => call(b, "inbox", { token: beta.token }),
    (r) => (r.inbox ?? []).some((m: any) => m.body === "can responses cross the link?"),
  )
  const incoming = addressed.inbox.find((m: any) => m.body === "can responses cross the link?")
  const answer = await call(b, "respond", {
    token: beta.token, msg_serial: incoming.serial, disposition: "answer", body: "yes, from beta",
  })
  check(answer.ok && answer.link_outcome === "queued", "a normal response queues its peer outcome")
  await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: question.msg_serial, include_body: true }),
    (r) => r.message?.response === "yes, from beta",
  )

  const visible = await member(b, "visible-member")
  const privateMember = await member(b, "private-member")
  check((await call(b, "join_project", {
    token: visible.token, project_id: beta.project, charter_version: 1,
  })).ok, "the public fixture accepts its first charter")
  check((await call(b, "join_project", {
    token: privateMember.token, project_id: beta.project, charter_version: 1,
  })).ok, "the private fixture accepts its first charter")
  check((await call(b, "publish_project_charter", {
    token: beta.token, project_id: beta.project, charter_version: 2,
    charter: { outside_mail: "via_manager" }, public_members: [visible.agent_id],
  })).ok, "the manager explicitly exports one member")
  check((await cli(a.env, ["link", "retry"])).status === 0, "operator can trigger work and directory refresh without a timer")
  const directory = await eventually(
    () => call(a, "list_projects", { token: alpha.token }),
    (r) => (r.linked_boards ?? []).some((row: any) =>
      (row.agents ?? []).some((agent: any) => agent.address === visible.agent_id + "@beta")),
  )
  const peer = directory.linked_boards.find((row: any) => row.board === "beta")
  check(peer.agents.every((agent: any) => !("role" in agent) && agent.address !== privateMember.agent_id + "@beta"),
    "the remote directory carries public addresses and names with no roles or private member")
  const v1 = await call(a, "send", {
    token: alpha.token, to: visible.agent_id + "@beta", type: "notify", body: "v1 still allows outside mail",
  })
  await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: v1.msg_serial, include_body: true }),
    (r) => r.message?.link_mail?.state === "delivered",
  )
  check((await call(b, "join_project", {
    token: visible.token, project_id: beta.project, charter_version: 2,
  })).ok, "the fixture opts into manager-routed mail")
  const refused = await call(a, "send", {
    token: alpha.token, to: visible.agent_id + "@beta", type: "notify", body: "v2 refuses direct outside mail",
  })
  await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: refused.msg_serial, include_body: true }),
    (r) => r.message?.link_mail?.refusal === "E_PROJECT_MAIL",
  )

  relay.block(true)
  const blockedForward = await cli(a.env, ["doctor", "--links", "--json"])
  check(blockedForward.status !== 0 && JSON.parse(blockedForward.stdout).checks.some((row: any) =>
    row.level === "problem" && row.what.includes("opened TCP") && row.fix.includes("supgang forward")),
    "doctor distinguishes an open forward that cannot reach peer TLS")
  const beforeBlocked = relay.rejected()
  const stalled = await call(a, "send", {
    token: alpha.token, to: beta.agent_id + "@beta", type: "notify", body: "retry after an inbound directory read",
  })
  check(stalled.ok && stalled.link_state === "queued" && stalled.hint.includes("dibs link retry"),
    "a queued sender can see the admin retry hint")
  // The normal pass attempts a directory refresh and delivery. Wait until the
  // relay has rejected both, so opening it cannot rescue the first attempt.
  await eventually(async () => relay.rejected(), (n) => n >= beforeBlocked + 2)
  relay.block(false)
  const beforeContact = relay.forwarded()
  check(await linkRequest(a, b, "/v1/directory", headers) === 200, "the peer makes one authenticated inbound directory call")
  const resumed = await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: stalled.msg_serial, include_body: true }),
    (r) => r.message?.link_mail?.state === "delivered",
  )
  check(resumed.message.link_mail.receipt_serial > 0, "inbound directory contact alone retries the outbound head")
  check(relay.forwarded() === beforeContact + 1, "the retry sends only the queued delivery, without echoing a directory probe")

  await stop(b.proc)
  const offline = await call(a, "send", {
    token: alpha.token, to: beta.agent_id + "@beta", type: "notify", body: "survives a lost receipt",
  })
  const waiting = await call(a, "read_mail", { token: alpha.token, msg_serial: offline.msg_serial, include_body: true })
  check(waiting.message?.link_mail?.state === "queued", "an offline peer leaves the message durably queued")
  await stop(a.proc)
  Object.assign(b, await b.start())
  const packet = JSON.stringify({
    sequence: waiting.message.link_mail.sequence, origin: offline.msg_serial,
    from: alpha.agent_id, to: beta.agent_id, type: "notify", body: "survives a lost receipt",
  })
  // Commit the queued transfer at B while A is stopped. A cannot consume this
  // response, so its next startup must replay the same head.
  const committed = await linkExchange(b, a, "/v1/deliver", headers, packet)
  check(committed.status === 200 && JSON.parse(committed.body).receipt.serial, "receiver commits before the sender has a receipt")
  const duplicate = await linkExchange(b, a, "/v1/deliver", headers, packet)
  check(duplicate.status === 200 && duplicate.body === committed.body, "same envelope returns exactly the original receipt")
  await stop(b.proc)
  Object.assign(a, await a.start())
  Object.assign(b, await b.start())
  const recovered = await eventually(
    () => call(a, "read_mail", { token: alpha.token, msg_serial: offline.msg_serial, include_body: true }),
    (r) => r.message?.link_mail?.state === "delivered",
  )
  check(recovered.message.link_mail.receipt_serial === JSON.parse(committed.body).receipt.serial,
    "both boards restart and the sender recovers the existing receipt")
  const box = await call(b, "inbox", { token: beta.token })
  check(box.inbox.filter((m: any) => m.body === "survives a lost receipt").length === 1,
    "neither duplicate nor restart creates a second delivery")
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
  for (const relay of relays) relay.close()
  rmSync(root, { recursive: true, force: true })
}
