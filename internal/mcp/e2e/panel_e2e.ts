// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

/**
 * End-to-end test for the MCP Apps board panel. Bun, Playwright, real Chrome.
 *
 * The whole stack is real except nothing:
 *
 *   panel (fetched over MCP with resources/read: the artifact that ships)
 *     ↕ postMessage, across a real iframe boundary
 *   AppBridge + PostMessageTransport   (the real @modelcontextprotocol/ext-apps
 *                                       SDK that shipping hosts embed)
 *     ↕ HTTP
 *   dibd                             (a real daemon on a scratch data dir)
 *
 * Using the real AppBridge is the point. A rejected handshake is SILENT: the
 * SDK validates every frame with zod and validates ui/initialize against
 * McpUiInitializeRequestSchema, and a panel sending the wrong shape simply
 * never comes up, with no error anywhere. Dibs shipped exactly that bug once
 * (clientInfo/capabilities where the spec wants appInfo/appCapabilities) and it
 * cost days to find by eye. Here it fails on the first assertion.
 *
 * A real browser rather than a DOM shim matters for the same reason: the first
 * version of this ran on jsdom, which has no layout, so the size assertion had
 * to fake getBoundingClientRect and was therefore vacuous, and a zero-height
 * iframe is one of the bugs this panel actually shipped. Chrome measures.
 *
 * Run: task test:panel
 */
import { chromium, type Browser } from "playwright"
// node:fs and node:os only for mkdtemp/rm/tmpdir, which Bun has no native
// equivalent for; everything else below uses Bun's own APIs. These specifiers
// are the cross-runtime standard and Bun implements them natively: they do not
// pull in Node.
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { checkBlobContent } from "./blob_content.ts"
import { checkCompactBoard } from "./compact_board.ts"

const HERE = import.meta.dir
const DAEMON = `127.0.0.1:${process.env.PORT ?? 4931}`
const SERVE = Number(process.env.SERVE_PORT ?? 4941)

let failures = 0
let checks = 0
function check(name: string, cond: boolean, detail = "") {
  checks++
  if (cond) console.log(`  \x1b[32m✓\x1b[0m ${name}`)
  else { failures++; console.log(`  \x1b[31m✗\x1b[0m ${name}${detail ? ". " + detail : ""}`) }
}

// Bun can report a rejected route callback and still exit 0. Count harness
// rejections as browser-stage failures while preserving the original diagnostic.
process.on("unhandledRejection", (reason) => {
  check("no unhandled promise rejection in the browser harness", false, String(reason))
  console.error(reason)
})

async function checkChromiumPanelFallback(browser: Browser, result: unknown, milestone: number) {
  const page = await browser.newPage({
    viewport: { width: 1000, height: 900 },
    userAgent: `Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko) Chrome/${milestone}.0.0.0 Safari/537.36`,
    reducedMotion: "no-preference",
  })
  try {
    const errors: string[] = []
    page.on("pageerror", (error) => errors.push(String(error)))
    await page.goto(`http://127.0.0.1:${SERVE}/`, { waitUntil: "load" })
    await page.waitForFunction("window.__probe?.initialized === true")
    await page.evaluate((board) => {
      const host = window as any
      const doc = host.__panelDoc()
      if (typeof doc.startViewTransition !== "function") {
        throw new Error("setup: Chromium must provide the native transition API")
      }
      host.__snapshotAttempts = 0
      doc.startViewTransition = () => {
        host.__snapshotAttempts++
        throw new Error("test intercepted a document snapshot")
      }
      host.__deliver(board)
    }, result)
    const panel = page.frameLocator("#panel")
    const activity = panel.locator('.views button[data-view="activity"]')
    await activity.click()
    await panel.locator("#pane-activity .event").first().waitFor({ timeout: 8000 })
    check(`Chromium ${milestone} panel shows Activity after a board delivery`, await activity.getAttribute("aria-selected") === "true")
    const board = panel.locator('.views button[data-view="board"]')
    await board.click()
    await panel.locator("#pane-board .entry").first().waitFor({ timeout: 8000 })
    check(`Chromium ${milestone} panel tabs update without taking a document snapshot`,
      await board.getAttribute("aria-selected") === "true" &&
      (await page.evaluate("window.__snapshotAttempts")) === 0)
    check(`Chromium ${milestone} panel fallback has no page errors`, errors.length === 0, errors.join(" | "))
  } finally {
    await page.close()
  }
}

function livePipSnapshot() {
  // Playwright's locator resolves a handle before a separate evaluate call.
  // The panel may redraw in between. Query and measure the current node in
  // this one browser turn; do not measure the handle that got us here.
  const el = document.querySelector(".entry.active .pip")
  if (!el) throw new Error("no active pip in the current panel")
  const row = el.closest(".entry")
  const style = getComputedStyle(el)
  return {
    connected: el.isConnected, row: row?.className,
    color: style.backgroundColor, live: style.getPropertyValue("--live"),
  }
}

const dir = mkdtempSync(join(tmpdir(), "agents-e2e-"))
const dibd = process.env.DIBD ?? `${process.env.HOME}/.local/bin/dibd`
const daemon = Bun.spawn({
  cmd: [dibd, "-dir", dir, "-addr", DAEMON],
  stdout: "ignore", stderr: "ignore",
})

let browser: Browser | undefined
let server: ReturnType<typeof Bun.serve> | undefined
function cleanup() {
  try { browser?.close() } catch {}
  try { server?.stop(true) } catch {}
  daemon.kill()
  try { rmSync(dir, { recursive: true, force: true }) } catch {}
}
process.on("exit", cleanup)

