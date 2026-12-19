// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

import type { Page } from "playwright"

type Tool = (name: string, args: unknown) => Promise<any>
type Check = (label: string, passed: boolean, detail?: string) => void

// Enter through authenticated administration and the streamed board, never
// by injecting a service row into browser state or calling its renderer alone.
export async function checkServiceSenderBoard(
  page: Page, addr: string, keyed: Record<string, string>, tool: Tool, check: Check,
) {
  // Media checks leave Mail selected. Enter the actual roster UI before
  // asserting visibility: an attached row in an inactive pane proves nothing.
  await page.locator("#tab-board").click()
  await page.locator("#pane-board").waitFor({ state: "visible" })
  if (await page.locator("#tab-board").getAttribute("aria-selected") !== "true") {
    throw new Error("service board setup: roster tab is not selected")
  }
  const recipient = await tool("register", { name: "service-web-recipient", nonce: "service-web-recipient-nonce" })
  if (!recipient.agent_id || !recipient.token) throw new Error("service board setup: registration failed")
  const admin = async (path: string, input: unknown) => {
    const response = await fetch(`http://${addr}/api/admin/${path}`, {
      method: "POST", headers: { ...keyed, origin: `http://${addr}`, "content-type": "application/json" },
      body: JSON.stringify(input),
    })
    if (!response.ok) throw new Error(`service board setup: ${path} HTTP ${response.status}`)
    return response.json()
  }
  const minted = await admin("service-senders", { action: "add", name: "Web job",
    recipients: [recipient.agent_id] })
  if (!/^service-[0-9a-f]{32}$/.test(minted.service_id) || typeof minted.credential !== "string") {
    throw new Error("service board setup: mint did not return a service credential")
  }
  const row = page.locator("#pane-board").locator(`[data-service="${minted.service_id}"]`)
  await row.waitFor()
  const badge = row.locator(".badge")
  check("service mint reaches the visible streamed board",
    await badge.isVisible() && (await badge.textContent())?.trim() === "Service", await row.innerText())
  check("service row has no agent mailbox or liveness controls",
    await row.locator("[data-agent], textarea, input, select").count() === 0)
  check("service defaults to no human paging", (await row.innerText()).includes("No human paging (low/normal only)"))
  await admin("service-senders", { action: "revoke", service: minted.service_id })
  const reminted = await admin("service-senders", { action: "remint", service: minted.service_id,
    recipients: [recipient.agent_id], may_alert_human: true })
  if (reminted.service_id !== minted.service_id || typeof reminted.credential !== "string") {
    throw new Error("service board setup: remint failed")
  }
  await row.getByText("Human paging allowed (high/urgent)", { exact: true }).waitFor()
  check("explicit paging grant reaches the streamed board", true)
  await admin("prune", { agent: recipient.agent_id })
  await row.getByText("stale grant", { exact: true }).waitFor()
  check("service board reports a stale recipient before any send",
    (await row.innerText()).includes("revoke and re-mint"))
  await admin("service-senders", { action: "revoke", service: minted.service_id })
  await row.getByText("revoked", { exact: true }).waitFor()
  check("service revocation reaches its distinct board row", (await row.innerText()).includes("revoked"))
}
