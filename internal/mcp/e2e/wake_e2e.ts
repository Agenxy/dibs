// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

/**
 * End-to-end test for `[wake.exec]`: reaching an agent that is NOT running.
 *
 * WHY THIS TEST EXISTS, in the exact shape it has:
 *
 * Every other delivery path waits for the agent to come to Dibs, so an idle
 * session never sees its mail. `[wake.exec]` is the answer, and the first
 * version of it did not work in the one configuration anybody runs: it
 * substituted the agent's `session_id`, which the stdio bridge invents as
 * `host-<ppid>`, and the resume command it produced named no thread. The
 * subprocess started, failed, and the mail stayed unread. Every unit test
 * passed, because they all built an agent whose primary id was already a uuid.
 *
 * The identifier that CAN be resumed does not arrive with `register` at all. It
 * arrives earlier, on the harness's own SessionStart hook, and is adopted by
 * the agent that registers afterwards in the same directory. That handoff spans
 * three components -- the hook binding in plugins/codex/hooks/hooks.json, the
 * announced-session join, and the waker's substitution -- and the defect lived
 * exactly in the gap between them, which is the one place no unit test looks.
 *
 * So this test walks the whole chain against the REAL daemon, with a real
 * dibs.toml and a real subprocess:
 *
 *   hook_poll(session_id=<uuid>, cwd=X)   the SessionStart hook, as configured
 *   register(cwd=X)                       adopts that uuid
 *   send(type=question)                   somebody is now blocked
 *   -> the operator's command runs, carrying the UUID and not host-<ppid>
 *
 * It also pins the three decisions that make the feature safe rather than
 * merely working: a `notify` arrives too, a burst is one wake and not three,
 * and an agent with no resumable identifier is left alone.
 *
 * Run: DIBD=$PWD/bin/dibd bun internal/mcp/e2e/wake_e2e.ts
 */
