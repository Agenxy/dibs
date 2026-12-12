// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { request } from "node:https"
import { createConnection, createServer, type Server, type Socket } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { daemonReady } from "./ready.ts"
import { fixtureDaemonEnv } from "./daemon_env"

const root = mkdtempSync(join(tmpdir(), "dibs-join-forward-"))
const hub = join(root, "hub")
mkdirSync(hub, { mode: 0o700 })
const dibs = process.env.DIBS ?? "bin/dibs"
const dibd = process.env.DIBD ?? "bin/dibd"
const host = "forward-fixture-host"
const password = "forward-fixture-admin"
const name = "dibs-join.invalid"

async function listen(server: Server): Promise<number> {
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject)
    server.listen(0, "127.0.0.1", resolve)
  })
  const address = server.address()
  if (!address || typeof address === "string") throw new Error("expected a TCP listener")
  return address.port
}

async function freePort() {
  const probe = createServer()
  const port = await listen(probe)
  await new Promise<void>((resolve) => probe.close(() => resolve()))
  return port
}

function check(condition: unknown, label: string) {
  if (!condition) throw new Error(label)
  console.log(`✓ ${label}`)
}

async function cli(args: string[], env: Record<string, string>, stdin = "") {
  const result = Bun.spawn({
    cmd: [dibs, ...args], env: { ...process.env, ...env }, stdin: Buffer.from(stdin), stdout: "pipe", stderr: "pipe",
  })
  const [status, stdout, stderr] = await Promise.all([
    result.exited, new Response(result.stdout).text(), new Response(result.stderr).text(),
  ])
  return { status, stdout, stderr }
}

function joinedRequest(
  port: number, ca: Buffer, headers: Record<string, string>, path = "/mcp", method = "POST",
) {
  return new Promise<number>((resolve, reject) => {
    const req = request({
      host: "127.0.0.1", port, servername: name, ca, method, path,
      headers: { "Content-Type": "application/json", ...headers },
    }, (res) => { res.resume(); resolve(res.statusCode ?? 0) })
    req.once("error", reject)
    req.setTimeout(5000, () => req.destroy(new Error("joined listener request timed out")))
    req.end(method === 'POST' ? '{"jsonrpc":"2.0","id":1,"method":"ping"}' : undefined)
  })
}

const primary = await freePort()
const joined = await freePort()
const authority = `127.0.0.1:${primary}`
const base = `http://${authority}`
const hubEnv = { DIBS_DIR: hub, DIBS_ADDR: base, DIBS_ADMIN: "1", DIBS_HOST_ID: "forward-fixture-hub" }
writeFileSync(join(hub, "dibs.toml"), `addr = "${authority}"\n[join]\naddr = "127.0.0.1:${joined}"\n`, { mode: 0o600 })

// The relay has no certificates or credentials. It copies encrypted TCP bytes.
const sockets = new Set<Socket>()
function tcpRelay(target: number) {
  return createServer((incoming) => {
    const outgoing = createConnection({ host: "127.0.0.1", port: target })
    for (const socket of [incoming, outgoing]) {
      sockets.add(socket)
      socket.on("close", () => sockets.delete(socket))
    }
    incoming.on("error", () => outgoing.destroy())
    outgoing.on("error", () => incoming.destroy())
    incoming.pipe(outgoing).pipe(incoming)
  })
}
const relay = tcpRelay(joined)
const alternateRelay = tcpRelay(joined)
const relayPort = await listen(relay)
const alternatePort = await listen(alternateRelay)
const forward = "127.0.0.1:" + relayPort
const logs = Bun.file(join(root, "dibd.log"))
const daemon = Bun.spawn({
  cmd: [dibd, "-dir", hub],
  env: fixtureDaemonEnv(hub, { ...process.env, ...hubEnv, DIBS_NOTIFY: "off", DIBS_ALLOW_PARALLEL: "1" }),
  stdout: "ignore", stderr: logs,
})