let rpcId = 0
let secret = ""
async function rpc(method: string, params: unknown): Promise<any> {
  const res = await fetch(`http://${DAEMON}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", "X-Dibs-Local": secret },
    body: JSON.stringify({ jsonrpc: "2.0", id: ++rpcId, method, params }),
  })
  const body = (await res.json()) as any
  if (body.error) throw new Error(method + ": " + JSON.stringify(body.error))
  return body.result
}
const tool = (name: string, args: unknown) => rpc("tools/call", { name, arguments: args })
const textOf = (r: any) => JSON.parse(r.content[0].text)

try {
  for (let i = 0; ; i++) {
    try { await fetch(`http://${DAEMON}/`); break } catch {
      if (i > 60) throw new Error("daemon never came up")
      await Bun.sleep(200)
    }
  }
  secret = (await Bun.file(join(dir, "local.secret")).text()).trim()

  // ── seed a board worth rendering ─────────────────────────────────────────
  const me = textOf(await tool("register", {
    name: "reviewer", description: "reviewing the panel", session_id: "e2e-1" }))
  await tool("check_in", { token: me.token })
  await tool("declare", { token: me.token, text: "running the panel e2e",
    refs: ["board_app.html"], dirs: ["internal/mcp"] })
  const peer = textOf(await tool("register", {
    name: "peer", description: "sends mail", session_id: "e2e-2" }))
  await tool("check_in", { token: peer.token })

  const mail: Record<string, any> = {}
  for (const [key, type, body] of [
    ["q", "question", "Does the panel render this?"],
    ["r", "request", "Approve the redesign?"],
    ["n", "notify", "For your information."],
  ] as const) {
    mail[key] = textOf(await tool("send", { token: peer.token, to: me.agent_id,
      type, body, op_id: "e2e-" + key, deadline_s: 600,
      ...(key === "n" ? { priority: "high" } : {}) }))
  }

  // A space the reading agent is a member of, so the panel can mark it as
  // the viewer's own: the one thing this surface knows that the operator
  // board deliberately does not.
  await tool("open_space", { token: me.token, space: "panel-work", topic: "rendering the panel" })
  await tool("join_space", { token: peer.token, space: "panel-work", score: 0.64, threshold: 0.33,
    scorer_id: "lexical+cochange", evidence: ["internal/mcp/board_app.html"], auto: true })

  // ── the template, fetched the way a host fetches it ──────────────────────
  // The panel URI carries the template's content hash so a changed panel cannot
  // be served from a host's cache. Read it from the tool result rather than
  // pinning the literal: a test that hardcodes the version would have to be
  // edited on every panel change, which is the opposite of what it is for.
  const panelURI: string = (await tool("board", { token: me.token }))
    ?._meta?.ui?.resourceUri
  const read = await rpc("resources/read", { uri: panelURI })
  const html: string = read.contents[0].text
  check("resources/read returns the template", html.length > 5000, `${html.length} bytes`)
  check("declares the MCP Apps mime type",
    read.contents[0].mimeType === "text/html;profile=mcp-app")
  check("no external origin in the template", !html.includes("https://fonts."))
  check("fonts are inlined", html.includes("data:font/ttf;base64,"))

  const boardResult = await tool("board", { token: me.token })
  check("board attaches the UI resource",
    typeof boardResult?._meta?.ui?.resourceUri === "string" &&
      /^ui:\/\/dibs\/board\/[0-9a-f]{12}$/.test(boardResult._meta.ui.resourceUri),
    boardResult?._meta?.ui?.resourceUri ?? "(none)")
  // Cache-busting is only real if the version tracks the bytes AND the panel
  // says which build it is: a host serving a cached panel is otherwise
  // indistinguishable from a server that never shipped the fix.
  check("the panel prints the build the URI names",
    html.includes("panel " + panelURI.split("/").pop()),
    panelURI)
  check("board sends a private panel payload",
    !!boardResult?._meta?.["com.dibs/panel"])
  // structuredContent is model-facing, so the board must not be in it. What may
  // be is the panel's bootstrap: the view, the agent id, and the caller's own
  // token, which is how the panel reaches the board on a host that drops _meta.
  // Asserting "undefined" instead of "carries no board" is what made the repair
  // for that host look like a contract violation.
  const boardBoot = boardResult?.structuredContent ?? {}
  check("board does not duplicate the board into model context",
    boardBoot.board === undefined && boardBoot.inbox === undefined,
    JSON.stringify(boardBoot).slice(0, 200))
  check("board bootstraps the panel with the caller's own token",
    boardBoot.act_token === me.token)

  const caps = (await rpc("initialize", {
    protocolVersion: "2025-11-25", capabilities: {},
    clientInfo: { name: "agents-panel-e2e", version: "1" },
  })).capabilities

  // ── bundle the host and serve everything same-origin ─────────────────────
  const built = await Bun.build({
    entrypoints: [join(HERE, "host", "host.js")],
    target: "browser",
    minify: false,
  })
  if (!built.success) throw new Error("host bundle failed: " + built.logs.join("\n"))
  const hostJS = await built.outputs[0].text()

  const page404 = new Response("not found", { status: 404 })
  server = Bun.serve({
    port: SERVE,
    async fetch(req) {
      const url = new URL(req.url)
      if (url.pathname === "/rpc") {
        const body = (await req.json()) as any
        try {
          return Response.json({ result: await rpc(body.method, body.params) })
        } catch (e) {
          return Response.json({ error: String(e) })
        }
      }
      // Chrome always asks for this; an unanswered favicon would fail the
      // "no uncaught errors" assertion for a reason that is not about Dibs.
      if (url.pathname === "/favicon.ico") return new Response(null, { status: 204 })
      if (url.pathname === "/panel.html")
        return new Response(html, { headers: { "content-type": "text/html" } })
      if (url.pathname === "/host.js")
        return new Response(hostJS, { headers: { "content-type": "text/javascript" } })
      if (url.pathname === "/")
        return new Response(
          `<!doctype html><meta charset=utf-8><title>panel e2e</title>` +
          `<body style="margin:0;background:#0E0F11">` +
          `<script>window.__serverCapabilities=${JSON.stringify(caps ?? {})}</script>` +
          `<script type="module" src="/host.js"></script>`,
          { headers: { "content-type": "text/html" } })
      return page404
    },
  })

  // ── a real browser ───────────────────────────────────────────────────────
  // Playwright's own Chromium, here and on CI (`task e2e:deps` installs it).
  // A PW_CHANNEL switch to the system Chrome existed and was dead from the
  // Lanes-to-spaces rename until its removal: the sweep turned the `channel`
  // launch option into `space`, which Playwright ignores, so every run used
  // this browser anyway and the suites were only ever proven against it.
  browser = await chromium.launch({ headless: true })
  const page = await browser.newPage({ viewport: { width: 1000, height: 900 } })
  const consoleErrors: string[] = []
  page.on("pageerror", (e) => consoleErrors.push(String(e)))
  page.on("console", (m) => { if (m.type() === "error") consoleErrors.push(m.text()) })

  await page.goto(`http://127.0.0.1:${SERVE}/`, { waitUntil: "load" })
  await page.waitForFunction("window.__ready === true", null, { timeout: 15000 })

  const panel = page.frameLocator("#panel")

  // First paint must not wait on the host. An earlier version drew only after
  // ui/initialize settled, so a silent host left the panel blank for the whole
  // timeout, and a host that sizes to content then showed the human nothing.
  await panel.locator(".metric").first().waitFor({ timeout: 10000 })
  check("paints before any board data arrives", true)
  const initialSearch = panel.getByRole("searchbox", { name: "Search Dibs" })
  check("loading the app does not autofocus its search", await initialSearch.count() === 1 &&
    await initialSearch.evaluate((el) => document.activeElement !== el && !el.hasAttribute("autofocus")))

  await page.waitForFunction("window.__probe.initialized === true", null, { timeout: 10000 })
    .then(() => check("the real AppBridge accepted our ui/initialize", true))
    .catch(() => check("the real AppBridge accepted our ui/initialize", false,
      "a rejected handshake is silent: this is the assertion that catches it"))

  const probe1 = await page.evaluate("window.__probe") as any
  check("AppBridge parsed our appInfo", probe1.appInfo?.name === "agents-board",
    JSON.stringify(probe1.appInfo))
  check("AppBridge parsed our appCapabilities", probe1.appCapabilities !== undefined)
  check("the SDK reported no protocol errors", probe1.errors.length === 0,
    probe1.errors.join("; "))

  // Real Chrome, real layout: this height is measured, not stubbed.
  await page.waitForFunction("window.__probe.sizes.length > 0", null, { timeout: 10000 }).catch(() => {})

  const sizes = (await page.evaluate("window.__probe.sizes")) as number[]
  check("panel reports a real measured height", (sizes.at(-1) ?? 0) > 200,
    `heights=${sizes.join(",")}`)

  // ── deliver the payload through the SDK ──────────────────────────────────
  await page.evaluate((r) => (window as any).__deliver(r), boardResult)
  // ── activity from a board result ─────────────────────────────────────────
  // The Activity tab used to fill only from an await_events result, which the
  // agents a person opens from a notification never make, so it was blank on
  // every real panel. A board result carries recent activity itself now.
  {
    await panel.locator('.views button[data-view="activity"]').click()
    const filled = await panel.locator("#pane-activity .event").first()
      .waitFor({ timeout: 8000 }).then(() => true).catch(() => false)
    check("the activity tab fills from a board result",
      filled, (await panel.locator("#pane-activity").textContent())?.slice(0, 200) ?? "")
  }
  if (process.env.DIBS_COMPACT_ONLY === "1") {
    await checkCompactBoard(page, boardResult, me.agent_id, check, { tool, token: me.token, peerToken: peer.token })
    process.exit(failures ? 1 : 0)
  }
  await checkChromiumPanelFallback(browser, boardResult, 159)
  await checkChromiumPanelFallback(browser, boardResult, 160)

  // ── spaces in the panel ────────────────────────────────────────────────
  {
    await panel.locator('.views button[data-view="agents"]').click()
    const pane = panel.locator("#pane-agents")
    await pane.locator(".space").first().waitFor({ timeout: 8000 })
    const text = (await pane.textContent()) ?? ""
    check("the panel lists the space", text.includes("panel-work"), text.slice(0, 160))
    check("with its topic", text.includes("rendering the panel"), text.slice(0, 160))
    // The panel knows WHICH agent is reading; the operator board does not, and
    // passes selfId: null precisely so it cannot invent one.
    check("the reading agent's own membership is marked",
      (await pane.locator(".member.self").count()) >= 1)
    const peer = pane.locator(".member[data-why]").first()
    const why = (await peer.getAttribute("data-why")) ?? ""
    check("an auto-joined peer carries its score", /0\.6/.test(why), why || "(no explanation)")
    // And a person can actually get to it. The evidence for an automatic join
    // is the answer to "why is this agent in my agent": the question the whole
    // space model has to be able to answer, and it used to be a `title`,
    // which shows nothing on a touch host and nothing to a keyboard.
    await peer.focus()
    // Located from the frame, not the pane: the popover lives in the top layer
    // on <body>, which is the entire reason it is never clipped by the
    // scrolling pane the mark sits in.
    const tip = await panel.locator("#agents-why").evaluate((el) => ({
      open: el.matches(":popover-open"), text: el.textContent ?? "",
    }))
    check("and the evidence is reachable without a mouse",
      tip.open && /0\.6/.test(tip.text), JSON.stringify(tip))
    // An announcement that exhausted its retries and was never acknowledged.
    // Driving that through the real timers would take five 120-second retry
    // windows, so the payload is injected here: this check is about RENDERING,
    // and the state machine itself is pinned in TestAnAbandonedAnnouncementStaysOnTheBoard.
    await page.evaluate((r) => {
      const b = structuredClone(r)
      const ch = b._meta["com.dibs/panel"].board.spaces
        .find((c: any) => c.id === "panel-work")
      ch.abandoned_announcements = 2
      ch.unacked_announcements = 1
      ;(window as any).__deliver(b)
    }, boardResult)
    await pane.locator(".pill.abandoned").first().waitFor({ timeout: 5000 })
    const pills = (await pane.textContent()) ?? ""
    check("an abandoned announcement is drawn, and separately from a pending one",
      /2 unanswered/.test(pills) && /1 awaiting ack/.test(pills), pills.slice(0, 200))
    // Nothing else on the board is filled: this is the one state a person must
    // act on, because nothing will resolve it on its own.
    const filled = await pane.locator(".pill.abandoned").evaluate(
      (el) => getComputedStyle(el).backgroundColor)
    check("and it is the only filled mark on the board",
      filled !== "rgba(0, 0, 0, 0)" && filled !== "transparent", filled)

    // Measure the actual foreground/background pair in both themes. Palette
    // checks against the page background cannot catch a bad token pairing on a
    // filled pill, which is the exact contrast regression this state had.
    const pillContrast = async (theme: "dark" | "light") => {
      await page.evaluate((t) => (window as any).__bridge.sendHostContextChange({ theme: t }), theme)
      await panel.locator("html").evaluate((el, t) => {
        if (el.getAttribute("data-theme") !== t)
          throw new Error(`theme stayed ${el.getAttribute("data-theme")}`)
      }, theme)
      return await pane.locator(".pill.abandoned").evaluate((el) => {
        // Paint each colour and read the pixel back, rather than parsing the
        // computed string. The old version pulled the first three numbers out
        // of `rgb(r, g, b)` with a regex; once the palette moved to OKLCH it
        // read `oklch(0.685 0.165 36)` as an RGB triplet and reported 2.46:1
        // in BOTH themes: a confident, precise, entirely invented number for
        // a pill that renders at 5.3:1. A contrast check must measure light,
        // and the only light here is the pixel.
        const c = document.createElement("canvas")
        c.width = c.height = 1
        const ctx = c.getContext("2d", { willReadFrequently: true })!
        const lum = (value: string) => {
          ctx.clearRect(0, 0, 1, 1)
          ctx.fillStyle = value
          ctx.fillRect(0, 0, 1, 1)
          const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data)
            .slice(0, 3)
            .map((n) => {
              const v = n / 255
              return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4)
            })
          return 0.2126 * r + 0.7152 * g + 0.0722 * b
        }
        const s = getComputedStyle(el)
        const a = lum(s.color), b = lum(s.backgroundColor)
        return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
      })
    }
    const darkContrast = await pillContrast("dark")
    const lightContrast = await pillContrast("light")
    check("the abandoned alarm clears AA body contrast in both themes",
      darkContrast >= 4.5 && lightContrast >= 4.5,
      `dark=${darkContrast.toFixed(2)} light=${lightContrast.toFixed(2)}`)
    const nativeScheme = await panel.locator("html").evaluate(
      (el) => getComputedStyle(el).colorScheme)
    check("host theme also reaches native controls",
      nativeScheme === "light", nativeScheme)
    await page.evaluate(() => (window as any).__bridge.sendHostContextChange({ theme: "dark" }))

    // A third announcement state, and the reason it is a third: "still asking"
    // and "asking somebody who is not there" look identical on a board and are
    // not the same problem. Redelivery is driven by the agent POLLING, so an
    // announcement owed only by sleeping or crashed agents never spends its
    // retry budget and never reaches `unanswered`: it waits forever, looking
    // healthy. Pinned in the state machine by
    // TestAnAnnouncementOwedOnlyByAbsenteesSaysSo; this is about RENDERING.
    await page.evaluate((r) => {
      const b = structuredClone(r)
      const ch = b._meta["com.dibs/panel"].board.spaces
        .find((c: any) => c.id === "panel-work")
      ch.unacked_announcements = 1
      ch.blocked_announcements = 1
      ;(window as any).__deliver(b)
    }, boardResult)
    await pane.locator(".pill.blocked").first().waitFor({ timeout: 5000 })
    check("an announcement nobody present can answer is drawn as blocked",
      /1 blocked/.test((await pane.textContent()) ?? ""), (await pane.textContent())?.slice(0, 200))
    // It must NOT borrow the filled treatment. That mark means "nothing will
    // resolve this without a person", and a blocked announcement resolves the
    // moment a sleeping agent wakes.
    const blockedFill = await pane.locator(".pill.blocked").evaluate(
      (el) => getComputedStyle(el).backgroundColor)
    check("and does not claim the weight reserved for 'needs a person'",
      blockedFill === "rgba(0, 0, 0, 0)" || blockedFill === "transparent", blockedFill)

    // Leave the panel where we found it: the checks after this one assert on
    // the roster, which is hidden while another tab is selected.
    await panel.locator('.views button[data-view="board"]').click()
    await pane.waitFor({ state: "hidden", timeout: 5000 })
  }

  await panel.locator(".entry").first().waitFor({ timeout: 10000 })

  const names = await panel.locator(".entry .name").allTextContents()
  check("renders every agent", names.includes("reviewer") && names.includes("peer"), names.join(","))
  check("groups the roster", (await panel.locator(".band").count()) >= 1)
  check("marks the caller's own agent", (await panel.locator(".entry.self").count()) === 1)
  // The declaration LEADS the row now rather than sitting in a block below it,
  // so this asserts the guarantee (a reader can see what the agent declared)
  // instead of the element it used to live in.
  check("renders the declared task",
    (await panel.locator(".entry.self .lede").first().textContent())?.includes("running the panel e2e") ?? false)
  check("renders slot paths", (await panel.locator(".path").allTextContents()).join(",").includes("board_app.html"))
  // The detail is CLOSED but present. Clamping in CSS rather than truncating the
  // string is what keeps a declaration findable by the browser's own search and
  // readable in full to a screen reader; slicing the text would make the board
  // quietly misreport what an agent said.
  const disclosure = panel.locator(".entry.self details.says")
  check("the rest of an agent's detail is a closed disclosure, not discarded",
    (await disclosure.count()) === 1 && !(await disclosure.first().evaluate(
      (d) => (d as HTMLDetailsElement).open)))
  check("and opening it reveals the paths",
    await disclosure.first().evaluate((d) => {
      ;(d as HTMLDetailsElement).open = true
      return !!d.querySelector(".said .path")
    }))
  const sessionDetail = await disclosure.first().locator(".session-identity").innerText()
  check("panel detail shows its recorded session beside a host",
    sessionDetail.includes("e2e-1") && sessionDetail.includes("Host"), sessionDetail)
  check("the agent panel offers no human merge control", await panel.locator(".merge-preview").count() === 0)
  check("summary agrees with the board",
    ((await panel.locator(".metric .figure").first().textContent()) ?? "").includes("2"))
  const capsText = (await panel.locator("#ctx-caps").textContent()) ?? ""
  // The panel no longer advertises a model-context power, because it no longer
  // uses one. Claiming a capability it does not exercise is the kind of line a
  // reader trusts and should not.
  check("the panel claims no model-context power it does not use",
    !capsText.includes("can add agent context") && !/wake/i.test(capsText), capsText)
  check("the context line has no orphaned literal separator",
    (await panel.locator(".context > .dot").count()) === 0)
  await page.evaluate(() => (window as any).__bridge.sendHostContextChange({
    styles: { css: { fonts: "/* e2e host font contract */" } },
  }))
  check("host-provided font faces are installed inside the iframe",
    (await panel.locator("#mcp-host-fonts").textContent()) === "/* e2e host font contract */")

  // Re-delivering an unchanged snapshot must not mutate a role=status summary.
  // A screen reader observes DOM mutations, not our intent; rebuilding the same
  // four figures on every host push makes an unchanged board sound busy.
  await panel.locator("#summary").evaluate((el) => {
    ;(window as any).__summaryMutations = 0
    ;(window as any).__summaryObserver = new MutationObserver((records) => {
      ;(window as any).__summaryMutations += records.length
    })
    ;(window as any).__summaryObserver.observe(el, {
      attributes: true, childList: true, subtree: true, characterData: true,
    })
  })
  await page.evaluate((r) => {
    const b = structuredClone(r)
    delete b.view
    if (b._meta?.["com.dibs/panel"]) delete b._meta["com.dibs/panel"].view
    ;(window as any).__deliver(b)
  }, boardResult)
  await Bun.sleep(100)
  const summaryMutations = await panel.locator("body").evaluate(() => {
    ;(window as any).__summaryObserver?.disconnect()
    return (window as any).__summaryMutations
  })
  check("an unchanged push does not re-announce the summary",
    summaryMutations === 0, String(summaryMutations))


  // An agent going out of touch is marked, once, on the way in.
  //
  // This is the board's most consequential silent change: an agent stopped
  // answering and work may be queued behind it, and until now it restyled
  // between two frames, which nobody sees unless they are already looking at
  // that row. The two halves are tested together because the second is what
  // keeps the first honest: marking an agent that was ALREADY stale when we first
  // saw it would spend the operator's attention on history rather than news, and
  // would fire on every push forever.
  {
    const spaceOf = (b: any) => b._meta?.["com.dibs/panel"]?.board?.agents ?? []
    const withStatus = (r: any, id: string, status: string) => {
      const b = structuredClone(r)
      for (const l of spaceOf(b)) if (l.id === id) l.status = status
      return b
    }
    const target = spaceOf(boardResult).find((l: any) => l.status === "active")?.id
    check("the fixture has an active agent to take out of touch", Boolean(target), String(target))
    if (target) {
      // Seen active first, so the next push is a real transition.
      //
      // WAITED FOR, NOT SLEPT THROUGH, and this is the second time a fixed
      // sleep here has cost a red gate. A liveness change enters the view
      // transition pipeline (runPanelTransition), which resolves on a frame, so
      // the mark is applied asynchronously and 80ms is a bet on how loaded the
      // machine is. It held on every developer machine and lost twice on CI,
      // including once on main, where it read as "the transition happened with
      // no signal at all": a confident accusation against working code.
      //
      // Both halves are waited on. The first push has to be ABSORBED before the
      // second is delivered, or the diff that decides what went quiet is
      // comparing against a snapshot the panel has not taken yet.
      await page.evaluate((r) => (window as any).__deliver(r), withStatus(boardResult, target, "active"))
      await panel.locator(`.entry[data-agent="${target}"]:not(.went-quiet)`).first()
        .waitFor({ timeout: 8000 })
      await page.evaluate((r) => (window as any).__deliver(r), withStatus(boardResult, target, "stale"))
      const marked = await panel.locator(`.entry[data-agent="${target}"].went-quiet`).first()
        .waitFor({ timeout: 8000 }).then(() => true).catch(() => false)
      check("an agent that goes out of touch is marked", marked,
        "the transition happened with no signal at all")

      // The gesture must be on something that RENDERS.
      //
      // This check once read animationName off ::before and passed for a week
      // while nothing moved: the marker was ::after, ::before had
      // `content: none` and never painted, and getComputedStyle happily
      // reported an animation from a rule attached to a box that did not exist.
      //
      // The gesture now runs on the row itself, which is why it went with the
      // rail: there is no pseudo-element left to attach it to. That removes the
      // bug class rather than guarding it, so this asserts the animation is on
      // the element, and the ghost check below stays to catch anyone moving it
      // back onto a pseudo that does not paint.
      const gesture = await panel.locator(`.entry[data-agent="${target}"]`).first()
        .evaluate((el) => {
          const pick = (which?: string) => {
            const cs = getComputedStyle(el, which)
            return { content: which ? cs.content : "element", animation: cs.animationName }
          }
          return { element: pick(), before: pick("::before"), after: pick("::after") }
        })
      check("the went-quiet gesture runs on the row itself",
        gesture.element.animation === "panel-went-quiet",
        `the row carries ${JSON.stringify(gesture.element.animation)}; ` +
        `full state ${JSON.stringify(gesture)}`)
      const ghost = Object.entries(gesture)
        .filter(([k, g]) => k !== "element" && g.animation === "panel-went-quiet" &&
          (g.content === "none" || g.content === ""))
      check("no went-quiet animation is attached to a pseudo-element that never paints",
        ghost.length === 0, `${JSON.stringify(ghost)}`)

      // A band change also runs a view transition, so the row TRAVELS to its new
      // group instead of vanishing here and reappearing there. The transition
      // kind is stamped on <html> for the duration, which is what the CSS keys
      // off, so that is the honest thing to observe, and it must be the
      // band kind specifically, not whatever the previous push left behind.
      // Put the agent in a KNOWN band first, and let it settle.
      //
      // This measurement used to rely on whatever the preceding blocks happened
      // to leave behind, and failed about three runs in four: if the agent was
      // already active, delivering active again is not a band change, so no
      // transition fires and the check reports an empty list. A view transition
      // in flight from an earlier push can also swallow the next one.
      //
      // Establishing the starting band here makes the check independent of
      // everything above it. The settle is generous because the transition it is
      // about runs for .62s, and measuring the next one before this one finishes
      // is what made the result depend on scheduling.
      await page.evaluate((r) => (window as any).__deliver(r),
        withStatus(boardResult, target, "stale"))
      // WAIT FOR QUIET, DO NOT SLEEP FOR IT.
      //
      // The paragraph above had the mechanism right and the instrument wrong.
      // 900ms comfortably exceeds the .62s the transition runs for, and that is
      // not the quantity that matters: on a loaded runner the setup transition
      // STARTS late, so the sleep can elapse while it is still going, the band
      // change below is swallowed by `running`, and the check reports an empty
      // list. That is the product behaving correctly, one transition at a time,
      // being measured by a test that assumed a clock.
      //
      // This failed on CI and passed locally, twice on main before the branch
      // that finally chased it, and it is the same shape as the moved-board
      // test in cmd/dibs: an assertion about something the product declines to
      // do under a condition the CI machine happens to be in. Polling for the
      // absence of both the marker and the animations makes it depend on the
      // browser being finished rather than on how fast the box is.
      await page.evaluate(async () => {
        const doc = (window as any).__panelDoc()
        for (let i = 0; i < 120; i++) {
          const marked = doc.documentElement.hasAttribute("data-transition")
          const animating = doc.getAnimations().some((a: any) =>
            String(a.effect?.pseudoElement ?? "").includes("view-transition"))
          if (!marked && !animating) return
          await new Promise((res) => setTimeout(res, 25))
        }
      })

      // Time it as well as name it.
      //
      // Observing that a transition STARTED says nothing about whether anything
      // was visible. Forcing ::view-transition-group(*) to .001ms left every
      // other assertion here green while the row teleported: the motion was
      // gone and the checks could not tell. So the interval the marker is
      // present for is measured, which is the interval the browser is animating.
      const travel = await page.evaluate(async (r) => {
        const doc = (window as any).__panelDoc()
        const seen: string[] = []
        let started = 0, ended = 0
        const obs = new MutationObserver(() => {
          const k = doc.documentElement.getAttribute("data-transition")
          if (k) {
            if (!seen.includes(k)) seen.push(k)
            if (!started) started = performance.now()
          } else if (started && !ended) {
            ended = performance.now()
          }
        })
        obs.observe(doc.documentElement, { attributes: true, attributeFilter: ["data-transition"] })
        ;(window as any).__deliver(r)
        // Sample what the browser is ACTUALLY running, mid-flight. The marker's
        // lifetime is set by the panel's own script, so timing it measures the
        // script and not the motion: collapsing the CSS duration to .001ms left
        // that measurement completely unchanged. getAnimations() reports the
        // resolved timing of the view-transition pseudo-elements themselves,
        // which is the thing a person would or would not see.
        let longest = 0
        for (let i = 0; i < 40; i++) {
          await new Promise((res) => setTimeout(res, 15))
          for (const a of doc.getAnimations()) {
            // ONLY the view-transition pseudo-elements. A name-based fallback was
            // here and quietly matched panel-went-quiet (1.05s), so the check
            // measured an unrelated animation and passed with the travel
            // collapsed to nothing: the same shape of bug it was added to catch.
            // The LANE group specifically. "any view-transition animation" was
            // still too loose: the pane transitions run at .34s in the same
            // frame, so they satisfied the floor while the agent group itself was
            // collapsed to .001ms. Agent idents are panel-agent-<encoded>.
            const pseudo = String((a.effect as any)?.pseudoElement ?? "")
            if (!pseudo.includes("view-transition") || !pseudo.includes("panel-agent-")) continue
            const d = Number(a.effect?.getTiming?.().duration ?? 0)
            if (d > longest) longest = d
          }
          if (longest) break
        }
        await new Promise((res) => setTimeout(res, 1200))
        obs.disconnect()
        return { seen, ms: started && ended ? ended - started : 0, animMs: longest }
      }, withStatus(boardResult, target, "active"))
      const kindSeen = travel.seen
      check("an agent changing band runs the travel transition",
        kindSeen.includes("agent-band"),
        `transitions seen: ${JSON.stringify(kindSeen)}`)
      // The declared duration is .62s. A generous floor: enough to catch a
      // transition collapsed to nothing, loose enough not to flake on a loaded
      // CI box where the settle callback lands late.
      check("and the travel lasts long enough to be seen",
        travel.animMs >= 250,
        `the longest view-transition animation resolved to ${Math.round(travel.animMs)}ms ` +
        `(marker window ${Math.round(travel.ms)}ms): anything near zero is a teleport ` +
        `wearing a transition's name`)

      // The marker is not the movement.
      //
      // Watching data-transition only proves the panel DECIDED to animate. The
      // browser can only carry a row from one group to the other if that row has
      // a stable view-transition-name across both frames: without one it is part
      // of the root cross-fade and simply blinks to its new position, which is
      // the thing this feature exists to stop. So the name is asserted, and
      // asserted to be the SAME name before and after, which is what makes it a
      // travel rather than two unrelated elements.
      const nameOf = () => panel.locator(`.entry[data-agent="${target}"]`).first()
        .evaluate((el) => getComputedStyle(el).viewTransitionName)
      const nameNow = await nameOf()
      check("the travelling agent carries a view-transition name",
        typeof nameNow === "string" && nameNow !== "none" && nameNow !== "",
        `view-transition-name=${nameNow}`)

      // And it really does change group: the row must end up under a different
      // band heading than it started, or nothing travelled anywhere.
      const bandOf = () => panel.locator(`.entry[data-agent="${target}"]`).first()
        .evaluate((el) => {
          let n: Element | null = el
          while (n) {
            const prev = n.previousElementSibling
            if (prev?.classList.contains("band")) return prev.textContent?.trim() ?? "?"
            n = prev ?? n.parentElement
            if (n && n.classList?.contains("view")) break
          }
          return "?"
        })
      const bandBefore = await bandOf()
      await page.evaluate((r) => (window as any).__deliver(r),
        withStatus(boardResult, target, "stale"))
      await Bun.sleep(300)
      const bandAfter = await bandOf()
      const nameAfter = await nameOf()
      check("the agent actually moves to a different status band",
        bandBefore !== bandAfter && bandBefore !== "?" && bandAfter !== "?",
        `band went ${JSON.stringify(bandBefore)} -> ${JSON.stringify(bandAfter)}`)
      // Equality alone is not enough: with names removed entirely both sides read
      // "none" and the check passed on none === none, which is the same
      // vacuity this whole round is about. The name has to be real AND stable.
      check("and keeps the same transition name across the move, so it is one row travelling",
        nameAfter === nameNow && nameAfter !== "none" && nameAfter !== "",
        `${nameNow} -> ${nameAfter}`)

      // Put the agent back where the next check expects to find it. Measuring the
      // move required driving one, and leaving it driven made the following
      // "coming back" case deliver a state the panel was already in: no change,
      // so no transition, so a real feature reported as broken. A check that
      // mutates shared state owes the next one its starting conditions.
      //
      // And LET THAT TRANSITION FINISH before the next block measures. This
      // settle was 200ms while the transition it drives runs .62s, so two runs
      // in five the "coming back" delivery landed while this one was still in
      // flight; a view transition started over a running one is dropped, so the
      // next check saw an empty list and a real feature read as broken. The
      // generous settle is the same fix, and for the same reason, as the one
      // above the "changing band" measurement. Found by the pre-release review's
      // own gate flaking, round sixty-six.
      await page.evaluate((r) => (window as any).__deliver(r),
        withStatus(boardResult, target, "active"))
      await Bun.sleep(900)

      // Waking up travels too. A treatment that only animated the way into
      // trouble would quietly teach that recovery is less worth seeing.
      const backAgain = await page.evaluate(async (r) => {
        const doc = (window as any).__panelDoc()
        const seen: string[] = []
        const obs = new MutationObserver(() => {
          const k = doc.documentElement.getAttribute("data-transition")
          if (k && !seen.includes(k)) seen.push(k)
        })
        obs.observe(doc.documentElement, { attributes: true, attributeFilter: ["data-transition"] })
        ;(window as any).__deliver(r)
        await new Promise((res) => setTimeout(res, 700))
        obs.disconnect()
        return seen
      }, withStatus(boardResult, target, "stale"))
      check("and so does an agent coming back",
        backAgain.includes("agent-band"), `transitions seen: ${JSON.stringify(backAgain)}`)

      // Already stale on arrival is not a change.
      //
      // A NEGATIVE ASSERTION NEEDS ITS RENDER WAITED FOR, or it passes for the
      // wrong reason. This asks that no mark was applied, and a sleep that ends
      // before the push has rendered answers "no mark yet", which is the same
      // answer as "no mark ever". So each step waits for the DOM fact that
      // proves the push landed: the row leaves, the row returns, and only then
      // is the absence of the mark evidence of anything.
      const row = `.entry[data-agent="${target}"]`
      await page.evaluate((r) => (window as any).__deliver(r), withStatus(boardResult, target, "active"))
      await panel.locator(row).first().waitFor({ timeout: 8000 })
      const fresh = structuredClone(boardResult)
      for (const l of spaceOf(fresh)) if (l.id === target) l.status = "stale"
      // Drop it from the previous frame entirely, so it ARRIVES stale.
      const without = structuredClone(boardResult)
      if (without._meta?.["com.dibs/panel"]?.board) {
        without._meta["com.dibs/panel"].board.agents =
          spaceOf(without).filter((l: any) => l.id !== target)
      }
      await page.evaluate((r) => (window as any).__deliver(r), without)
      await panel.locator(row).waitFor({ state: "detached", timeout: 8000 })
      await page.evaluate((r) => (window as any).__deliver(r), fresh)
      await panel.locator(row).first().waitFor({ timeout: 8000 })
      const remarked = await panel.locator(row).first()
        .evaluate((el) => el.classList.contains("went-quiet"))
      check("an agent that arrives already stale is not marked", !remarked,
        "history was announced as news")
    }
  }

  // Real CSS: the live pip must actually be the live colour, not merely classed.
  const pipState = await panel.locator(".entry.active .pip").first()
    .evaluate(livePipSnapshot)
  const pipColour = pipState.color
  // WHY an agent stopped counting as live has to survive the panel's field
  // allowlist (trimBoard). It is dropped silently if it does not: a field
  // added to the board simply never reaches the panel, and nothing says so,
  // which is exactly what happened the first three times this was checked.
  {
    await page.evaluate((r) => {
      const b = structuredClone(r)
      const l = b._meta["com.dibs/panel"].board.agents
        .find((x: any) => x.id === "peer")
      l.status = "stale"
      l.stale_reason = "process_exited"
      ;(window as any).__deliver(b)
    }, boardResult)
    const dead = panel.locator(".entry", { has: panel.locator('.name:text-is("peer")') })
    await dead.locator(".tag.why").waitFor({ timeout: 5000 })
    check("a crashed agent's row says WHY it is out of touch",
      (await dead.locator(".tag.why").innerText()).toLowerCase().includes("process gone"),
      await dead.innerText())
    check("and the panel's field allowlist did not drop it",
      (await dead.locator(".tag.why.process_exited").count()) === 1)
    // Put the real board back before the checks that follow.
    await page.evaluate((r) => (window as any).__deliver(r), boardResult)
    await panel.locator(".entry.self").first().waitFor({ timeout: 5000 })
  }

  check("an active agent's pip is rendered in the live colour",
    pipColour !== "rgba(0, 0, 0, 0)" && pipColour !== "",
    JSON.stringify(pipState))

  // A push may replace the row between Playwright selecting its handle and
  // running the measurement in a second browser call. Drive that exact gap
  // through the real host, then use the SAME reader as the ordinary check.
  {
    // SETUP ONLY retries: the same push can detach the row between selecting
    // its handle and reading it (hosted gate, PR 479). The control below
    // still measures one held element across one deliberate redraw.
    let selected: any = null
    let before: { connected: boolean; color: string; agent: string | null | undefined } =
      { connected: false, color: "", agent: null }
    for (let attempt = 0; attempt < 50; attempt++) {
      selected = await panel.locator(".entry.active .pip").first().elementHandle()
      if (!selected) throw new Error("redraw control: no active pip to select")
      before = await selected.evaluate((el: Element) => ({
        connected: el.isConnected, color: getComputedStyle(el).backgroundColor,
        agent: el.closest(".entry")?.getAttribute("data-agent"),
      }))
      if (before.connected && before.color && before.agent) break
      await page.waitForTimeout(100)
    }
    if (!before.connected || !before.color || !before.agent)
      throw new Error("redraw control: setup did not select an attached colored pip: " + JSON.stringify(before))
    const without = structuredClone(boardResult)
    without._meta["com.dibs/panel"].board.agents =
      without._meta["com.dibs/panel"].board.agents.filter((agent: any) => agent.id !== before.agent)
    await page.evaluate((r) => (window as any).__deliver(r), without)
    await panel.locator(`.entry[data-agent="${before.agent}"]`).waitFor({ state: "detached", timeout: 8000 })
    await panel.locator(".entry.active .pip").first().waitFor({ timeout: 8000 })
    check("a real panel redraw retires the selected pip",
      !(await selected.evaluate((el) => el.isConnected)))
    const current = await selected.evaluate(livePipSnapshot)
    check("the pip reader measures a current node after a redraw", current.connected,
      JSON.stringify(current))
    check("and still measures its live colour",
      current.color !== "rgba(0, 0, 0, 0)" && current.color !== "",
      JSON.stringify(current))
    await selected.dispose()
    await page.evaluate((r) => (window as any).__deliver(r), boardResult)
    await panel.locator(`.entry[data-agent="${before.agent}"]`).first().waitFor({ timeout: 8000 })
  }

  // ── mail ─────────────────────────────────────────────────────────────────
  await panel.locator('.views button[data-view="mail"]').click()
  await panel.locator(".msg").first().waitFor({ timeout: 5000 })
  check("mail lists every message", (await panel.locator(".msg").count()) === 3,
    String(await panel.locator(".msg").count()))
  check("unanswered mail is marked open", (await panel.locator(".msg.open").count()) === 3)

  const actionsFor = async (s: number) =>
    (await panel.locator(`.act[data-serial="${s}"]`).allTextContents()).join(",")
  check("a question offers Answer/Decline", (await actionsFor(mail.q.msg_serial)) === "Answer,Decline",
    await actionsFor(mail.q.msg_serial))
  check("a request offers Approve/Deny", (await actionsFor(mail.r.msg_serial)) === "Approve,Deny",
    await actionsFor(mail.r.msg_serial))
  check("a notify offers Acknowledge", (await actionsFor(mail.n.msg_serial)) === "Acknowledge",
    await actionsFor(mail.n.msg_serial))
  const notifyCard = panel.locator(`.msg[data-serial="${mail.n.msg_serial}"]`)
  const priorityBadges = await notifyCard.locator(".pill.attn").allTextContents()
  check("priority notify is visible on the real MCP panel",
    priorityBadges.some((badge) => badge.includes("high priority")),
    priorityBadges.join(", "))

  // WHAT THE MESSAGES SAY, not only that they are there.
  //
  // The panel fetches privately with its own token precisely so the human can
  // read bodies the model never sees, and it rendered the REDACTED copy: every
  // card kept its type, its actions and its Approve button and showed no body.
  // All 88 checks here passed against that, because they counted messages and
  // read action labels and never looked at the text. A request card with an
  // Approve button and no reason is the worst version of this surface: it asks
  // somebody to decide with the deciding part removed.
  //
  // BOTH CARRIERS, which is what a private fetch actually delivers: `_meta`
  // holds the redacted, normalised copy that travels past the model, and the
  // content beside it holds the readable answer. The board result above is
  // deliberately NOT detail:true, so it has no bodies to render and cannot show
  // this either way.
  // The panel carrier's `inbox` is a BARE ARRAY, as panel.go sends it; a
  // fixture that nested it passed while the production shape was merged
  // into nothing.
  await page.evaluate(() => (window as any).__deliver({
    _meta: { "com.dibs/panel": { view: "mail", inbox: [
      { serial: 501, type: "request", from: "peer", to: "reviewer",
        body: "", grant: "coordinator", state: "open" },
      { serial: 502, type: "question", from: "peer", to: "reviewer",
        body: "", state: "open" },
    ] } },
    content: [{ type: "text", text: JSON.stringify({ inbox: { messages: [
      { serial: 501, type: "request", from: "peer", to: "reviewer",
        body: "Approve the redesign?", grant: "coordinator", state: "open" },
      { serial: 502, type: "question", from: "peer", to: "reviewer",
        body: "Does the panel render this?", choices: ["yes", "no"], state: "open" },
    ] } }) }],
  }))
  await panel.locator('.msg[data-serial="501"]').waitFor({ timeout: 5000 }).catch(() => {})
  const readable = (await panel.locator(".msg").allInnerTexts()).join(" | ")
  check("a request's reason is readable, which is what Approve is deciding about",
    readable.includes("Approve the redesign?"), readable.slice(0, 300))
  check("a question's body is readable in the panel",
    readable.includes("Does the panel render this?"), readable.slice(0, 300))

  // Put the seeded mail back, so everything after this sees the fixture it
  // expects rather than the two crafted cards above.
  await page.evaluate((r) => (window as any).__deliver(r), boardResult)
  await panel.locator(`.msg[data-serial="${mail.q.msg_serial}"]`).waitFor({ timeout: 5000 })


  // ── actions, through the SDK, to the ledger ──────────────────────────────
  await panel.locator(`.act[data-serial="${mail.q.msg_serial}"]`, { hasText: "Answer" }).click()
  const box = panel.locator(`#reply-${mail.q.msg_serial}`)
  await box.waitFor({ timeout: 5000 })
  check("Answer opens an inline composer, not a modal", true)

  // The shared operator composer is a horizontal row, while this is a reply
  // card. The selector was narrowed to `.compose .act`, but this surface also
  // uses `.compose`; scoping the name did not scope the surface.
  const sendReply = panel.locator(
    `.act[data-serial="${mail.q.msg_serial}"][data-act="send"]`)
  const replyCraft = await sendReply.evaluate((el) => {
    const s = getComputedStyle(el)
    const textarea = el.closest(".compose")?.querySelector("textarea")
    const ts = textarea ? getComputedStyle(textarea) : null
    return {
      composeDisplay: getComputedStyle(el.closest(".compose")!).display,
      height: el.getBoundingClientRect().height,
      paddingLeft: parseFloat(s.paddingLeft),
      sameFaceAsTextarea: !!ts && s.fontFamily === ts.fontFamily,
      textTransform: s.textTransform,
      position: s.position,
    }
  })
  check("the reply composer remains a vertical card",
    replyCraft.composeDisplay === "block", JSON.stringify(replyCraft))
  check("reply actions honor the panel density and shared face",
    replyCraft.height >= 34 && replyCraft.paddingLeft === 12 &&
      replyCraft.sameFaceAsTextarea && replyCraft.textTransform === "none" &&
      replyCraft.position === "relative",
    JSON.stringify(replyCraft))

  // An empty draft still has a focus position. The old truthiness guard
  // preserved a non-empty value and dropped focus when nothing had been typed.
  await box.focus()
  await page.evaluate((r) => {
    const b = structuredClone(r)
    delete b.view
    if (b._meta?.["com.dibs/panel"]) delete b._meta["com.dibs/panel"].view
    ;(window as any).__deliver(b)
  }, boardResult)
  check("a redraw preserves focus in an empty reply",
    (await box.inputValue()) === "" &&
      (await box.evaluate((el) => document.activeElement === el)))

  // Reproduce the forced-colours path in the browser. The compose-specific
  // outline used to beat the system Highlight rule and shrink this to 1px.
  await page.emulateMedia({ forcedColors: "active" })
  await box.focus()
  const forcedRing = await box.evaluate((el) => {
    const s = getComputedStyle(el)
    return { style: s.outlineStyle, width: parseFloat(s.outlineWidth) }
  })
  check("the shared focus ring remains authoritative in forced colours",
    forcedRing.style !== "none" && forcedRing.width >= 2, JSON.stringify(forcedRing))
  await page.emulateMedia({ forcedColors: "none" })

  // Exercise the real narrow iframe, not merely a narrow outer page.
  await page.locator("#panel").evaluate(
    (el: HTMLIFrameElement) => { el.style.width = "390px" })
  await Bun.sleep(100)
  const narrow = await panel.locator("html").evaluate((el) => ({
    client: el.clientWidth, scroll: el.scrollWidth,
  }))
  check("the open reply does not overflow a 390px host container",
    narrow.scroll <= narrow.client, JSON.stringify(narrow))
  await page.locator("#panel").evaluate(
    (el: HTMLIFrameElement) => { el.style.width = "900px" })

  await box.fill("Yes: it renders.")
  // A redraw must not eat a reply that is half-written.
  //
  // The host pushes a board update whenever this agent does anything, and every
  // push calls draw(), which replaces the mail pane with innerHTML: destroying
  // this textarea, its contents, the focus and the caret. The same defect on
  // the web board wiped a human's message mid-sentence.
  await box.focus()
  await page.evaluate((r) => {
    // Strip `view`: the host uses it to switch tabs, and switching away from
    // mail would hide the pane this check is about. A real background push
    // carries the same board data without asking for a tab change.
    const b = structuredClone(r)
    delete b.view
    if (b._meta?.["com.dibs/panel"]) delete b._meta["com.dibs/panel"].view
    ;(window as any).__deliver(b)
  }, boardResult)
  check("a redraw does not eat a half-written reply",
    (await box.inputValue()) === "Yes: it renders.", await box.inputValue())
  // And the keyboard path must survive it too. The handler is an element
  // property, so the NEW textarea has none. ⌘+↵ silently stops working while
  // the panel goes on printing "⌘+↵ to send" underneath it. The send below is
  // the assertion: it only passes if the redraw re-armed the handler.
  // Evaluated in the PANEL frame, not the host page: the panel is an iframe,
  // and the host document has no textarea to find.
  const armed = await box.evaluate((el: any) => typeof el.onkeydown)
  check("and the ⌘+↵ hint it prints is still true afterwards",
    armed === "function", String(armed))
  // Hold the real answer at the host proxy after the panel has drawn its
  // pending state. An unrelated message changes this SAME pane while that
  // request is in flight; an identical snapshot would let patchHTML skip it.
  let startAnswer!: () => void
  let releaseAnswer!: () => void
  const answerStarted = new Promise<void>((resolve) => { startAnswer = resolve })
  const answerGate = new Promise<void>((resolve) => { releaseAnswer = resolve })
  let heldAnswers = 0
  await page.route("**/rpc", async (route) => {
    const request = route.request().postDataJSON() as any
    if (request?.method === "tools/call" && request?.params?.name === "respond"
        && request?.params?.arguments?.msg_serial === mail.q.msg_serial
        && request?.params?.arguments?.disposition === "answer") {
      heldAnswers++
      startAnswer()
      await answerGate
    }
    await route.continue()
  })
  try {
    // The keyboard path is the one a person actually uses.
    await box.press("Meta+Enter")
    await Promise.race([answerStarted, Bun.sleep(5000).then(() => {
      throw new Error("setup: the answer did not reach the host proxy")
    })])
    const inFlightSend = await sendReply.elementHandle()
    if (!inFlightSend || await inFlightSend.getAttribute("aria-busy") !== "true")
      throw new Error("setup: no busy reply control after the answer started")
    const unrelated = textOf(await tool("send", { token: peer.token, to: me.agent_id,
      type: "notify", body: "A separate row while the reply is in flight", op_id: "e2e-reply-identity" }))
    const changed = await tool("board", { token: me.token, detail: true, view: "mail" })
    await page.evaluate((r) => {
      delete r.view
      if (r._meta?.["com.dibs/panel"]) delete r._meta["com.dibs/panel"].view
      ;(window as any).__deliver(r)
    }, changed)
    await panel.locator(`.msg[data-serial="${unrelated.msg_serial}"]`).waitFor({ state: "attached", timeout: 5000 })
    const replyIdentity = await inFlightSend.evaluate((el) => ({
      connected: el.isConnected, busy: el.getAttribute("aria-busy"),
      same: el === document.querySelector(`.act[data-serial="${el.getAttribute("data-serial")}"][data-act="send"]`),
    }))
    check("an unrelated mail row keeps the in-flight MCP reply button by identity",
      replyIdentity.connected && replyIdentity.same && replyIdentity.busy === "true" && heldAnswers === 1,
      JSON.stringify({ ...replyIdentity, heldAnswers }))
    await tool("ack", { token: me.token, msg_serial: unrelated.msg_serial })
  } finally {
    releaseAnswer()
    // Drain the resumed callback before disabling interception; otherwise
    // Playwright may continue its request before route.continue() runs.
    await page.unrouteAll({ behavior: "wait" })
  }
  await Bun.sleep(900)

  await panel.locator(`.act[data-serial="${mail.r.msg_serial}"]`, { hasText: "Approve" }).click()
  await Bun.sleep(700)
  // Read as the SENDER: probing as the recipient would itself consume the FYI
  // and make this a false proof of what the human-only refresh did.
  const unseenFYI = textOf(await tool("read_mail", {
    token: peer.token, msg_serial: mail.n.msg_serial,
  })).message
  check("human action refresh leaves unseen FYI for the recipient model",
    unseenFYI.consumed === false && unseenFYI.state === "pending",
    JSON.stringify({ consumed: unseenFYI.consumed, state: unseenFYI.state }))
  await panel.locator(`.act[data-serial="${mail.n.msg_serial}"]`, { hasText: "Acknowledge" }).click()
  await Bun.sleep(700)

  const stateOf = async (s: number) =>
    textOf(await tool("read_mail", { token: me.token, msg_serial: s })).message
  const answered = await stateOf(mail.q.msg_serial)

  // A redraw must not eat a reply that is half-written. The host pushes a board
  // update whenever this agent does anything, and every push calls draw(),
  // which replaces the mail pane with innerHTML. The same defect on the web
  // board wiped a human's message mid-sentence.

  check("⌘+Enter sent the answer to the ledger", answered.state === "answered", answered.state)
  check("the answer text survived the whole path",
    answered.response === "Yes: it renders.", String(answered.response))
  check("Approve reached the ledger", (await stateOf(mail.r.msg_serial)).state === "approved")
  check("Acknowledge reached the ledger", (await stateOf(mail.n.msg_serial)).state === "acked")
  await panel.locator("#pane-mail .empty").waitFor({ timeout: 5000 }).catch(() => {})
  check("the final action refreshes to an empty mailbox without a second panel payload",
    (await panel.locator(".msg").count()) === 0 &&
      ((await panel.locator("#pane-mail").textContent()) ?? "").includes("Nothing waiting"),
    (await panel.locator("#pane-mail").textContent())?.slice(0, 500) ?? "")

  // ── settled mail shows its disposition ───────────────────────────────────
  // `response` is a STRING and the verdict lives in `state`; reading .body off
  // the string rendered an empty block for every answered message once.
  await page.evaluate(() => (window as any).__deliver({
    structuredContent: { view: "mail", inbox: { messages: [
      { serial: 91, type: "question", from: "peer", to: "reviewer",
        body: "settled?", response: "the stored answer", state: "answered" },
      { serial: 92, type: "request", from: "peer", to: "reviewer",
        body: "refused?", response: null, state: "denied" },
    ] } },
  }))
  await panel.locator(".msg .verdict").first().waitFor({ timeout: 5000 })
  const verdicts = await panel.locator(".msg .verdict").allTextContents()
  check("an answered message shows its verdict", verdicts.includes("Answered"), verdicts.join(","))
  check("a denied message shows its verdict", verdicts.includes("Denied"), verdicts.join(","))
  check("the stored answer is rendered",
    (await panel.locator(".msg .reply").first().textContent())?.includes("the stored answer") ?? false)
  check("a settled message offers no actions", (await panel.locator(".act").count()) === 0)

  // Queued work is settled acceptance, with order and urgency visible.
  await page.evaluate(() => (window as any).__deliver({
    structuredContent: { view: "mail", inbox: { messages: [
      { serial: 93, type: "request", from: "peer", to: "reviewer", body: "later work",
        state: "queued", queue_rank: 2, request_priority: "high", queue_order_locked: true,
        queue_by: "reviewer", deadline: "2030-01-01T00:00:00Z" },
    ] } },
  }))
  await panel.locator('.msg[data-serial="93"] .task-count').waitFor({ timeout: 5000 })
  const queuedCard = (await panel.locator('.msg[data-serial="93"]').textContent()) ?? ""
  check("queued work renders its position, priority, deadline and ordering lock",
    queuedCard.includes("Queued #2") && queuedCard.includes("high") &&
      queuedCard.includes("2030-01-01") && queuedCard.includes("ordering locked"), queuedCard)
  check("queued acceptance does not present unanswered approval actions", (await panel.locator(".act").count()) === 0)

  // ── honest failures ─────────────────────────────────────────────────────
  // Tool refusals are MCP isError RESULTS, not rejected JSON-RPC calls.
  await page.evaluate((r) => (window as any).__deliver({
    structuredContent: {
      view: "mail",
      agent_id: r._meta["com.dibs/panel"].agent_id,
      act_token: r._meta["com.dibs/panel"].act_token,
      inbox: { messages: [{
        serial: 999999, type: "request", from: "peer",
        to: r._meta["com.dibs/panel"].agent_id,
        body: "This serial does not exist.", state: "open",
      }] },
    },
  }), boardResult)
  await panel.locator('.act[data-serial="999999"][data-act="approve"]').click()
  const refusal = panel.locator('.msg[data-serial="999999"] .action-error')
  await refusal.waitFor({ timeout: 5000 })
  const refusalText = (await refusal.textContent()) ?? ""
  check("an MCP tool refusal is shown as a refusal, never as sent",
    /refused/i.test(refusalText) && /nothing changed/i.test(refusalText),
    refusalText)
  check("the refused action remains available to correct and retry",
    (await panel.locator('.act[data-serial="999999"][data-act="approve"]').count()) === 1)

  // A mutation may succeed and the follow-up observer refresh may fail. The action
  // is still sent; calling that a send failure invites a duplicate.
  const refreshMail = textOf(await tool("send", {
    token: peer.token, to: me.agent_id, type: "request",
    body: "Refresh-failure probe", op_id: "e2e-refresh-failure", deadline_s: 600,
  }))
  const refreshedInbox = await tool("inbox", { token: me.token })
  await page.evaluate((r) => (window as any).__deliver(r), refreshedInbox)
  let blockedRefreshes = 0
  await page.route("**/rpc", async (route) => {
    const request = route.request().postDataJSON() as any
    if (request?.method === "tools/call" && request?.params?.name === "board"
        && request?.params?.arguments?.detail === true
        && request?.params?.arguments?.view === "mail") {
      blockedRefreshes++
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ error: "injected observer refresh failure" }),
      })
      return
    }
    await route.continue()
  })
  await panel.locator(
    `.act[data-serial="${refreshMail.msg_serial}"][data-act="approve"]`).click()
  const staleStatus = panel.locator(
    `.msg[data-serial="${refreshMail.msg_serial}"] .action-status.stale`)
  await staleStatus.waitFor({ timeout: 5000 })
  const staleText = (await staleStatus.textContent()) ?? ""
  check("a successful action stays sent when only mailbox refresh fails",
    /sent/i.test(staleText) && /could not refresh/i.test(staleText), staleText)
  check("the stale view cannot submit the confirmed action twice",
    (await panel.locator(`.act[data-serial="${refreshMail.msg_serial}"]`).count()) === 0)
  check("the action really reached the ledger before refresh failed",
    (await stateOf(refreshMail.msg_serial)).state === "approved")
  check("the refresh failure was actually injected", blockedRefreshes === 1,
    String(blockedRefreshes))
  await page.unrouteAll({ behavior: "wait" })
  const healedInbox = await tool("inbox", { token: me.token })
  const healedPlain = textOf(healedInbox)
  await page.evaluate((messages) => (window as any).__deliver({
    structuredContent: { inbox: { messages } },
  }), healedPlain.messages)
  const staleAfterPush = await panel.locator(
    `.msg[data-serial="${refreshMail.msg_serial}"] .action-status`)
  check("the next authoritative inbox push clears the stale refresh notice",
    (await staleAfterPush.count()) === 0,
    (await panel.locator("#pane-mail").textContent())?.slice(0, 400) ?? "")

  // ── model context ────────────────────────────────────────────────────────
  const probe2 = (await page.evaluate("window.__probe")) as any
  check("the host saw the panel's tool calls", probe2.toolCalls.length >= 3,
    `${probe2.toolCalls.length} calls`)
  // These three asserted that the panel pushed unread mail into model context,
  // carefully framed as data and honest about not starting a turn. All true,
  // and the feature was still wrong: by the Apps contract that push does not
  // wake anybody, so the mail surfaced when the HUMAN next typed, and the host
  // rendered it into their composer with every message body in it. The operator
  // reported it four times in one evening. Waking an agent belongs to the
  // lifecycle hooks; the panel shows a person their board.
  check("the panel pushes nothing into model context",
    probe2.modelContexts.length === 0,
    `pushed ${probe2.modelContexts.length}: ${JSON.stringify(probe2.modelContexts).slice(0, 200)}`)

  // A coalescing check lived here: two identical pushes while the host was
  // still accepting the first had to produce one request rather than two. It
  // was a good check of a feature that should not have existed, and it goes
  // with it. Delivering mail to a model is the lifecycle hooks' job; a panel
  // that pushes into the operator's composer is not a delivery mechanism, it is
  // a leak with a schedule.
  //
  // What replaces it is the assertion above: zero pushes, ever.

  // The host can tear the resource down cleanly; this also exercises pending
  // timer cleanup in the hand-written transport.
  await checkCompactBoard(page, boardResult, me.agent_id, check, { tool, token: me.token, peerToken: peer.token })

  const teardown = await page.evaluate(
    () => (window as any).__bridge.teardownResource({}))
  check("resource teardown is acknowledged", !!teardown && typeof teardown === "object",
    JSON.stringify(teardown))

  // ── hosts that withhold a carrier ────────────────────────────────────────
  //
  // This is the failure that shipped. Panel data travels in tool-result _meta,
  // which is where the spec puts it and which keeps the board out of model
  // context. A host that forwards none of it left the panel reading "awaiting
  // board · No agents yet" while the daemon held a full board, and nothing
  // failed anywhere: every assertion above passed, `content` carried a correct
  // summary throughout, and the only way to see it was to look at the panel.
  //
  // This check reloads first, because it is about a panel that has NOTHING.
  // Asserting against the panel built up above would pass on state it already
  // held and prove nothing, which is the exact shape of the original mistake.
  // Last in the file so the reload disturbs no earlier state.
  const freshPanel = async () => {
    await page.reload({ waitUntil: "load" })
    await page.waitForFunction("window.__ready === true", null, { timeout: 15000 })
    return page.frameLocator("#panel")
  }

  // Route one: the host proxies a tool call, so the panel fetches for itself.
  {
    const fresh = await freshPanel()
    await page.evaluate((r) => (window as any).__deliver({
      content: r.content, structuredContent: r.structuredContent,
    }), boardResult)
    const filled = await fresh.locator("#pane-board .entry").first()
      .waitFor({ timeout: 10000 }).then(() => true).catch(() => false)
    const asked = (await page.evaluate(() => (window as any).__probe.toolCalls
      .some((c: any) => c?.name === "board"))) as boolean
    check("a host that drops _meta still fills the panel: it fetches the board",
      filled && asked, `filled=${filled} asked=${asked}`)
  }

  check("no uncaught errors in the page", consoleErrors.length === 0, consoleErrors.slice(0, 2).join(" | "))
  const blobChecks = await checkBlobContent(`http://${DAEMON}/mcp`, secret)
  check("inline attachments satisfy both MCP content schemas through tools/call", blobChecks > 100,
    `${blobChecks} schema, provenance and byte-integrity checks`)
} catch (err) {
  failures++
  console.log("  \x1b[31m✗\x1b[0m threw:", err)
}

console.log(`\n${checks - failures}/${checks} checks passed`)
process.exit(failures ? 1 : 0)