import { existsSync, mkdtempSync, rmSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { basename, dirname, join } from "node:path"
import { daemonReady, freeLoopbackPort } from "./ready.ts"
import { fixtureDaemonEnv } from "./daemon_env"

const PORT = process.env.PORT ?? "4939"
const ADDR = `127.0.0.1:${PORT}`

let failures = 0
let checks = 0
function check(name: string, cond: boolean, detail = "") {
  checks++
  if (cond) console.log(`  \x1b[32m✓\x1b[0m ${name}`)
  else { failures++; console.log(`  \x1b[31m✗\x1b[0m ${name}${detail ? ". " + detail : ""}`) }
}

function finishFixture(dir: string, log: string, passed: boolean, label: string) {
  if (passed) {
    rmSync(dir, { recursive: true, force: true })
    return
  }
  console.error(`${label} failed; keeping daemon data and stderr at ${dir}`)
  try { console.error(readFileSync(log, "utf8").split("\n").slice(-80).join("\n")) }
  catch (error) { console.error(`Cannot read daemon stderr: ${error}`) }
}

async function toolResult(response: Response, name: string): Promise<any> {
  const reply = await response.json() as any
  if (!response.ok || reply.error || !reply.result?.content?.[0]?.text) {
    throw new Error(`setup ${name}: HTTP ${response.status}, RPC ${reply.error?.message ?? "missing result"}`)
  }
  const value = JSON.parse(reply.result.content[0].text)
  if (reply.result.isError || value.error || value.ok === false) {
    throw new Error(`setup ${name}: ${value.code ?? "refused"}: ${value.message ?? value.error ?? "ok:false"}`)
  }
  return value
}

const home = process.env.HOME
const dibd = process.env.DIBD ?? `${home}/.local/bin/dibd`

const dir = mkdtempSync(join(tmpdir(), "dibs-wake-e2e-"))
const project = join(dir, "project")
mkdirSync(project)

// The wake command. A real program on argv, never a shell string: the whole
// point of the argv form is that a message body written by a hostile peer is
// one argument and cannot become a command. This recorder appends whatever it
// was handed, so the assertions below read the SUBSTITUTED values rather than
// merely observing that something ran.
const recorder = join(dir, "recorder.ts")
const log = join(dir, "wakes.jsonl")
// It can also FAIL, on demand: a wake command that cannot run is the case the
// failure accounting gets wrong, and a recorder that always exits 0 can never
// show it.
// APPENDS, and that word has to be true. It read the whole file and rewrote
// old-contents-plus-line, which is a read-modify-write: if duplicate suppression
// regressed and three processes started at once, all three could read the same
// old content and clobber each other, the file could finish one line longer,
// and the burst check below would pass against the exact defect it exists to
// catch. Each process writes its own file instead, and the count is the number
// of files.
await Bun.write(recorder, `
import { writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
// Real wake commands need not start within the test's 1500ms settling window.
// Delay the first notify AND question through the daemon's actual command path,
// so reverting either arrival barrier deterministically breaks this fixture.
const kind = Bun.argv[7]
let first = false
if (kind === "notify" || kind === "question") {
  try {
    writeFileSync(join(dirname(Bun.argv[2]), "slow-first-" + kind), "", { flag: "wx" })
    first = true
  } catch (error) {
    if (error.code !== "EEXIST") throw error
  }
}
if (first) await Bun.sleep(1600)
const line = JSON.stringify(Bun.argv.slice(3)) + "\\n"
// Deliberately put the later question before the earlier notify in filename
// order. PIDs can cross this digit boundary or wrap in a real gate too; a
// recorder filename is an identity, never a cross-process clock.
const order = first ? (kind === "notify" ? "998" : "1002") : String(process.pid)
await Bun.write(Bun.argv[2] + "." + order + "." + process.pid + "." + Bun.nanoseconds(), line)
if (await Bun.file(Bun.argv[2] + ".fail").exists()) process.exit(3)
`)

// No wake cooldown: successful arrivals are not paced. The fixture waits for
// each arrival, then keeps its original settling and exact-count checks.
await Bun.write(join(dir, "dibs.toml"), `
[wake.exec.codex]
argv = ["${process.execPath}", "${recorder}", "${log}", "{thread}", "{message}", "{agent}", "{from}", "{type}"]
`)

// ── a harness session the daemon can actually reach ──────────────────────
// The socket wake is the route that needs no [wake.exec] entry, so proving it
// needs a session that really is listening. This stands up what Claude Code
// publishes: a key file, a sidecar, and a bound socket.
//
// THIS PROCESS'S OWN PID, because the discovery guard checks the pid is alive
// before offering a session. An invented one is correctly refused, so a fixture
// that used one would be asserting nothing.
const PEER_PID = process.pid
const PEER_SESSION = "5e6d7c8b-9a01-4b2c-8d3e-4f5a6b7c8d9e"
const peerHome = join(dir, "home")
mkdirSync(join(peerHome, ".claude", "sessions"), { recursive: true })
writeFileSync(
  join(peerHome, ".claude", "sessions", `${PEER_PID}.${"c".repeat(64)}.key`),
  JSON.stringify({ peerToken: "d".repeat(32) }))
writeFileSync(
  join(peerHome, ".claude", "sessions", `${PEER_PID}.json`),
  JSON.stringify({ pid: PEER_PID, sessionId: PEER_SESSION, cwd: project }))
// A SHORT runtime dir: a unix socket path is bounded near 104 bytes, and the
// default temp dir is long enough on macOS that binding under it fails.
const peerRun = mkdtempSync("/tmp/wr")
mkdirSync(join(peerRun, "cc-socks"), { recursive: true })
const peerSock = join(peerRun, "cc-socks", `${PEER_PID}.sock`)
let peerGot = ""
let peerResolve: (v: string) => void = () => {}
const peerHeard = new Promise<string>((r) => { peerResolve = r })
Bun.listen({
  unix: peerSock,
  socket: {
    data(_s, d) {
      peerGot += d.toString()
      if (peerGot.split("\n").filter(Boolean).length >= 2) peerResolve(peerGot)
    },
  },
})

const daemonErr = join(dir, "dibd.err")
const daemon = Bun.spawn({
  cmd: [dibd, "-dir", dir, "-addr", ADDR],
  env: fixtureDaemonEnv(dir, {
    ...process.env, DIBS_ALLOW_PARALLEL: "1", DIBS_LOG_DEBUG: "1",
    XDG_RUNTIME_DIR: peerRun,
  }),
  stdout: "ignore", stderr: Bun.file(daemonErr),
})
const cleanup = (code = 1) => {
  try { daemon.kill() } catch {}
  finishFixture(dir, daemonErr, code === 0 && failures === 0, "wake")
}
process.on("exit", cleanup)

// Waits for the LISTENER, not for local.secret: see ready.ts.
let secret = ""
try {
  secret = await daemonReady(dir, `http://${ADDR}`, { proc: daemon, label: "wake" })
} catch (err) {
  // A failing probe is usually a broken probe: say WHY the daemon did not come
  // up rather than leaving a reader to guess. This test spent a run on a
  // refusal it swallowed.
  console.error(`${(err as Error).message}. Its stderr:`)
  try { console.error(readFileSync(daemonErr, "utf8")) } catch {}
  process.exit(1)
}

let rpcId = 0
async function call(name: string, args: Record<string, unknown>, meta?: Record<string, unknown>): Promise<any> {
  const params: Record<string, unknown> = { name, arguments: args }
  if (meta) params._meta = meta
  const res = await fetch(`http://${ADDR}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", "X-Dibs-Local": secret },
    body: JSON.stringify({ jsonrpc: "2.0", id: ++rpcId, method: "tools/call", params }),
  })
  return toolResult(res, name)
}

// One file per wake, so two processes cannot collapse into one observation.
// Names identify arrivals; neither a PID nor a process-relative clock orders
// different recorder processes. Snapshot identities before each measured event.
function wakeFiles(): Set<string> {
  const dir = dirname(log)
  const base = basename(log) + "."
  return new Set(readdirSync(dir).filter(f => f.startsWith(base) && !f.endsWith(".fail")))
}
function wakes(seen: ReadonlySet<string> = new Set()): string[][] {
  return [...wakeFiles()]
    .filter(f => !seen.has(f))
    .map(f => JSON.parse(readFileSync(join(dirname(log), f), "utf8").trim()))
}
async function settle(ms = 1500) { await Bun.sleep(ms) }

// Arrival and settling are different observations. Counting after a fixed
// sleep let a late notify be counted as the following question's wake. No
// product latency is asserted here: a missing arrival still fails, boundedly.
async function awaitArrival(kind: "notify" | "question", seen: ReadonlySet<string> = new Set()) {
  const deadline = performance.now() + 5000
  while (performance.now() < deadline) {
    if (wakes(seen).some(wake => wake[4] === kind)) return
    await Bun.sleep(20)
  }
  throw new Error(`wake ${kind} did not arrive within 5s; ${JSON.stringify(wakes(seen))}`)
}

console.log("\nwake e2e")
console.log("─".repeat(60))

// ── the harness announces its thread, exactly as hooks.json does ──────────
// plugins/codex/hooks/hooks.json binds hook_poll to SessionStart with the
// thread id. This IS that call. The uuid is the only identifier `codex exec
// resume` accepts; nothing else in the system will ever produce it.
const THREAD = "019ffe52-0eaf-7f60-81cc-6ab1298d76ec"
await call("hook_poll", { session_id: THREAD, event: "SessionStart", cwd: project })

// ── the agent registers, and the bridge names it host-<ppid> ──────────────
const BRIDGE_ID = `host-${process.pid}`
const sleeper = await call("register", {
  name: "sleeper", description: "wake e2e", session_id: BRIDGE_ID,
  cwd: project, harness: "Codex", nonce: "e2e-wake-nonce-0123456789abcdef0123456789abcdef",
})
// The uuid must arrive as an ALIAS and not displace the primary id. That is
// what makes the {thread} assertion below non-trivial: if the two were the same
// value, a waker that substituted SessionID would pass this file while still
// being the bug it was written to catch.
check("the bridge's host-<ppid> stays the agent's primary session id",
  sleeper.session_id === BRIDGE_ID,
  `session_id = ${JSON.stringify(sleeper.session_id)}, want ${BRIDGE_ID}: if the ` +
  `announced uuid became the PRIMARY id, this test would no longer distinguish a ` +
  `waker that reads SessionID from one that resolves the thread`)

const asker = await call("register", {
  name: "asker", description: "wake e2e", session_id: "asker-session",
  nonce: "e2e-asker-nonce-0123456789abcdef0123456789abcdef",
})

// ── MAIL WAKES AN AGENT, an FYI included ──────────────────────────────────
// This asserted the opposite, on the reasoning that starting a process for a
// message nobody is waiting on is what makes an operator turn the feature off.
// The cost is real and it is the operator's to weigh: `[wake] policy =
// "urgent"` is where that choice lives now, and is tested in the engine. What
// it was not is a reason for the board to decide that some mail does not
// arrive. Measured on a live board before this changed: feedback sent as a
// notify to an idle agent reached it an hour later, through its human.
await Bun.sleep(1200)
await call("send", { token: asker.token, to: "sleeper", type: "notify", body: "fyi, no reply needed" })
await awaitArrival("notify")
await settle()
const fyi = wakes()
check("a notify wakes the agent", fyi.length === 1,
  `${fyi.length} wake(s); an agent that has stopped has no other way to hear about mail`)

// ── and a question does too, carrying the THREAD ──────────────────────────
const fyiFiles = wakeFiles()
await call("send", { token: asker.token, to: "sleeper", type: "question", body: "are you there?", deadline_s: 600 })
await awaitArrival("question", fyiFiles)
await settle()
const firstFiles = [...wakeFiles()].filter(f => !fyiFiles.has(f))
check("the recorder fixture sorts the later question before the earlier notify",
  fyiFiles.size === 1 && firstFiles.length === 1 && firstFiles[0] < [...fyiFiles][0],
  JSON.stringify({ before: [...fyiFiles], after: firstFiles }))
const first = wakes(fyiFiles)
check("a question starts the operator's command", first.length === 1,
  `${first.length} wake(s); the agent is not running and nothing else can reach it`)
if (first.length === 1) {
  const [thread, message, agent, from, type] = first[0]
  check("{thread} is the harness thread, not the bridge's host-<ppid>",
    thread === THREAD,
    `got ${JSON.stringify(thread)}; a resume against ${BRIDGE_ID} names no thread and fails silently`)
  check("{agent} and {from} name the two ends", agent === "sleeper" && from === "asker",
    JSON.stringify([agent, from]))
  check("{type} is the message type", type === "question", JSON.stringify(type))
  // It says WHAT ARRIVED, and names nobody. The fixed sentence "Dibs: check
  // the board." is retired: it was an imperative that carried no fact, and
  // the operator asked three times what it was for. A participant name is
  // already its own argv element and must not be pasted into this one.
  check("{message} says what arrived", /^Dibs: a new question is waiting\.\nPending: 1 unread message \(#\d+\), 1 unanswered question \(#\d+\)\.$/.test(message ?? ""),
    `got ${JSON.stringify(message)}`)
  check("and {message} names no participant, which belongs in its own element",
    !/sleeper|asker/.test(message ?? ""), JSON.stringify(message))
}

// ── a burst does not scale into processes ────────────────────────────────
// Six questions arriving together are one reason to start a process, not six.
// Without this an agent that has fallen behind is woken once per unread.
//
// SIX, not three, so the count distinguishes coalescing from arithmetic: three
// would be indistinguishable from "one per message" the moment a re-ask is also
// legitimate, and six is not.
//
// The arrival batch coalesces simultaneous mail, while `running` prevents
// parallel commands for one agent. This whole-path property does not isolate
// those mechanisms; their individual guards live in internal/engine.
//
// One or two, and the second is deliberate. Mail that arrives while a wake is
// running is re-asked when that wake EXITS, because the command reads its inbox
// near the start of a turn bounded at two hours and anything arriving after
// that read would otherwise sit until an unrelated event. This recorder never
// reads anything, so the mail is still blocking at the exit and the board
// correctly tries once more; a real agent answers, hasBlockingMail goes false,
// and nothing fires. It happens at most once here because no new mail arrives
// during the second command.
await Bun.sleep(1200)
const before = wakeFiles()
await Promise.all([1, 2, 3, 4, 5, 6].map(n =>
  call("send", { token: asker.token, to: "sleeper", type: "question", body: `burst ${n}`, deadline_s: 600 })))
// Wait for the burst's first wake, then settle for a possible re-ask. A fixed
// sleep alone counted 0 under a loaded whole gate, the latency #570 removed
// from the arrivals above. The bound still fails a burst that never wakes.
const arrivalDeadline = performance.now() + 5000
while (wakes(before).length === 0 && performance.now() < arrivalDeadline) await Bun.sleep(20)
await settle()
const burst = wakes(before).length
check("a burst of six is one wake, and at most one re-ask", burst >= 1 && burst <= 2,
  `${burst} wakes for a burst of six: one per message is the failure this ` +
  `catches, and more than two means the exit re-check is looping rather than ` +
  `asking once`)

// ── a FAILED wake does not consume the agent's one attempt ────────────────
// A failed command must not consume delivery: it woke nobody, while `send`
// still reported the mailbox written. A later event must be able to try again.
//
// ITS OWN BOARD. Failure has its own bounded retry accounting; successful
// arrivals have no cooldown. The second real command below must follow the
// deliberately failed one, rather than borrowing activity from another case.
await failedWakeDoesNotConsumeTheAttempt()

async function failedWakeDoesNotConsumeTheAttempt() {
  const failuresBefore = failures
  let completed = false
  const d = mkdtempSync(join(tmpdir(), "dibs-wake-fail-"))
  const daemonErr = join(d, "dibd.err")
  const proj = join(d, "project")
  mkdirSync(proj)
  const rec = join(d, "recorder.ts")
  const lg = join(d, "wakes.jsonl")
  // One file per wake, like the recorder above and for the same reason: a
  // shared file is a read-modify-write, and two processes clobbering each other
  // look exactly like one process.
  await Bun.write(rec, `
const line = JSON.stringify(Bun.argv.slice(3)) + "\\n"
await Bun.write(Bun.argv[2] + "." + process.pid + "." + Bun.nanoseconds(), line)
if (await Bun.file(Bun.argv[2] + ".fail").exists()) process.exit(3)
`)
  await Bun.write(join(d, "dibs.toml"), `
[wake.exec.codex]
argv = ["${process.execPath}", "${rec}", "${lg}", "{thread}"]
`)
  const port = String(await freeLoopbackPort())
  const a = `127.0.0.1:${port}`
  const dae = Bun.spawn({
    cmd: [dibd, "-dir", d, "-addr", a],
    env: fixtureDaemonEnv(d, { ...process.env, DIBS_ALLOW_PARALLEL: "1", DIBS_LOG_DEBUG: "1" }),
    stdout: "ignore", stderr: Bun.file(daemonErr),
  })
  try {
    let sec = ""
    try {
      sec = await daemonReady(d, `http://${a}`, { proc: dae, label: "second-wake" })
    } catch (err) {
      check("a failed wake does not consume the attempt", false,
        `the second daemon never came up, so this measured nothing: ${(err as Error).message}`)
      return
    }
    const c = async (name: string, args: Record<string, unknown>) => {
      const r = await fetch(`http://${a}/mcp`, {
        method: "POST",
        headers: { "content-type": "application/json", "X-Dibs-Local": sec },
        body: JSON.stringify({ jsonrpc: "2.0", id: ++rpcId, method: "tools/call", params: { name, arguments: args } }),
      })
      return toolResult(r, name)
    }
    // One file per wake, matching the recorder: counting lines in a shared
    // file cannot distinguish one process from three that clobbered each other.
    const count = () => readdirSync(d)
      .filter(f => f.startsWith(basename(lg) + ".") && !f.endsWith(".fail")).length

    await c("hook_poll", { session_id: THREAD, event: "SessionStart", cwd: proj })
    await c("register", {
      name: "sleeper", description: "wake e2e", session_id: `host-${process.pid}`,
      cwd: proj, harness: "Codex", nonce: "e2e-fail-nonce-0123456789abcdef0123456789abcd",
    })
    const from = await c("register", {
      name: "asker", description: "wake e2e", session_id: "asker-session",
      nonce: "e2e-failasker-nonce-0123456789abcdef01234567",
    })
    // Establish an idle turn before exercising the command failure.
    await c("hook_poll", { session_id: THREAD, event: "Stop", cwd: proj })

    await Bun.write(lg + ".fail", "x")
    await c("send", { token: from.token, to: "sleeper", type: "question", body: "will fail", deadline_s: 600 })
    await settle(2500)
    if (count() !== 1) {
      check("a failed wake does not consume the attempt", false,
        `the failing command ran ${count()} times, not once, so nothing below ` +
        "says anything about what happens when one fails")
      return
    }

    await Bun.file(lg + ".fail").unlink()
    await c("hook_poll", { session_id: THREAD, event: "Stop", cwd: proj })
    await c("send", { token: from.token, to: "sleeper", type: "question", body: "after the failure", deadline_s: 600 })
    await settle(2500)
    check("a failed wake does not consume the attempt", count() > 1,
      "no second wake after the failure. The failed command woke nobody, " +
      "and the later event did not get another attempt, while send reported success")
    completed = true
  } finally {
    try { dae.kill() } catch {}
    await dae.exited
    finishFixture(d, daemonErr, completed && failures === failuresBefore, "failed-wake")
  }
}

// ── mail arriving DURING a long turn reaches the agent ───────────────────
// The ordering the wake path has been rewritten four times for, and the one
// nothing here has ever run: every recorder above exits at once, so the whole
// question of what happens during a two-hour turn was answered only by unit
// tests that call the pieces in the order they expect.
//
// The three defects those unit tests missed were all in that gap. Mail arriving
// after the woken agent read its inbox was discarded, because reading the inbox
// is a call to Dibs and made the agent look busy. Then it was recorded and the
// re-check still could not get past the same test. Then the two facts the exit
// produces were published separately and a message landing between them saw
// neither.
//
// So: a recorder that CHECKS IN, like a real woken agent, and then keeps
// running. Mail arrives while it is alive. It exits. Nothing else happens.
await mailDuringALongTurnIsNotLost()
await mailDuringALongTurnIsNotLost(1500)

async function mailDuringALongTurnIsNotLost(postMarkerDelay = 0) {
  const failuresBefore = failures
  let completed = false
  const name = "mail during a long turn reaches the agent after it ends" +
    (postMarkerDelay ? " (slow process exit)" : "")
  const d = mkdtempSync(join(tmpdir(), "dibs-wake-slow-"))
  const daemonErr = join(d, "dibd.err")
  const proj = join(d, "project")
  mkdirSync(proj)
  const rec = join(d, "recorder.ts")
  const lg = join(d, "wakes.jsonl")
  const tokenFile = join(d, "sleeper.token")
  const readyFile = join(d, "ready")
  const endedFile = join(d, "ended")
  const port = String(await freeLoopbackPort())
  const a = `127.0.0.1:${port}`

  // Records the wake, then behaves like the agent it stands in for: calls
  // check_in, which is what makes it "recently in touch", and stays alive.
  await Bun.write(rec, `
await Bun.write(Bun.argv[2] + "." + process.pid + "." + Bun.nanoseconds(), "woken")
const tok = (await Bun.file(Bun.argv[3]).text()).trim()
const sec = (await Bun.file(Bun.argv[4]).text()).trim()
// A real agent coordinates THROUGHOUT its turn, not only at the start. The
// second one, just before exiting, is what makes the agent "recently in touch"
// at the moment the command ends: without it the recency simply lapses while
// the process sleeps, and the exit's turn-end record is never load-bearing.
// It is a heartbeat, which returns no mail: a last check_in would show the
// agent the second question, and mail it has seen rightly wakes nobody.
const touch = async (tool) => {
  const response = await fetch("http://${a}/mcp", {
    method: "POST",
    headers: { "content-type": "application/json", "X-Dibs-Local": sec },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call",
      params: { name: tool, arguments: { token: tok } } }),
  })
  const reply = await response.json()
  const result = JSON.parse(reply.result?.content?.[0]?.text ?? "null")
  if (!response.ok || reply.error || !result?.ok || result.error) {
    throw new Error("setup: recorder " + tool + " did not succeed: " + JSON.stringify(reply))
  }
}
await touch("check_in")
await Bun.write("${readyFile}", "ready")
await Bun.sleep(3000)
await touch("heartbeat")
await Bun.write("${endedFile}", "ended")
// A live handle can outlast this marker; keep that ordering permanent.
await Bun.sleep(${postMarkerDelay})
`)
  await Bun.write(join(d, "dibs.toml"), `
[wake.exec.codex]
argv = ["${process.execPath}", "${rec}", "${lg}", "${tokenFile}", "${join(d, "local.secret")}"]
`)
  const dae = Bun.spawn({
    cmd: [dibd, "-dir", d, "-addr", a],
    env: fixtureDaemonEnv(d, { ...process.env, DIBS_ALLOW_PARALLEL: "1", DIBS_LOG_DEBUG: "1" }),
    stdout: "ignore", stderr: Bun.file(daemonErr),
  })
  try {
    // The LISTENER, not local.secret: the daemon writes the secret before it
    // listens, and under a loaded machine the gap between the two is long
    // enough that this suite read the secret, dialled, and was refused. The
    // other two daemons here already wait this way (see ready.ts).
    let sec = ""
    try {
      sec = await daemonReady(d, `http://${a}`, { proc: dae, label: "third-wake" })
    } catch (err) {
      check(name, false, `the third daemon never came up: ${(err as Error).message}`)
      return
    }
    const c = async (tool: string, args: Record<string, unknown>) => {
      const r = await fetch(`http://${a}/mcp`, {
        method: "POST",
        headers: { "content-type": "application/json", "X-Dibs-Local": sec },
        body: JSON.stringify({ jsonrpc: "2.0", id: ++rpcId, method: "tools/call", params: { name: tool, arguments: args } }),
      })
      return toolResult(r, tool)
    }
    const count = () => readdirSync(d).filter(f => f.startsWith(basename(lg) + ".")).length

    await c("hook_poll", { session_id: THREAD, event: "SessionStart", cwd: proj })
    const sleeper = await c("register", {
      name: "sleeper", description: "wake e2e", session_id: `host-${process.pid}`,
      cwd: proj, harness: "Codex", nonce: "e2e-slow-nonce-0123456789abcdef0123456789ab",
    })
    await Bun.write(tokenFile, sleeper.token)
    const from = await c("register", {
      name: "asker", description: "wake e2e", session_id: "asker-slow",
      cwd: proj, nonce: "e2e-slow-asker-0123456789abcdef0123456789ab",
    })
    // Its turn is over: this is an agent that has stopped.
    await c("hook_poll", { session_id: THREAD, event: "Stop", cwd: proj })

    await c("send", { token: from.token, to: "sleeper", type: "question", body: "first", deadline_s: 600 })
    // File creation precedes check_in. Wait for the recorder's successful
    // check_in, not a guessed process-start delay, before sending mid-turn mail.
    // This bounds setup only; the post-exit delivery bound below is unchanged.
    for (let until = Date.now() + 5000; !existsSync(readyFile) && Date.now() < until;) await Bun.sleep(20)
    if (!existsSync(readyFile)) {
      check(name, false, `setup: first recorder did not complete check_in within 5s (${count()} command files)`)
      return
    }
    if (count() !== 1) {
      check(name, false, `the first question started ${count()} command(s), not one, ` +
        "so there is no running turn for the second to arrive during")
      return
    }
    const firstFile = readdirSync(d).find(f => f.startsWith(basename(lg) + "."))!
    const firstPID = Number(firstFile.slice((basename(lg) + ".").length).split(".")[0])
    if (!Number.isInteger(firstPID) || firstPID <= 0) {
      check(name, false, "setup: the first recorder did not identify its process")
      return
    }

    // The command is alive and has checked in. This is the moment that has
    // never been exercised: the agent looks busy, and it is about to stop.
    await c("send", { token: from.token, to: "sleeper", type: "question", body: "during the turn", deadline_s: 600 })
    await settle(1000)
    if (count() !== 1) {
      check(name, false, "a second command started beside the first, which is two " +
        "activations of one thread: the coalescing the running check exists for")
      return
    }

    // The marker precedes process exit. Observe the PID too: an undrained
    // response or other live handle can keep Bun running after the marker,
    // and coalescing correctly prevents a second command during that time.
    // The delivery bound starts only when the original process is gone.
    for (let until = Date.now() + 8000; !existsSync(endedFile);) {
      if (Date.now() > until) {
        check(name, false, "setup: the first command never finished its final heartbeat")
        return
      }
      await Bun.sleep(20)
    }
    for (let until = Date.now() + 8000;;) {
      try { process.kill(firstPID, 0) }
      catch (err) {
        if ((err as NodeJS.ErrnoException).code === "ESRCH") break
        throw err
      }
      if (Date.now() > until) {
        check(name, false, "setup: the first recorder is still alive after its ended marker")
        return
      }
      await Bun.sleep(20)
    }
    // A WINDOW, not a sleep, and wider than the old 1s for a measured reason:
    // the time counted here includes starting the second recorder, a fresh
    // `bun` that has to write its file. Measured 2026-10-15 with the machine
    // at load average 275: the second wake arrived every time, 576ms to
    // 1596ms after the first process was gone, and a 1s sleep failed one run
    // in three. Waiting longer cannot make this pass falsely, because nothing
    // else in this fixture can start a command: Dibs runs no timers, so
    // without the exit re-check the question waits for an event that never
    // comes, and the window just runs out.
    for (let until = Date.now() + 5000; count() <= 1 && Date.now() < until;) await Bun.sleep(50)
    check(name, count() > 1,
      "the question that arrived during the turn woke nobody after it ended. " +
      "The agent read its inbox before that message existed, so it never saw it, " +
      "and send reported it delivered: this is the case the exit re-check exists " +
      "for and the one no recorder here could reach")
    completed = true
  } finally {
    try { dae.kill() } catch {}
    await dae.exited
    finishFixture(d, daemonErr, completed && failures === failuresBefore, name)
  }
}

// ── an agent with no resumable identifier is left alone ───────────────────
// Its only name is the bridge's host-<ppid>. There is nothing to resume, so
// running the command would start a process that fails: silently, on the
// operator's machine, for every message.
await call("register", {
  name: "nothread", description: "wake e2e", session_id: `host-${process.pid + 1}`,
  harness: "Codex", nonce: "e2e-nothread-nonce-0123456789abcdef0123456789ab",
})
await Bun.sleep(1200)
const beforeNoThread = wakeFiles()
await call("send", { token: asker.token, to: "nothread", type: "question", body: "anyone?", deadline_s: 600 })
await settle()
check("an agent with no thread id is not woken", wakes(beforeNoThread).length === 0,
  "the command would have been handed host-<ppid>, which resolves to no thread")

// ── DELIVERY REACHES THE AGENT THAT OWNS THE MAILBOX ─────────────────────
// The property Dibs exists for, asserted end to end against a real daemon,
// because everything above tests the WAKE COMMAND and none of it tests who the
// notification is actually about.
//
// This is the failure that made Dibs' own messaging worse than the harness's
// native channel on this project's board: an agent registered under one session
// id while its lifecycle hooks quoted another, so hook_poll resolved it to
// nobody, or worse to a DIFFERENT agent, and its mail surfaced in that agent's
// context instead. Three agents spent a night on it. Nothing here would have
// caught it, because no check asked "does the digest name the right agent".
//
// Both harness shapes are covered. Codex is the block far above: the thread
// uuid arrives as an alias and the wake command resolves it. This is the Claude
// Code shape, where the hooks quote the harness SESSION id and the agent must
// be reachable by exactly that.
const CC_SESSION = "7c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"
const cc = await call("register", {
  name: "cc-agent", description: "wake e2e", session_id: CC_SESSION,
  cwd: project, harness: "Claude Code",
  nonce: "e2e-cc-nonce-0123456789abcdef0123456789abcdef01",
})
check("an agent registers under the session id its hooks will quote",
  cc.session_id === CC_SESSION,
  `session_id = ${JSON.stringify(cc.session_id)}, want ${CC_SESSION}`)

// Nothing waiting yet: the digest must not invent news.
const quiet = await call("hook_poll", { session_id: CC_SESSION, event: "Stop", cwd: project })
const quietText = JSON.stringify(quiet ?? {})
check("a hook for an agent with no mail announces none",
  !/(?:unread message|mail item)\(s\)/.test(quietText),
  `got ${quietText.slice(0, 200)}`)

await call("send", { token: asker.token, to: "cc-agent", type: "question",
  body: "does delivery reach the right mailbox?", deadline_s: 600 })
await settle()

const mine = JSON.stringify(await call("hook_poll",
  { session_id: CC_SESSION, event: "Stop", cwd: project }) ?? {})
check("the hook names the agent that owns the mailbox",
  /cc-agent/.test(mine) && /1 (?:unread message|mail item)\(s\)/.test(mine)
    && mine.includes("does delivery reach the right mailbox?"),
  `the digest for ${CC_SESSION} does not announce cc-agent's mail: ${mine.slice(0, 300)}`)
check("and it names who the message is from",
  /asker/.test(mine),
  `the digest does not say who is waiting: ${mine.slice(0, 300)}`)

// THE HALF THAT ACTUALLY BROKE. Another agent's hook must not carry this
// mailbox. On the live board a swept row freed a session id, the next agent in
// that directory inherited it, and one agent's unread list was rendered into
// another's context for hours.
const theirs = JSON.stringify(await call("hook_poll",
  { session_id: THREAD, event: "Stop", cwd: project }) ?? {})
check("another agent's hook names ITS OWN agent, not this mailbox",
  /sleeper/.test(theirs) && !/cc-agent/.test(theirs),
  `the digest for sleeper's session should name sleeper and never cc-agent: ` +
  `${theirs.slice(0, 300)}. Anything else is one agent's mail announced into ` +
  `another agent's context`)

// And an id nobody holds resolves to nobody, rather than to whoever is nearest.
const stranger = JSON.stringify(await call("hook_poll",
  { session_id: "5d9e1c77-0000-4000-8000-000000000000", event: "Stop", cwd: project }) ?? {})
// Asserted on ATTRIBUTION in either shape it can take, not on any particular
// NAME. Three versions of this check were decorative before this one. The first
// asked only that cc-agent was absent, which a resolver handing the stranger a
// different neighbour passes. The second asked for "for your agent", which
// misses the {"agent": ...,"queued": ...} shape the same endpoint returns when
// it declines to extend a turn. Both were verified by mutating hook resolution
// to answer every session with whichever agent had mail: the suite reported all
// checks passing while every hook carried the wrong mailbox.
check("an unheld session id resolves to nobody, not to a neighbour",
  !/for your agent/.test(stranger) && !/"agent":"/.test(stranger),
  `an unknown session was attributed to an agent: ${stranger.slice(0, 300)}. ` +
  `The directory fallback must not hand a stranger somebody else's mailbox`)

// ── THE CALLER'S OWN SESSION BEATS THE DIRECTORY GUESS ───────────────────
// When no alias arrives, the engine INFERS a session by directory: it takes an
// id announced from this cwd recently and assumes the agent registering now is
// that session. It skips ids an agent already holds, which is not the same as
// ids still in USE. So a swept row frees a LIVE session's id and the next agent
// registering in that directory inherits it, along with its wake stream. That
// happened on this project's own board and took three agents a night to find.
//
// The stdio bridge already sends the session it runs inside on every call, so
// there is nothing to infer for anything behind it. This proves the ordering:
// an id that arrives with the call wins, and the guess is only for callers that
// send none.
const GHOST = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"   // announced, then abandoned
const OWN = "1f2e3d4c-5b6a-4978-8695-a4b3c2d1e0f9"      // this caller's real one

// A session announces from the project directory and its agent never registers,
// which is exactly the state a sweep leaves behind.
await call("hook_poll", { session_id: GHOST, event: "SessionStart", cwd: project })
await Bun.sleep(300)

const claimed = await call("register", {
  name: "own-session", description: "wake e2e", cwd: project, harness: "Claude Code",
  nonce: "e2e-own-nonce-0123456789abcdef0123456789abcdef",
}, { "com.dibs/session": OWN })

// ASSERTED ON WHAT A HOOK RESOLVES TO, not on the register result. Two earlier
// versions of this check were wrong about where to look. The first asked only
// that the stranger's id was absent from the result, which binding NOTHING also
// satisfies, so it passed against the unfixed commit. The second asked the
// result to echo the caller's id, and the result echoes the PRIMARY session id
// while this binds an alias, so it failed against the fix. The behaviour that
// matters is not in that field at all: it is which agent a hook reaches.
const ghostHook = JSON.stringify(await call("hook_poll",
  { session_id: GHOST, event: "Stop", cwd: project }) ?? {})
// A REGRESSION GUARD, not a reproduction, and worth labelling as such. Against
// the commit before this fix it also passes, because there the agent bound
// nothing at all rather than binding the stranger. It earns its place by
// failing if preferring the caller's id is ever removed in a way that lets the
// directory guess capture a live session; it does not by itself demonstrate the
// original defect. The check below is the one that fails without the fix.
check("registering does not capture a stranger's announced session",
  !/own-session/.test(ghostHook),
  `a hook quoting ${GHOST}, announced by a DIFFERENT session in this directory, ` +
  `resolves to own-session: ${ghostHook.slice(0, 300)}. That agent has taken ` +
  `over somebody else's wake stream without asking for it`)

// And its own id must actually reach it, or the wake path is no better off.
await call("send", { token: asker.token, to: "own-session", type: "question",
  body: "does the caller's own id resolve?", deadline_s: 600 })
await settle()
const own = JSON.stringify(await call("hook_poll",
  { session_id: OWN, event: "Stop", cwd: project }) ?? {})
check("and a hook quoting that id reaches it",
  /own-session/.test(own) && /1 (?:unread message|mail item)\(s\)/.test(own)
    && own.includes("does the caller's own id resolve?"),
  `a hook for ${OWN} did not reach own-session: ${own.slice(0, 300)}`)

// ── A WAKE OVER THE HARNESS SOCKET, WITH NO COMMAND CONFIGURED ───────────
// The route that removes the operator from the loop. dibs.toml above declares a
// command for `codex` and nothing else, so an agent on another harness has no
// command at all: before this existed it simply could not be woken, which is
// the state most agents on a real machine are in.
//
// Everything here is the real thing: a real daemon, a real unix socket, a real
// message through send. What is synthetic is only the session fixture, and its
// pid is this process's own so the liveness guard is genuinely satisfied.
const socketAgent = await call("register", {
  name: "socket-sleeper", description: "wake e2e", cwd: project,
  harness: "Claude Code", session_id: PEER_SESSION,
  nonce: "e2e-socket-nonce-0123456789abcdef0123456789abcd",
})
check("an agent on a harness with no configured command still registers",
  socketAgent.session_id === PEER_SESSION,
  `session_id = ${JSON.stringify(socketAgent.session_id)}`)

// This is an idle-wake probe, so establish idle through the actual lifecycle
// hook. Registration alone leaves lifecycle unknown and correctly retains its
// bounded startup grace; sleeping for 1.2s is no evidence of a finished turn.
const socketIdle = await call("hook_poll",
  { session_id: PEER_SESSION, event: "Stop", cwd: project })
check("the socket fixture's Stop resolves to its own agent",
  socketIdle.agent === "socket-sleeper",
  `the idle hook resolved to ${JSON.stringify(socketIdle)}`)

const beforeSocket = wakeFiles()
await Bun.sleep(1200)
await call("send", { token: asker.token, to: "socket-sleeper", type: "question",
  body: "can you be reached without a wake command?", deadline_s: 600 })

const heard = await Promise.race([
  peerHeard,
  new Promise<string>((r) => setTimeout(() => r(""), 8000)),
])

// REACHES THE SOCKET, which is not the same as reaching the agent, and the
// name used to say the second thing. The receiver here is this test, and it
// accepts whatever it is given; a real Claude Code session applies a
// crossSessionInbound policy and HOLDS a peer message when it is running in
// bypassPermissions mode, sending no receipt either way. So these checks prove
// Dibs writes a correct, authenticated frame to the right socket, and cannot
// prove delivery. See WAKE-MECHANISMS.md §5b, which was corrected after a
// notice was delivered to an idle live session and its transcript never grew.
check("a question reaches the agent's own harness socket",
  heard !== "",
  "nothing arrived on the session socket within 8s. An agent whose harness has " +
  "no [wake.exec] entry is unreachable again, which is the defect this route exists to remove")

if (heard !== "") {
  const lines = heard.split("\n").filter(Boolean)
  let auth: any = {}, msg: any = {}
  try { auth = JSON.parse(lines[0]) } catch {}
  try { msg = JSON.parse(lines[1] ?? "{}") } catch {}
  check("the connection authenticates before it speaks",
    auth.type === "auth" && auth.token === "d".repeat(32),
    `first line was ${JSON.stringify(lines[0])}; the harness refuses a connection ` +
    `whose first line is not the auth line`)
  // NAMES THE SENDER AND THE CALL THAT CLOSES IT, rather than telling the
  // agent to go and look. It used to assert /board/i, which passed on "Dibs:
  // check the board." and went on passing when the mail was stapled
  // underneath that sentence: an imperative in front of the thing it was
  // imperative about. What an agent needs is who it is from, whether anybody
  // is waiting, and which one call ends it.
  const body = msg.message?.content ?? ""
  check("and the notice names the sender and the call that closes it",
    msg.type === "user" && /from "asker"/.test(body) && /respond\(\d+\)/.test(body),
    `second line was ${JSON.stringify(lines[1])}`)
  check("and it does not tell the agent to go and look at what it was handed",
    !/check the board/.test(body),
    `the wake still says "check the board" with the board's contents under it: ` +
    JSON.stringify(lines[1]))
  // THE SOCKET CARRIES THE MAIL, AND THE COMMAND CARRIES A SENTENCE.
  //
  // This asserted the opposite, on the principle that a wake says mail EXISTS
  // and the agent then reads it with its own token. The principle was hiding
  // the difference between the two routes. A command's notice goes in ARGV,
  // which every process reads out of `ps`, so that one keeps the fixed
  // sentence; this socket is 0600 in a 0700 directory and the frame above
  // authenticates with the session's own peer token, which is better
  // authenticated than the hook path that already quotes mail. Content-free
  // only where the channel cannot keep a secret.
  //
  // Without this the socket became the route for a listening agent and went
  // on saying only "check the board", so a woken agent spent check_in,
  // read_mail and ack finding out what had arrived. The operator sent a
  // screenshot of that twice.
  check("and the socket wake carries the mail itself",
    /reached without a wake command/.test(heard),
    "the message text did not reach the socket, so the agent is woken to be " +
    "told only that something arrived and must spend three calls finding out what")
}

check("and no process was spawned for it",
  wakes(beforeSocket).length === 0,
  `${wakes(beforeSocket).length} command(s) ran for an agent whose harness has ` +
  `none configured: the socket route must not also spend a process`)

console.log("─".repeat(60))
console.log(failures === 0 ? `\x1b[32m${checks} checks passed\x1b[0m` : `\x1b[31m${failures} of ${checks} failed\x1b[0m`)
process.exit(failures === 0 ? 0 : 1)