try {
  const secret = await daemonReady(hub, base, { proc: daemon, label: "loopback hub with joined listener" })
  const recipe = await cli(["mcp-config", "--board", "https://" + forward], {
    DIBS_DIR: root, HOME: root, USERPROFILE: root, DIBS_HOST_ID: host,
  })
  check(recipe.status === 0 && recipe.stdout.includes("dibs fingerprint --join") &&
    recipe.stdout.includes("dibs trust '" + forward + "' --pin"), "mcp-config supplies the scoped pin command")
  const configStart = recipe.stdout.indexOf('{\n  "mcpServers"')
  const configEnd = recipe.stdout.indexOf("\n\n# Codex", configStart)
  const { env: joinEnv, args: bridgeArgs } = JSON.parse(recipe.stdout.slice(configStart, configEnd)).mcpServers.dibs
  const client = joinEnv.DIBS_DIR
  check(client.startsWith(root) && joinEnv.DIBS_ADDR === "https://" + forward &&
    joinEnv.DIBS_TRANSPORT === "https", "the generated bridge uses only the forwarded HTTPS profile")
  const setup = await cli(["admin", "set-password"], hubEnv, `${password}\n${password}\n`)
  check(setup.status === 0, `set isolated admin password: ${setup.stderr}`)
  const enrollment = await cli(["host", "add", "Joined fixture", "--host-id", host], hubEnv, `${password}\n`)
  check(enrollment.status === 0, "the primary listener enrolls a host as admin")
  const credential: string = JSON.parse(enrollment.stdout).credential
  check((await cli(["host", "import"], joinEnv, credential)).status === 0, "the joiner imported its credential")
  check(!existsSync(join(client, "local.secret")), "the joiner has no local.secret")
  const ca = readFileSync(join(hub, "tls-ca.pem"))

  check(await joinedRequest(relayPort, ca, { "X-Dibs-Local": secret }) === 401,
    "the forwarded TLS listener refuses the primary listener's local.secret")
  check(await joinedRequest(relayPort, ca, {}) === 401, "the forwarded listener requires a host credential")
  check(await joinedRequest(relayPort, ca, { Cookie: "fixture-browser-session" }) === 401,
    "a cookie supplies no authority on the join listener")
  const hostHeader = { "X-Dibs-Host-Credential": credential }
  check(await joinedRequest(relayPort, ca, hostHeader, "/api/board", "GET") === 403,
    "the forwarded host credential cannot read the hub browser board")
  check(await joinedRequest(relayPort, ca, { ...hostHeader, Origin: "https://" + forward }) === 403,
    "the forwarded listener rejects browser-origin requests")
  check(await joinedRequest(relayPort, ca, hostHeader) === 200,
    "the real TLS listener accepts its host credential through the relay")
  const plain = await fetch(base + "/mcp", {
    method: "POST", headers: { "Content-Type": "application/json", "X-Dibs-Host-Credential": credential },
    body: '{"jsonrpc":"2.0","id":1,"method":"ping"}',
  })
  check(plain.status === 401, "the plaintext primary listener refuses host credentials")

  const fingerprint = await cli(["fingerprint", "--join"], hubEnv)
  const pin = /^key pin ([0-9a-f]{64})$/m.exec(fingerprint.stdout)?.[1]
  check(fingerprint.status === 0 && pin, "the hub prints the join listener's board CA pin")
  const wrongPin = await cli(["trust", forward, "--pin", "0".repeat(64)], joinEnv)
  check(wrongPin.status !== 0 && wrongPin.stderr.includes("dibs fingerprint --join"),
    "trust refuses an incorrect pin and names the join listener fingerprint command")
  check((await cli(["trust", forward], joinEnv)).status !== 0,
    "the dedicated join listener requires a supplied pin")
  check((await cli(["register", "--name", "untrusted-fixture", "--json"], joinEnv)).status !== 0,
    "the joiner refuses the TLS endpoint before pinning it")
  const trust = await cli(["trust", forward, "--pin", pin!], joinEnv)
  check(trust.status === 0, `the joiner pins the board through the relay: ${trust.stderr}`)
  check(!existsSync(join(client, "trusted-certs.pem")), "the board CA stays out of the general trust store")
  check((await cli(["register", "--name", "untrusted-port", "--json"], {
    ...joinEnv, DIBS_ADDR: "https://127.0.0.1:" + alternatePort,
  })).status !== 0, "a pin for one forwarding authority does not authorize another port")
  const bridgeInput = [
    { jsonrpc: "2.0", id: 1, method: "initialize", params: {
      protocolVersion: "2026-07-28", capabilities: {}, clientInfo: { name: "forward-fixture", version: "e2e" },
    } },
    { jsonrpc: "2.0", method: "notifications/initialized" },
    { jsonrpc: "2.0", id: 2, method: "tools/call", params: {
      name: "register", arguments: { name: "forward-worker", description: "forward fixture", nonce: "fixture-forward" },
    } },
  ].map((line) => JSON.stringify(line)).join("\n") + "\n"
  const bridge = await cli(bridgeArgs, joinEnv, bridgeInput)
  const reply = bridge.stdout.trim().split("\n").filter(Boolean).map((line) => JSON.parse(line)).find((row) => row.id === 2)
  const registered = JSON.parse(reply?.result?.content?.[0]?.text ?? "{}")
  check(bridge.status === 0 && registered.agent_id && registered.token,
    "the configured stdio bridge registers over the pinned TCP relay (" + (reply?.error?.message ?? "MCP") + ")")
  const roster = await fetch(base + "/api/board", { headers: { "X-Dibs-Local": secret } }).then((res) => res.json())
  const agent = roster.agents.find((row: any) => row.name === "forward-worker")
  check(agent?.agent?.host_id === host, "the hub records the enrolled host instead of its loopback identity")
  check((await cli(["doctor"], hubEnv)).stdout.includes(`127.0.0.1:${joined}`), "hub doctor reports the join listener")
  check((await cli(["doctor"], joinEnv)).stdout.includes("joined host credential accepted over HTTPS"),
    "joiner doctor verifies the joined host through the relay")

  const invalid = join(root, "unsafe")
  mkdirSync(invalid, { mode: 0o700 })
  writeFileSync(join(invalid, "dibs.toml"), '[join]\naddr = "0.0.0.0:' + joined + '"\n', { mode: 0o600 })
  const doctor = await cli(["doctor"], { ...hubEnv, DIBS_DIR: invalid })
  check(doctor.stdout.includes("unsafe joined-host listener configuration") && doctor.stdout.includes("literal loopback"),
    "doctor warns that a wildcard join address is unsafe")
  const refused = Bun.spawnSync({
    cmd: [dibd, "-check", "-dir", invalid],
    env: fixtureDaemonEnv(invalid, { ...process.env, ...hubEnv }),
    stdout: "ignore", stderr: "pipe",
  })
  check(refused.exitCode !== 0 && refused.stderr.toString().includes("literal loopback"),
    "the daemon refuses a wildcard join address during configuration validation")


  check((await cli(["host", "revoke", host], hubEnv, `${password}\n`)).status === 0, "the hub revokes the credential")
  check(await joinedRequest(relayPort, ca, { "X-Dibs-Host-Credential": credential }) === 401,
    "the joined listener refuses the revoked credential on the next request")
} catch (error) {
  console.error(String(error))
  console.error(await logs.text().catch(() => ""))
  process.exitCode = 1
} finally {
  for (const socket of sockets) socket.destroy()
  relay.close()
  alternateRelay.close()
  daemon.kill("SIGTERM")
  if (!await Promise.race([daemon.exited.then(() => true), Bun.sleep(2000).then(() => false)])) daemon.kill("SIGKILL")
  await daemon.exited
  rmSync(root, { recursive: true, force: true })
}
