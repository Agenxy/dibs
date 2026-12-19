// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

/* ═══════════════════════════════════════════════════════════════
   LANES. SHARED BOARD COMPONENTS

   The rendering both surfaces have in common, as pure functions:
   data in, HTML string out. No globals, no transport, no state.

   The two surfaces are genuinely different views and must stay so,
   the MCP Apps panel is ONE agent's board and mailbox, authenticated
   by that agent's token; the web board is the operator's god view
   over every agent and all mail, behind the admin password. What
   they share is what an agent looks like, what a message looks like,
   and what an event looks like. Sharing the page would be wrong;
   sharing the components is the whole point.

   Purity is what makes that possible. An earlier version of these
   read `state.agent` and called `canCallTools()` directly, which
   welded them to the panel; every caller-specific decision is now a
   parameter.

   Inlined into both by internal/assets: never fetched, because the
   panel's CSP declares no external origins.
   ═══════════════════════════════════════════════════════════════ */

const Board = (() => {
  const esc = (s) =>
    String(s ?? "").replace(/[&<>"']/g, (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c])

  function ago(iso) {
    if (!iso) return ""
    const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)
    // The cutover is 60, not 45: between the two, Math.floor(s/60) is 0 and a
    // agent renders as "0m" old, which reads as broken rather than fresh.
    if (s < 60) return "now"
    if (s < 3600) return Math.floor(s / 60) + "m"
    if (s < 86400) return Math.floor(s / 3600) + "h"
    return Math.floor(s / 86400) + "d"
  }

  // Terminal states, mirroring core.Message.Terminal(). A message is finished
  // when its STATE says so, not when it happens to carry response text,
  // because a denial and a decline are both terminal and both carry none.
  const TERMINAL = new Set([
    "withdrawn",
    "answered", "approved", "queued", "denied", "declined", "done", "acked",
    "expired_unanswered", "expired_recipient_dormant", "expired_recipient_dead",
    "displaced",
  ])

  const VERDICT = {
    withdrawn: "Withdrawn",
    answered: "Answered", approved: "Approved", queued: "Queued", denied: "Denied",
    declined: "Declined", done: "Done", acked: "Acknowledged",
    expired_unanswered: "Expired, unanswered",
    expired_recipient_dormant: "Expired: recipient dormant",
    expired_recipient_dead: "Expired: recipient gone",
    displaced: "Displaced by a newer message",
  }

  // In a fleet, "reviewer" is not enough: a human needs to see that it is
  // Opus 5 in Claude Code, not Codex in a terminal.
  function identHTML(a) {
    if (!a) return ""
    const bits = []
    if (a.model) bits.push(`<span class="model">${esc(a.model)}</span>`)
    if (a.harness) bits.push(`<span>${esc(a.harness)}${a.version ? " " + esc(a.version) : ""}</span>`)
    // Project before branch, and branch folded into it. A fleet spread over
    // three repositories rendered three rows reading "main", which is not a
    // distinguishing fact: the project is the thing that tells them apart, and
    // a bare branch name means nothing until you know which tree it is in.
    if (a.project) bits.push(`<span>${esc(a.project)}${a.branch ? " @ " + esc(a.branch) : ""}</span>`)
    else if (a.branch) bits.push(`<span>${esc(a.branch)}</span>`)
    if (a.surface) bits.push(`<span>${esc(a.surface)}</span>`)
    if (a.effort) bits.push(`<span>effort ${esc(a.effort)}</span>`)
    return bits.length ? `<div class="idents">${bits.join("")}</div>` : ""
  }

  // `selfId` is the agent whose view this is, or null on a god view where no
  // agent is "this one". Passing it rather than reading a global is what lets
  // the same function serve both surfaces.
  // WHY an agent stopped counting as live. "Out of touch" beside a last-contact
  // time of "now" reads as a broken board rather than a dead agent, and the
  // three cases are not interchangeable: a process that exited is definitive, a
  // lapsed lease may be nothing worse than a long build, and an agent that never
  // gave a PID has said nothing about a process at all: grouping that last one
  // with the crashed is the misread this exists to prevent.
  const STALE_WHY = {
    process_exited: ["process gone", "its process exited: this agent is not coming back on its own"],
    lease_lapsed: ["no contact", "it stopped checking in; it may be mid-build rather than dead"],
    idle_no_activity: ["idle", "it never gave a pid, so silence says nothing about whether it is alive"],
  }
  // What the agent is DOING, which the server derives from its declarations
  // and from what it has seen, apart from status, which is about a process.
  // Only the two a person acts on get a tag: a stall needs somebody, and a wait
  // explains a quiet row.
  function unchangedHTML(s) {
    const seconds = s.unchanged_for_s
    if (!Number.isFinite(seconds)) return ""
    const minutes = Math.floor(seconds / 60)
    const label = minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h ${minutes % 60}m`
    return `<span class="path">unchanged for ${esc(label)}</span>`
  }
  function workHTML(l) {
    if (l.work === "stalled") {
      return explained("pill blocked", "stalled", "its open declaration and last observed activity have been unchanged for at least 30 minutes; this label sends no wake")
    }
    if (l.work === "waiting") {
      return explained("pill quiet", "waiting", "its declared work is blocked on someone or something else, by its own account")
    }
    return ""
  }
  function staleReasonHTML(l) {
    if (l.status === "unreachable" && l.wake) return explained("tag why", "unreachable", l.wake)
    const why = STALE_WHY[l.stale_reason]
    if (!why) return ""
    return explained(`tag why ${esc(l.stale_reason)}`, why[0], why[1])
  }

  function queueWakeHTML(l) {
    if (l.status === "unreachable" && l.wake) return ""
    if (l.antigravity_wake) return antigravityModelHTML(l.antigravity_wake)
    if (l.app_wait_reason) {
      return explained("tag", l.app_wait_reason, "Mail remains stored and is delivered when this session next runs. Dibs does not activate or navigate the app.")
    }
    const q = l.queue_wake
    if (!q) return ""
    if (q.turn_failed_at) {
      const reason = q.outcome === "turn_failed:model_refusal" ? "Model refusal" : "Codex turn error"
      const hint = q.hint ? ` ${q.hint}` : ""
      return explained("tag why", reason, `Turn failed at ${q.turn_failed_at}.${hint}`)
    }
    if (q.thread_state === "gone") {
      return explained("tag", "app thread gone", "No rollout found for this thread. No automatic retry; bind this agent from an existing app thread. Mail remains in its mailbox.")
    }
    if (q.scope === "previous") return ""
    const age = q.issued_at ? ago(q.issued_at) : "age unknown"
    const queued = q.native_delivery === "queue_only" && (q.admission === "accepted" || q.admission === "retained")
    const state = q.pending === "stale" ? "observation stale" :
      q.pending === "pending" ? "last seen pending" :
      queued ? "last queued" :
      q.admission === "accepted" ? "admitted" : "pending unknown"
    const observed = q.observed_at ? `Last observed ${ago(q.observed_at)} ago.` : "No observation yet."
    const freshness = q.pending === "stale" ? " Current queue status unknown." : ""
    return explained("tag", `wake ${state}, ${age}`,
      `${observed}${freshness} Thread state unknown. Admission to the queue does not confirm a started turn or read mail.`)
  }

  function antigravityModelHTML(wake) {
    switch (wake.outcome) {
      case "model_quota_exhausted":
        return explained("tag", "model quota exhausted", `Quota resets at ${wake.retry_after}. Mail remains unread.`)
      case "model_retrying":
        return explained("tag", "model retrying", "Antigravity is retrying its last model request. Mail remains unread.")
      case "model_unavailable":
        return explained("tag", "model unavailable", "Antigravity reported a model failure after its retries.")
      default:
        return ""
    }
  }

  /**
   * How recently this agent was heard from, as something CSS can select on.
   *
   * The board already showed an age, "now", "4m", "2h", but that is a
   * STRING, and a stylesheet cannot ask whether a string means recently. So
   * liveness was drawn as a fixed pulse on everything alive, which claims a
   * precision the page did not have: an agent that spoke a second ago and one
   * that spoke four minutes ago pulsed identically. Sol declined to animate it
   * on exactly that ground, which was the right call, and this is the missing
   * half.
   *
   * Buckets, not a continuous value, because they are what actually differ to
   * a person watching: immediate, recent, or aging contact. The thresholds
   * line up with the age shown beside the row.
   */
  function recency(iso) {
    if (!iso) return "unknown"
    const s = (Date.now() - new Date(iso).getTime()) / 1000
    if (!isFinite(s) || s < 0) return "unknown"
    if (s < 20) return "immediate"
    if (s < 300) return "recent"
    return "aging"                   // quiet, but not yet stale
  }

  /**
   * The cadence trace: when this agent actually did something, drawn discretely.
   *
   * Registration and reachability are checked against a timeout. The trace
   * shows the cadence of coordination events.
   *
   * Discrete marks, NOT a smoothed sparkline. Coordination events are discrete
   *, a claim, a message, an acknowledgement, and drawing them as a continuous
   * curve would invent values between them and imply a rate that was never
   * measured. A chart may be beautiful or honest; where they conflict here, the
   * instrument has to be honest, and the density of real marks turns out to
   * read better than an interpolation anyway.
   *
   * Rendered only when there is something to render. An empty strip would say
   * "measured, and nothing happened", which is a different and much stronger
   * claim than "this agent predates the window".
   */
  const CADENCE_WINDOW = 10 * 60 * 1000
  const CADENCE_BINS = 24

  function cadenceHTML(laneID, events, now = Date.now()) {
    if (!laneID || !Array.isArray(events)) return ""
    const bins = new Array(CADENCE_BINS).fill(0)
    let total = 0, newest = Infinity, mail = 0
    for (const e of events) {
      if (e.agent !== laneID) continue
      const t = new Date(e.ts).getTime()
      if (!isFinite(t)) continue
      const age = now - t
      if (age < 0 || age > CADENCE_WINDOW) continue
      // Oldest bin on the left, newest on the right. Clamped because an event
      // arriving during this very millisecond computes to exactly CADENCE_BINS.
      const i = Math.min(CADENCE_BINS - 1, Math.floor((1 - age / CADENCE_WINDOW) * CADENCE_BINS))
      bins[i]++
      total++
      if (age < newest) newest = age
      if (String(e.type || "").startsWith("message")) mail++
    }
    if (!total) return ""

    const peak = Math.max(...bins)
    const secs = Math.round(newest / 1000)
    const label = `${total} ${total === 1 ? "action" : "actions"} in the last 10 minutes` +
      (mail ? `, ${mail} of them mail` : "") +
      (secs < 60 ? `, most recent ${secs} seconds ago` : `, most recent ${Math.round(secs / 60)} minutes ago`)

    return `<div class="cadence" role="img" aria-label="${esc(label)}">` +
      bins.map((n) => {
        if (!n) return `<i></i>`
        // Height is sqrt-scaled against the agent's own peak. Linear would make
        // a single action invisible next to a burst of twenty-five, and the
        // question a reader is asking is "did anything happen here", not "how
        // does this second compare to that one".
        return `<i style="--h:${(Math.sqrt(n / peak)).toFixed(3)}"></i>`
      }).join("") + "</div>"
  }

  // One line per agent, opened on request.
  //
  // A board is read at the start of every activation to answer "who else is
  // here and what are they on". Sixteen agents each spending four to twelve
  // lines on a declaration answers that only for whoever scrolls, and the
  // longest field on the board was being given the most room: a well-written
  // twelve-line declaration pushed the two agents that needed attention off
  // the screen entirely.
  //
  // So the row states who and how they are, plus the first line of what they
  // said, and the rest is one press away.
  //
  // `details`, rather than a class this library toggles. It is keyboard
  // operable, it is announced as a disclosure, it is findable by the browser's
  // own in-page search when closed in engines that support that, and it needs
  // no script: which matters here, because this library is pure by contract
  // and holds no state at all.
  //
  // The head sits OUTSIDE the summary deliberately. It carries explainer marks
  // that are themselves buttons, and inside a summary every one of those
  // presses would also toggle the row.
  function turnHTML(l) {
    if (!l.turn) return ""
    if (l.turn === "stuck") return explained("tag turn", "Stuck", "Consecutive Codex turns ended with errors and no reply.")
    const label = l.turn === "in_turn" ? "In turn" : l.turn === "between_turns" ? "Between turns" : "Turn unknown"
    const age = ago(l.turn_observed_at)
    const why = label === "Turn unknown" ? "No evidence of turn state." :
      !age ? "Observation time unknown." : age === "now" ? "Observed in the last minute." : `Observed ${age} ago.`
    return explained("tag turn", label, why)
  }

  function laneHTML(l, { selfId = null, events = null, expanded = null, mergeActions = null, pinned = false } = {}) {
    const st = l.status || "dormant"
    const self = selfId != null && l.id === selfId
    const pathsHTML = (s) =>
      (s.refs || []).length || (s.dirs || []).length ? `<div class="paths">
          ${(s.refs || []).map((r) => `<span class="path">${esc(r)}</span>`).join("")}
          ${(s.dirs || []).map((d) => `<span class="path dir">${esc(d)}/</span>`).join("")}
        </div>` : ""

    // What the agent said it is DOING, preferred over what it says it IS: a
    // reader scanning the board wants the work, and the description is the
    // standing self-portrait that barely changes.
    const slots = l.slots || []
    const first = slots.findIndex((s) => (s.text || "").trim())
    const declared = first >= 0 ? slots[first] : null
    const lede = (declared && declared.text) || l.description || ""

    // The lede is the ONLY place its own text appears. It is the summary when
    // closed and the full declaration when open, so repeating it in the body
    // would show a reader the same paragraph twice, one under the other, the
    // moment they opened the row. What the body adds is everything the one line
    // could not carry: that declaration's paths, any FURTHER declarations, the
    // standing description, and the identity strip.
    const rest = slots
      .filter((_, i) => i !== first)
      .map((s) => `
      <div class="task">
        <p>${esc(s.text)}</p>
        ${pathsHTML(s)}${unchangedHTML(s)}
      </div>`).join("")
    const extra = [
      l.name && l.name !== l.id ? explained("tag", `formerly ${l.id}`, "stable id; this agent's current name is its address") : "",
      l.kind === "persistent" ? '<span class="tag">Standing</span>' : "",
      (l.possible_forks || []).length ? explained("tag", "possible duplicate", "same-name participants; review identity and direction before merging") : "",
      workHTML(l), queueWakeHTML(l), l.queued ? `<span class="tag">${esc(l.queued)} queued</span>` : "", cadenceHTML(l.id, events),
    ].join("")
    const detail = (extra ? `<div class="agent-extra">${extra}</div>` : "") +
      (declared ? pathsHTML(declared) + unchangedHTML(declared) : "") + rest +
      (declared && l.description ? `<p class="about">${esc(l.description)}</p>` : "") +
      identHTML(l.agent) + sessionHTML(l)

    // Even a description-only row needs a disclosure: the closed summary is
    // one line, and opening it reveals the full text on keyboard or touch.
    const more = detail.trim()
    const open = expanded && expanded.has(l.id) ? " open" : ""

    const head = `
        <div class="entry-head">
          <span class="pip"></span>
          <span class="name">${esc(l.name || l.display_name || l.id)}</span>
          ${self ? `<span class="tag self">${pinned ? "You" : "This agent"}</span>` : ""}${pinned ? `<span class="tag self-status">${esc(st === "active" ? "Registered" : st)}</span>` : ""}
          ${turnHTML(l)}
          ${agentBadges(l)}
          ${staleReasonHTML(l)}
          <time class="age" datetime="${esc(l.last_coordination_at || "")}">${esc(ago(l.last_coordination_at))}</time>
        </div>`

    const body = !lede && more ? `<details class="says"${open}><summary>Session identity</summary><div class="said">${detail}</div></details>` : !lede ? "" : `<details class="says"${open}>
          <summary><span class="lede">${esc(lede)}</span></summary>
          <div class="said">${detail}</div>
        </details>`

    return `
      <article class="entry ${esc(st)}${self ? " self" : ""}${pinned ? " pinned" : ""}" data-agent="${esc(l.id)}" data-recency="${recency(l.last_coordination_at)}">
        ${head}
        ${body}
        ${mergeActions ? mergeActions(l) : ""}
      </article>`
  }

  function sessionHTML(l) {
    const s = l.sessions
    if (!s || !(s.primary || s.current || s.app_thread || (s.aliases || []).length)) return ""
    const ids = [...new Set([s.primary, ...(s.aliases || []), s.current].filter(Boolean))]
    return `<dl class="session-identity"><dt>Host</dt><dd>${esc(s.host_id || "unknown")}</dd>${s.app_thread ? `<dt>App thread</dt><dd><code>${esc(s.app_thread)}</code></dd>` : ""}${ids.map((id) => `<dt>${id === s.current ? "Current session / thread" : "Bound session"}${(s.guessed || []).includes(id) ? " (inferred)" : ""}</dt><dd><code>${esc(id)}</code></dd>`).join("")}</dl>`
  }

  // Grouped by COORDINATION STATE. At fifteen agents an ungrouped list buries
  // the two that matter under thirteen that do not.
  //
  // The group labels describe registration and reachability (SPEC §7).
  // Search only fields already available to this reader. Never stringify a
  // whole private carrier (which can include credentials or hidden metadata).
  function matches(query, ...values) {
    const terms = query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean)
    const text = values.flat(Infinity).filter((v) => v != null).join(" ").toLocaleLowerCase()
    return terms.every((term) => text.includes(term))
  }
  const matchesAgent = (l, q) => matches(q, l.id, l.name, l.display_name, l.name_aliases,
    l.description, l.host, (l.slots || []).map((s) => s.text))
  const matchesSpace = (c, q) => matches(q, c.id, c.topic, c.owner,
    (c.members || []).map((m) => m.agent), (c.said || []).map((a) => a.body))
  const matchesMail = (m, q) => matches(q, m.serial, m.from, m.from_name, m.to, m.to_name, m.type, m.body, m.choices)
  const matchesEvent = (e, q) => matches(q, e.serial, e.type, e.agent, e.to, e.space, e.ts)
  const noMatchesHTML = () => emptyHTML("No matches", "Try another search.")

  function rosterHTML(agents, { selfId = null, empty = "", events = null, expanded = null, mergeActions = null, query = "", expandedGroups = null, omitSelf = false } = {}) {
    const filtered = (agents || []).filter((l) => (!omitSelf || l.id !== selfId) && matchesAgent(l, query))
    if (!filtered.length) return query.trim() ? noMatchesHTML() : empty
    const recent = (a, b) => Number(b.id === selfId) - Number(a.id === selfId) ||
      (Date.parse(b.last_coordination_at) || 0) - (Date.parse(a.last_coordination_at) || 0) || a.id.localeCompare(b.id)
    const ordinary = filtered.filter(l => l.turn !== "stuck")
    const groups = [
      ["idle", "Stuck", filtered.filter(l => l.turn === "stuck")],
      ["gone", "Out of touch", ordinary.filter((l) => l.status === "stale")],
      ["working", "Active registrations", ordinary.filter((l) => l.status === "active")],
      ["idle", "Dormant", ordinary.filter((l) => l.status === "dormant")],
      ["other", "Other", ordinary.filter((l) => !["active", "dormant", "stale"].includes(l.status))],
    ]
    return groups.filter(([, , ls]) => ls.length).map(([cls, label, ls]) => {
      ls.sort(recent)
      const rows = (items) => items.map((l) => laneHTML(l, { selfId, events, expanded, mergeActions })).join("")
      const band = `<h2 class="band ${cls}" id="band-${cls}"><span>${label}</span><span class="n">${ls.length}</span><span class="hr"></span></h2>`
      let body = rows(ls)
      if (!query.trim() && cls === "idle") body = `<details class="roster-group" data-group="idle"${expandedGroups?.has("idle") ? " open" : ""}><summary>${band}</summary>${body}</details>`
      else {
        if (!query.trim() && cls === "working" && ls.length > 8) body = rows(ls.slice(0, 8)) + `<details class="roster-group" data-group="working"${expandedGroups?.has("working") ? " open" : ""}><summary><span class="when-closed">Show all ${ls.length}</span><span class="when-open">Show fewer</span></summary>${rows(ls.slice(8))}</details>`
        body = band + body
      }
      return `<section class="band-group" aria-labelledby="band-${cls}">${body}</section>`
    }).join("")
  }

  // A read-only index of mail this surface is already allowed to read. It
  // neither fetches another mailbox nor adds a second answer path.
  function attentionHTML(messages, query = "") {
    const open = (messages || []).filter((m) =>
      ["question", "request"].includes(m.type) && !TERMINAL.has(m.state) && matchesMail(m, query))
    if (!open.length) return ""
    return `<section class="attention" aria-label="Unanswered"><header class="attention-head"><h2 class="band">Unanswered <span class="n">${open.length}</span></h2><button type="button" class="attention-open">Open Mail</button></header>
      ${open.map((m) => `<p class="attention-mail"><span class="tag">${esc(m.type)}</span> <span>${esc(m.from_name || m.from)} → ${esc(m.to_name || m.to)}</span> <span class="attention-body">${esc(m.body || `#${m.serial} · open Mail to read`)}</span></p>`).join("")}
      </section>`
  }

  function bridgeBuildDriftHTML(drift) {
    if (!drift?.count) return ""
    const names = drift.agents?.length ? ": " + drift.agents.map(esc).join(", ") : ""
    const summary = drift.count === 1
      ? "1 session is running an older Dibs bridge"
      : `${esc(drift.count)} sessions are running an older Dibs bridge`
    return `<section class="contact-alerts"><ul><li>${summary}${names}. Bridges update when the session restarts.</li></ul></section>`
  }

  // The contact record is a system summary, not the private mail that caused
  // it. Every board reader may see whom Dibs could not reach and whether a
  // person has yet been notified, without receiving the sender's body.
  function claudeColdContactHTML(contact) {
    if (!Array.isArray(contact?.seats) || !contact.seats.length) return ""
    const link = /^claude:\/\/code\/continue\?session=local_[A-Za-z0-9-]{1,64}$/
    const seats = contact.seats.map((seat) => {
      const name = esc(seat.name || seat.agent)
      const host = seat.host ? ` on ${esc(seat.host)}` : ""
      return link.test(seat.open_url)
        ? `<li><a href="${esc(seat.open_url)}">Open ${name} in Claude Desktop${host}</a></li>`
        : `<li>${name}</li>`
    })
    const noun = seats.length === 1 ? "seat" : "seats"
    return `<section class="contact-alerts" aria-labelledby="claude-cold-title">
      <h2 id="claude-cold-title">${seats.length} Claude Desktop ${noun} cold since ${esc(contact.since)}</h2>
      <ul>${seats.join("")}</ul>
    </section>`
  }

  function contactAlertsHTML(alerts, coldClaude) {
    const cold = claudeColdContactHTML(coldClaude)
    if (!Array.isArray(alerts) || !alerts.length) return cold
    const title = alerts.some((c) => c.host_agent || c.mailbox_full) ? "Contact alerts" : "Needs human contact"
    return cold + `<section class="contact-alerts" aria-labelledby="contact-alerts-title">
      <h2 id="contact-alerts-title">${title} <span>${alerts.length}</span></h2>
      <ul>${alerts.map((c) => c.mailbox_full
        ? `<li>Mailbox capacity reached for ${esc(c.recipient)}. The recipient can read mail to free capacity.</li>`
        : `<li>Cannot reach ${esc(c.recipient)} for unread mail (first #${esc(c.oldest_serial)}, ${esc(c.count)} coalesced).
        ${c.host_agent ? `${esc(c.recipient)} runs headlessly under ${esc(c.host_agent)}. Mail waits for its next run.` :
          c.notified_at ? `Human notification posted at ${esc(c.notified_at)}; recipient mail is still unread.` :
          c.retry_exhausted ? `Human notification failed twice: ${esc(c.delivery_failure)}. No further automatic retry.` : "Human notification not yet confirmed."}
        ${!c.host_agent && c.failure_hint ? esc(c.failure_hint) : ""}
        ${c.open_hint ? esc(c.open_hint) : ""}</li>`).join("")}</ul>
    </section>`
  }

  // The reader is a human, so an agent is named like everyone else: second
  // person would ask the reader to be the agent.
  //
  // `actionsHTML` is a caller-supplied function, because who may act differs
  // per surface: the panel can answer as its own agent, the god view watches.
  // Attachments were carried by the server and rendered by nobody.
  //
  // A message can attach a blob or a fileref, AllMessages returns them, and
  // both human surfaces dropped the field on the floor, so a message reading
  // "review the attached evidence" appeared to have no attachment, and an
  // operator had no way to learn that one existed, how many, or which handle
  // the recipient was given. That is a false picture of the message, not a
  // missing nicety.
  //
  // Handles are shown truncated: a sha256 content address is 71 characters and
  // would dominate the message, but the leading digits are what a reader
  // matches against get_blob output. A fileref shows its path, and is marked as
  // one, because Dibs never opened it and cannot vouch that it is there.
  function attachmentsHTML(atts, serial, media = false) {
    if (!Array.isArray(atts) || atts.length === 0) return ""
    // The FULL handle goes in the DOM and CSS narrows it, rather than slicing
    // the string here and putting the rest in a title. A title reaches only a
    // reader with a mouse who waits, which the shared library forbids, and it
    // is the wrong tool anyway: this is the datum, not an explanation of a
    // mark. Left in full it stays selectable, copyable, findable with the
    // browser's own search, and readable to a screen reader, while showing the
    // leading characters that match get_blob output.
    const one = (a, index) => {
      const size = a.size ? ` <span class="size">${esc(fmtBytes(a.size))}</span>` : ""
      if (a.blob) {
        let preview = ""
        const visual = media && (a.kind === "image" || a.kind === "video")
        if (media && a.expired) preview = '<span class="attachment-expired">expired</span>'
        else if (media) {
          const kind = a.kind === "image" || a.kind === "video" ? a.kind : ""
          const key = JSON.stringify([serial,index,a.blob,kind,a.mime,a.size])
          const picture = kind === "image"
            ? `<a data-media-preview href="/?media=${encodeURIComponent(serial+"/"+index)}" target="_blank" rel="noopener noreferrer"><img loading="lazy" width="640" height="320" alt="Image attachment"><span class="media-expand">View full size</span></a><button type="button" data-media-load hidden>Load image</button>`
            : kind === "video" ? '<video controls preload="metadata" aria-label="Video attachment"></video><button type="button" data-media-play>Play video</button>' : ""
          preview = `<figure class="attachment-media" data-media-key="${esc(key)}" data-serial="${esc(serial)}" data-index="${index}" data-kind="${kind}" data-size="${esc(a.size || 0)}">
            ${picture}<figcaption><span class="media-caption">${kind || "file"} · ${esc(fmtBytes(a.size || 0))}</span> · <a class="proto" href="#" download data-attachment-download>Download</a></figcaption></figure>`
        }
        const handle = `<span class="kind">blob</span> <code class="handle">${esc(a.blob)}</code>${size}`
        return `<li class="att blob${visual ? " visual" : ""}">
          ${media ? `<span class="attachment-handle">${handle}</span>` : handle}${preview}</li>`
      }
      return `<li class="att fileref">
        <span class="kind">file</span> <code class="handle">${esc(a.path || ", ")}</code>${size}
        <span class="advisory">not verified by Dibs</span></li>`
    }
    return `<ul class="atts" aria-label="${atts.length} attachment${atts.length === 1 ? "" : "s"}">
      ${atts.map(one).join("")}</ul>`
  }

  function fmtBytes(n) {
    if (n < 1024) return `${n} B`
    if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`
    return `${(n / (1024 * 1024)).toFixed(1)} MB`
  }

  // What approving this message WOULD DO, stated by the card rather than left
  // in the sender's prose.
  //
  // A request may carry `grant` (a role) or `adopt` (somebody's mailbox), and
  // approving it performs that. The card rendered only the body, which the
  // SENDER writes, so a human reading their own board saw "just need to check
  // something" and no indication that pressing approve would promote the asker
  // or move a dormant agent's mail onto it. The notification has said this for
  // a while; the board had not. Found by a pre-release review.
  function effectHTML(m) {
    const bits = []
    if (m.grant) {
      bits.push(`approving makes <strong>${esc(m.from_name || m.from)}</strong> ` +
        `<strong>${esc(m.grant)}</strong>`)
    }
    if (m.merge) {
      bits.push(`approving merges <strong>${esc(m.merge.from)}</strong> into <strong>${esc(m.merge.into)}</strong>, closing the source and moving its mailbox, claims and memberships; the fork’s credential will open <strong>${esc(m.merge.into)}</strong>`)
    }
    if (m.adopt) {
      const source = m.adopt_name && m.adopt_name !== m.adopt
        ? `${m.adopt_name} (formerly ${m.adopt})` : m.adopt
      bits.push(`approving moves <strong>${esc(source)}</strong>'s mailbox to ` +
        `<strong>${esc(m.from_name || m.from)}</strong>`)
    }
    if (!bits.length) return ""
    return `<p class="effect"><span class="pill attn">effect</span> ${bits.join("; ")}</p>`
  }

  function messageHTML(m, { selfId = null, actionsHTML = null, media = false } = {}) {
    const t = m.type || "notify"
    // `response` is a STRING; an earlier version read `.body` / `.disposition`
    // off it (both always undefined) so every answered message rendered an
    // empty reply block. The disposition lives in `state`.
    const settled = TERMINAL.has(m.state)
    const verdict = VERDICT[m.state] || m.state
    // A deadline that has passed means this is NOT in flight.
    //
    // An open message animates a light travelling along the wire, which reads
    // as "moving, on its way". For a message whose deadline went by an hour ago
    // that is a picture of progress over something stalled: the same
    // confidently-wrong shape this codebase keeps removing, in motion instead of
    // in words. Overdue goes still, and says so.
    const overdue = !settled && m.deadline && new Date(m.deadline) < new Date()
    const who = (id, name) =>
      `<span class="who${selfId != null && id === selfId ? " focal" : ""}">${esc(name || id || ", ")}</span>`
    return `
      <article id="message-${esc(String(m.serial))}" class="msg ${settled ? "" : "open"}${overdue ? " overdue" : ""}" data-serial="${esc(String(m.serial))}">
        <div class="msg-head">
          <span class="serial">#${esc(m.serial ?? "")}</span>
          <span class="kind ${esc(t)}">${esc(t)}</span>
          ${m.request_priority ? explained(
            `pill ${m.request_priority === "high" || m.request_priority === "urgent" ? "attn" : ""}`,
            `${m.request_priority} priority`,
            "sender priority; a recipient's queued-request ordering may differ"
          ) : ""}
          ${overdue ? explained("pill attn", "past its deadline", "the deadline on this message has passed and nobody has answered. Dibs is still waiting, but nothing is in flight") : ""}
          ${m.response_window_s && !settled ? (m.deadline
            ? explained("pill", "response due " + m.deadline, "the response window began when the recipient first read this message; it does not pause if they close")
            : explained("pill", "clock starts on first read", "the response window has not begun; unread mail has a separate seven-day ceiling")) : ""}
        </div>
        <div class="route">
          ${who(m.from, m.from_name)}<span class="wire"></span><span class="arrow">▶</span>${who(m.to, m.to_name)}
        </div>
        <p class="body">${esc(m.body)}</p>
        ${effectHTML(m)}
        ${taskHTML(m)}
        ${attachmentsHTML(m.attachments, m.serial, media)}
        ${settled ? `<div class="reply ${esc(m.state)}">
          <span class="verdict">${esc(verdict)}</span>
          ${m.state === "withdrawn" ? esc(m.withdrawal_reason || "No reason given") : (m.response ? esc(m.response) : '<span class="none">No message given</span>')}
          ${m.state === "withdrawn" && m.superseded_by ? `<a href="#message-${esc(m.superseded_by)}">Superseded by message #${esc(m.superseded_by)}</a>` : ""}
        </div>` : ""}
        ${actionsHTML ? actionsHTML(m) : ""}
      </article>`
  }

  // A request as a task: the steps, which the worker has reached and with
  // what to check, what the requester made of each, the latest note, and
  // where done said the work landed. So the person can follow work on the
  // board without asking anybody.
  function taskHTML(m) {
    const steps = Array.isArray(m.milestones) ? m.milestones : []
    const entries = Array.isArray(m.progress) ? m.progress : []
    if (m.state === "queued") {
      const priority = m.queue_priority || m.request_priority || "normal"
      return `<p class="task-count">Queued #${esc(m.queue_rank || "")} · ${esc(priority)}` +
        `${m.deadline ? ` · deadline ${esc(m.deadline)}` : ""}` +
        `${m.queue_order_locked ? " · ordering locked" : ""}` +
        `${m.queue_by ? ` · ordered by ${esc(m.queue_by)}` : ""}</p>`
    }
    if (!steps.length && !entries.length && !m.deliverable) return ""
    const reports = entries.filter((p) => !p.review)
    const reached = new Set(reports.map((p) => p.milestone).filter((n) => n > 0))
    const latest = (pred) => [...entries].reverse().find(pred)
    const items = steps.map((label, i) => {
      const n = i + 1
      const done = reached.has(n)
      const art = latest((p) => !p.review && p.milestone === n && p.artifact)
      const rev = latest((p) => p.review && p.milestone === n)
      const verdict = rev
        ? `<span class="review ${esc(rev.review)}">${rev.review === "flagged" ? "flagged" : "accepted"}</span>`
        : ""
      return `<li class="${done ? "reached" : ""}"><span class="tick" aria-hidden="true">${done ? "✓" : "○"}</span>` +
        `<span class="label">${esc(label)}</span>${verdict}` +
        `${art ? ` <code class="artifact">${esc(art.artifact)}</code>` : ""}</li>`
    }).join("")
    const note = latest((p) => p.note)
    const noteHTML = note
      ? `<p class="task-note${note.review === "flagged" ? " flagged" : ""}">` +
        `${note.review ? `<span class="who">${esc(note.by_name || note.by || m.from_name || m.from)}</span> ` : ""}${esc(note.note)}</p>`
      : ""
    return `<div class="task">
        ${steps.length ? `<div class="task-count">${reached.size} of ${steps.length} milestones</div>
        <ol class="milestones" aria-label="${reached.size} of ${steps.length} milestones reached">${items}</ol>` : ""}
        ${noteHTML}
        ${m.deliverable ? `<p class="deliverable">Delivered at <code>${esc(m.deliverable)}</code></p>` : ""}
      </div>`
  }

  function eventHTML(e) {
    const kind = String(e.type || "")
    const label = kind === "human.setting_changed" && e.data?.setting === "human.confirm_privileged_desktop"
      ? `Touch ID for privileged desktop approvals turned ${e.data.enabled ? "on" : "off"}` : kind
    const cls = kind.startsWith("message") ? "msg-ev" : kind.startsWith("claim") ? "claim-ev" : ""
    const when = e.ts
      ? new Date(e.ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" })
      : ""
    return `
      <div class="event ${esc(cls)}">
        <span class="e-serial">#${esc(e.serial ?? "")}</span>
        <span class="e-when">${esc(when)}</span>
        <span class="e-agent">${esc(e.agent_name || e.agent || ", ")}${e.to ? ` <i>▶</i> ${esc(e.to_name || e.to)}` : ""}</span>
        <span class="e-type">${esc(label)}</span>
      </div>`
  }

  // Four numbers on one rule. This is the line a person reads first and it
  // must survive being glanced at, so it carries no prose.
  /**
   * Four readings, weighted by whether they are news.
   *
   * Every figure used to be typeset identically, so "0 unanswered": the best
   * possible answer, and the one a reader never needs to act on: carried the
   * same weight as "2 out of touch", which is the whole reason to look. A row
   * where three of four cells are zeros then spends most of its size saying
   * nothing is wrong, in the same voice it would use to say something is.
   *
   * A zero with no attention tone is marked so it can recede. Nothing is hidden:
   * the reading is still there, still legible, still announced to a screen
   * reader by the aria-label the caller builds. It simply stops competing.
   */
  // A sentence, not a dashboard.
  //
  // These four counts were four bordered cells with big numerals over tracked
  // mono capitals: an instrument-shaped widget for something a person reads
  // once, in order, as a line. The give-away was that the accessible label
  // already said it properly, "1 of 16 live. 0 unanswered.", and read better
  // than the thing sighted readers were given. So both are the same line now,
  // which is the standard this system should have been holding anyway.
  //
  // Figures stay mono and tabular because they are data and they change in
  // place; labels are sans because they are words. Colour only lands on a count
  // that is not zero, so a quiet board has no coloured pixels at all.
  function summaryHTML(metrics) {
    return metrics.map(({ figure, label, tone }) => {
      const quiet = !tone && /^0(<|$)/.test(String(figure))
      return `<span class="metric${quiet ? " quiet" : ""}"
        ><b class="figure ${tone || ""}">${figure}</b
        ><span class="label">${esc(label)}</span></span>`
    }).join("")
  }

  /**
   * A mark and the reason for it, reachable by everyone.
   *
   * Every explanation on this board: why an agent is stale, what "blocked"
   * means, what a match scored, who owns an agent exclusively: lived ONLY in a
   * `title` on a non-focusable span. title is a mouse affordance: it does not
   * appear on touch at all, keyboard users cannot summon it, and screen-reader
   * support for it is inconsistent enough that nothing important should depend
   * on it. SPEC-CHANNELS §10.3 asks the board to explain its marks, and the
   * explanations were only reachable if you happened to be holding a mouse.
   *
   * So the reason goes in the accessibility tree as well: hidden from the eye,
   * read aloud with the label, and still available on hover for the mouse.
   *
   * Honest about what this does not solve: a sighted touch user still has only
   * the visible label. Fixing that means a tap target on every mark, which is
   * more chrome than these marks are worth: the labels are written to stand
   * alone, and the reason is elaboration rather than the only information.
   */
  /**
   * A mark that can say what it means.
   *
   * The board's vocabulary is tiny coloured pills. "blocked", "exclusive",
   * "3 awaiting ack", and a person seeing one for the first time has no way
   * to derive it. That is what `why` is for.
   *
   * It used to be delivered by `title`, which reaches exactly one kind of
   * reader: someone with a mouse, willing to hover and wait. It does not
   * appear on touch at all, it does not appear on keyboard focus, it cannot be
   * styled, and it is announced inconsistently between screen readers. So the
   * explanation existed, was written carefully, and most people could not get
   * at it: the same shape of bug as a documented feature nothing calls.
   *
   * Now the text is carried as data and rendered by the shared explainer (see
   * Board.explainer) into ONE popover in the top layer. The `.sr-only` copy
   * stays: a popover shown on hover is not announced, so assistive tech reads
   * the mark's own text and the pointer/keyboard reader gets the popover.
   *
   * The mark is focusable, which is what makes it reachable without a mouse.
   * That is a real cost in tab stops and it is bounded by design: marks
   * carrying an explanation are overwhelmingly the CONDITIONAL ones (blocked,
   * overdue, abandoned), so a healthy board has almost none and a board in
   * trouble puts the trouble on the tab path. Which is where it belongs.
   */
  function explained(cls, label, why) {
    if (!why) return `<span class="${cls}">${esc(label)}</span>`
    return `<span class="${cls}" data-why="${esc(why)}" tabindex="0">` +
      `${esc(label)}<span class="sr-only">. ${esc(why)}</span></span>`
  }

  function emptyHTML(title, body) {
    return `<div class="empty"><h3>${esc(title)}</h3><p>${esc(body)}</p></div>`
  }

  /**
   * The board before anything has ever happened on it.
   *
   * This is the first thing a person sees: the moment they decide whether the
   * thing is real, and it used to be the word "No agents", a sentence, and a
   * row of four zeros. All true, and none of it a way forward: somebody who has
   * just started the daemon does not need to be told the board is empty, they
   * can see that. They need the next command.
   *
   * Distinguished from "nothing outstanding", which is a GOOD state on a board
   * that has been running all day and must not be dressed up as a problem.
   */
  function firstRunHTML() {
    return `
      <div class="firstrun">
        <h3>Nothing has registered yet</h3>
        <p>Dibs is running and waiting. Agents appear the moment one connects,
           this board updates live, so leave it open.</p>
        <p class="firstrun-do">Point an agent at it:</p>
        <code class="firstrun-cmd">dibs mcp-config</code>
        <p class="firstrun-note">Prints the MCP config for your host. Matching,
           two agents finding each other on the same work: needs a repository
           and a measured threshold; <code>dibs calibrate</code> reports both.</p>
      </div>`
  }

  /**
   * One space of work: who is in it, who owns it, who is waiting.
   *
   * A CHANNEL is what SPEC-CHANNELS.md calls an agent, and it is NOT the thing
   * laneHTML draws: that one draws an agent. The two coexist until the
   * Agent→Agent rename, so the names here are deliberately unambiguous even
   * though they read oddly side by side.
   *
   * `selfId` is the reading agent, or null on the operator view, which has no
   * "you" and must not invent one.
   */
  // Services are not agents: no compose controls, session, cadence or liveness.
  function servicesHTML(services, query = "") {
    const rows = (services || []).filter(s => !query.trim() || `${s.id} ${s.name}`.toLowerCase().includes(query.trim().toLowerCase()))
    if (!rows.length) return ""
    return `<section class="services"><h2>Services</h2>${rows.map(s => {
      const stale = s.stale_recipients || []
      const status = s.revoked ? "revoked" : stale.length ? "stale grant" : "until revoked"
      const hint = stale.length ? `Recipient incarnation changed: ${stale.join(", ")}. Ask an admin to revoke and re-mint.` : "Notify-only producer; no session or mailbox."
      const paging = s.may_alert_human ? "Human paging allowed (high/urgent)" : "No human paging (low/normal only)"
      return `<article class="entry service" data-service="${esc(s.id)}"><p><strong>${esc(s.name)}</strong> <span class="badge">Service</span> <span class="tag">${esc(status)}</span></p><p>${esc(s.id)} · notify to ${esc((s.recipients || []).join(", "))}</p><p>${esc(paging)}</p><p>${esc(hint)}</p>${s.last_send_serial ? `<p>Last notification #${esc(s.last_send_serial)} · ${esc(ago(s.last_send_at))}</p>` : ""}</article>`
    }).join("")}</section>`
  }

  /**
   * A badge for what an agent IS, when it is not the default.
   *
   * Two facts change how a reader should treat a row and are invisible without
   * this: a coordinator can act on agents it does not own, and a subagent's work
   * is really its parent's, so seeing three "agents" where one is a helper of
   * another would overstate how crowded the board is.
   */
  function agentBadges(l) {
    let out = ""
    if (l.host && !l.local_host_label) {
      out += explained("badge machine", l.host, "machine label shared by agents with the same host identity")
    }
    if (l.role && l.role !== "member") {
      out += explained("badge role", l.role, "granted by a human; can administer agents")
    }
    const capacity = l.mailbox_capacity
    if (capacity?.near_capacity) {
      out += explained("badge", `unread ${capacity.depth}/${capacity.limit}`, capacity.hint)
    }
    if (capacity?.near_accepted_capacity) {
      out += explained("badge", `accepted ${capacity.accepted_debt}/${capacity.accepted_limit}`, capacity.hint)
    }
    if (l.parent) {
      out += explained("badge sub", `↳ ${l.parent}`, `subagent of ${l.parent}: inherits its agents`)
    }
    return out
  }

  // Which space members Dibs can reach.
  //
  // An agent's member list is the answer to "who is on this", and rendering a
  // corpse identically to a live agent makes it the wrong answer. Observed: a
  // agent whose exclusive owner had crashed showed `crashed` and `reviewer` as
  // two identical chips, and the only way to learn that one of them was dead
  // was to cross-reference the roster on another tab.
  //
  // `dibs` is the roster; without it this degrades to what it did before
  // rather than inventing a status it does not have.
  function memberStateHTML(agent, agents) {
    const l = (agents || []).find((x) => x.id === agent)
    if (!l || l.status === "active") return ""
    if (l.status === "unreachable" && l.wake) return explained("member-tag gone", "unreachable", l.wake)
    const why = STALE_WHY[l.stale_reason]
    const label = l.status === "dormant" ? "asleep" : (why ? why[0] : "out of touch")
    return explained("member-tag gone", label, why ? why[1] : "Dibs has no current contact with this member.")
  }

  function channelHTML(ch, { selfId = null, agents = null } = {}) {
    const members = ch.members || []
    const mine = selfId && members.some((m) => m.agent === selfId)
    const owned = !!ch.owner
    const queue = ch.queue || []
    const unacked = ch.unacked_announcements || 0
    // Two different states, deliberately not one number. "waiting" means Dibs
    // is still asking; "abandoned" means it gave up and nobody ever answered,
    // which is the one a person has to act on, because nothing else will.
    const abandoned = ch.abandoned_announcements || 0
    // A third state. "Waiting" and "waiting on somebody who is not there" look
    // identical on a board and are not the same problem: redelivery is driven
    // by the agent polling, so an announcement owed only by sleeping or crashed
    // agents never spends its retry budget and never reaches "unanswered": it
    // waits forever, looking healthy.
    const blocked = ch.blocked_announcements || 0
    // Members that left owing an acknowledgement. Recorded, not alarmed about:
    // their requirement had to be dropped or the agent would wait forever on
    // somebody who is not coming back, but "they never read it" stays true and
    // the sender may want to say it again to whoever replaced them.
    const departed = ch.departed_unacked || 0

    // An auto-joined member carries the score that put it there. Showing it is
    // not decoration: §10.3 requires every auto-join to be explainable, and a
    // number the human can see is the cheapest form of that.
    const roster = members.map((m) => {
      const tag = m.agent === ch.owner ? "owner" : m.auto ? "auto" : ""
      const gone = memberStateHTML(m.agent, agents)
      // Why this agent is in this agent. For an AUTO join this is the whole
      // provenance: score, the bar it cleared, which scorer said so, and the
      // files that drove it, and SPEC-CHANNELS §10.3 requires it be
      // explainable.
      const reason = m.score
        ? `matched ${m.score.toFixed(3)} ≥ ${(m.threshold || 0).toFixed(3)} via ${m.scorer || "an unnamed scorer"}${
            (m.evidence || []).length ? ": shared " + (m.evidence || []).slice(0, 3).join(", ") : ""}`
        : ""
      // Carried the same way every other mark carries its meaning. This site
      // hand-rolled its own `title` instead of going through explained(), so
      // when explanations moved to the popover it silently stayed behind on
      // the one mark that SPEC-CHANNELS §10.3 actually requires be
      // explainable: the evidence for an automatic join.
      const why = reason ? ` data-why="${esc(reason)}" tabindex="0"` : ""
      return `<span class="member${m.agent === selfId ? " self" : ""}${gone ? " gone" : ""}"${why}>${esc(m.agent)}${
        tag ? `<span class="member-tag">${tag}</span>` : ""}${gone}${
        reason ? `<span class="sr-only">. ${esc(reason)}</span>` : ""}</span>`
    }).join("")

    return `
      <article class="space${owned ? " exclusive" : ""}${mine ? " mine" : ""}">
        <header>
          <span class="space-id">${esc(ch.id)}</span>
          ${owned ? explained("pill warn", "exclusive", `held exclusively by ${ch.owner}: coordinate with them before working here`) : ""}
          ${unacked ? explained("pill attn", `${unacked} awaiting ack`, "announcements still awaiting acknowledgement") : ""}
          ${departed ? explained("pill quiet", `${departed} left unread`, "left this agent still owing an acknowledgement: their requirement was dropped so the agent could settle, but they never read it") : ""}
          ${blocked ? explained("pill blocked", `${blocked} blocked`, "every agent that still owes these is asleep or gone, so nothing will arrive until one of them comes back. Dibs will keep waiting, but it is not waiting on anyone who can answer") : ""}
          ${abandoned ? explained("pill abandoned", `${abandoned} unanswered`, "Dibs stopped asking and nobody ever acknowledged: this needs a person") : ""}
          <span class="grow"></span>
          <span class="count">${members.length} in</span>
        </header>
        ${ch.topic ? `<p class="space-topic">${esc(ch.topic)}</p>` : ""}
        <div class="members">${roster || `<span class="member empty">nobody</span>`}</div>
        ${queue.length
          ? `<p class="space-queue">waiting: ${queue.map((q) => esc(q)).join(" · ")}</p>`
          : ""}
        ${saidHTML(ch.said)}
      </article>`
  }

  /**
   * What has been ANNOUNCED in an agent.
   *
   * The board used to show membership and a count ("1 awaiting ack") which
   * tells an operator that something is outstanding and not what it is. A human
   * could join an agent, broadcast into it, and have no way anywhere in the
   * interface to read the announcement they had just sent, let alone the ones
   * the agents had sent each other. Joining an agent to watch the work is the
   * whole reason a human joins an agent.
   *
   * Newest last, so it reads like a conversation rather than a feed.
   */
  function saidHTML(said) {
    if (!said || !said.length) return ""
    return `<ol class="space-said">${said.map((a) => `
      <li class="${a.owed > 0 ? "owed" : "settled"}">
        <span class="said-from">${esc(a.from)}</span>
        <span class="said-body">${esc(a.body)}</span>
        <span class="said-state">${a.owed > 0
          ? `${a.owed} yet to acknowledge`
          : "acknowledged"}</span>
      </li>`).join("")}</ol>`
  }

  /** The space list, or an honest empty state. */
  function channelsHTML(spaces, { selfId = null, empty = "", agents = null } = {}) {
    if (!spaces || !spaces.length) return empty
    return spaces.map((c) => channelHTML(c, { selfId, agents })).join("")
  }

  // The stagger used to live here: a loop that wrote an inline
  // animation-delay onto every child on every redraw. It is now one line of
  // CSS using sibling-index() (board.css, "The stagger, without JavaScript").
  // Kept as a no-op rather than removed outright would have been the coward's
  // version: an inline style beats the stylesheet, so leaving it would have
  // silently overridden the rule that replaced it. Which it did, until this
  // was actually deleted.


  /**
   * Install the shared explainer: one popover, every mark.
   *
   * A popover per mark would mean a hundred elements in the top layer and a
   * hundred that die on the next redraw: both surfaces replace their HTML
   * wholesale when the board changes. One element outside the redrawn region,
   * re-anchored as the pointer moves, survives all of it and costs nothing.
   *
   * CSS anchor positioning does the placement, so the popover follows its mark
   * without measuring anything in JavaScript and without a scroll listener.
   * The mark lends its `anchor-name` while it is being explained and takes it
   * back afterwards: leaving it set would make every mark on the board an
   * anchor of the same name, and the resolution between them is not something
   * to rely on.
   *
   * Returns a teardown, because the panel is a guest that can be closed.
   */
  function explainer(root = document) {
    const tip = document.createElement("div")
    tip.id = "agents-why"
    tip.setAttribute("popover", "manual")
    tip.setAttribute("role", "tooltip")
    document.body.appendChild(tip)

    let anchor = null
    let by = null      // "pointer" or "focus": how the current mark was reached
    let at = { x: 0, y: 0 }

    // A coordination board redraws whenever ANY agent does anything, and both
    // surfaces redraw by replacing their HTML, so the mark being read is
    // destroyed and rebuilt as a different node several times a minute. The
    // first version of this simply closed the popover when its anchor left the
    // DOM, which meant the explanation was yanked away mid-sentence every time
    // the fleet did something. On the one screen whose entire purpose is
    // watching a fleet do something.
    //
    // So a redraw re-acquires rather than closes. The pointer is exact,
    // whatever is under it now is what the reader is pointing at. Focus has no
    // such coordinate, so the equivalent mark is found by what it says and
    // focus is put back on it, which also repairs the tab position the redraw
    // would otherwise have thrown away.
    const watch = new MutationObserver(() => {
      if (!anchor || anchor.isConnected) return
      const said = anchor.dataset.why
      const again = by === "pointer"
        ? document.elementFromPoint(at.x, at.y)?.closest?.("[data-why]")
        : [...document.querySelectorAll("[data-why]")].find((el) => el.dataset.why === said)
      anchor = null                       // the old node is gone; do not touch its style
      if (!again || again.dataset.why !== said) { hide(); return }
      adopt(again)
      if (by === "focus") again.focus({ preventScroll: true })
    })

    const isOpen = () => { try { return tip.matches(":popover-open") } catch { return false } }

    // adopt points the popover at a node without re-running the open sequence,
    // so a redraw does not restart the fade: the reader should not be able to
    // tell that the thing they are reading was rebuilt underneath them.
    //
    // It does make sure the thing is OPEN, though, and that is not a detail.
    // "Anchored to a mark but closed" was a state this could reach and never
    // leave: a redraw re-acquired the mark without reopening, and `show`
    // below then returned early for that same mark forever, because it
    // compared identity alone. The explanation was gone and no amount of
    // focusing or hovering it brought it back. It presented as a board that
    // stops explaining its own marks after the fleet moves, which is the one
    // screen where the fleet moving is the entire point, and as three browser
    // checks that failed together in changing subsets: the popover survived a
    // redraw or it did not, and if it did not, every later check in that run
    // inherited a closed popover with an anchor still set.
    function adopt(el) {
      anchor = el
      el.style.anchorName = "--agents-why"
      if (!isOpen()) { try { tip.showPopover() } catch { /* nothing to open */ } }
    }

    function show(el, how) {
      by = how
      // IDENTITY AND STATE. Identity alone was the bug above: the same mark
      // with the popover closed is not "already showing", it is the case that
      // most needs showing.
      if (el === anchor && isOpen()) return
      hide()
      adopt(el)
      tip.textContent = el.dataset.why
      if (!isOpen()) { try { tip.showPopover() } catch { return } }
      watch.observe(document.body, { childList: true, subtree: true })
    }
    function hide() {
      watch.disconnect()
      if (anchor) anchor.style.anchorName = ""
      anchor = null
      try { tip.hidePopover() } catch { /* already closed with its host */ }
    }
    const mark = (e) => e.target?.closest?.("[data-why]")

    // THE INPUT THAT OPENED IT IS THE INPUT THAT CLOSES IT.
    //
    // Without that rule a redraw closes the explanation a keyboard reader is
    // in the middle of, and the observer above cannot help: replacing the
    // board's HTML moves a node out from under the mouse cursor, so the
    // browser synthesises pointerout for it, `onOut` saw a pointer leaving an
    // anchor nobody was pointing at, and hid a popover that focus had opened
    // and that the observer had just carefully re-acquired. Traced, not
    // guessed: mutation -> adopt -> focusin -> pointerout -> hide, in that
    // order, on a board that redrew by itself.
    //
    // The same reasoning covers the other two directions. A mouse moving
    // across empty board should not close what a tab key opened, and tabbing
    // away should not close what the mouse is resting on. `by` already
    // recorded how the current mark was reached and only `show` was reading
    // it.
    const onOver = (e) => {
      at = { x: e.clientX, y: e.clientY }
      const m = mark(e)
      if (m) show(m, "pointer")
      else if (by === "pointer") hide()
    }
    const onOut = (e) => {
      if (by === "pointer" && anchor && !anchor.contains(e.relatedTarget)) hide()
    }
    const onIn = (e) => {
      const m = mark(e)
      if (m) show(m, "focus")
      else if (by === "focus") hide()
    }
    // Escape closes it without moving focus: the reader is mid-scan and being
    // thrown back to the top of the board is a worse outcome than the popover.
    const onKey = (e) => { if (e.key === "Escape" && anchor) { e.stopPropagation(); hide() } }

    root.addEventListener("pointerover", onOver)
    root.addEventListener("pointerout", onOut)
    root.addEventListener("focusin", onIn)
    root.addEventListener("keydown", onKey, true)

    return () => {
      hide()
      root.removeEventListener("pointerover", onOver)
      root.removeEventListener("pointerout", onOut)
      root.removeEventListener("focusin", onIn)
      root.removeEventListener("keydown", onKey, true)
      tip.remove()
    }
  }


  // Draft values are only half of a composer: a pointer or a pending request
  // still names its ORIGINAL button. Restoring text into a replacement loses
  // that identity. Keep unchanged composers, including their in-flight state,
  // while the surrounding rows are redrawn. Changed membership/actions must
  // still replace their controls; a key alone is not evidence of equivalence.
  function renderPreservingComposers(root, html) {
    const composers = (node) => [...node.querySelectorAll(".compose, .human-compose")]
      .filter((el) => !el.parentElement?.closest(".compose, .human-compose"))
    const previous = composers(root)
    if (!previous.length && !root.querySelector("[data-media-key]")) { root.innerHTML = html; return }
    const active = root.ownerDocument.activeElement

    const template = root.ownerDocument.createElement("template")
    template.innerHTML = html
    const next = composers(template.content)
    const key = (el) => JSON.stringify([el.className, el.id, el.dataset.agent, el.dataset.serial,
      el.dataset.kind, el.dataset.target])
    const unique = (elements) => {
      const index = new Map()
      for (const el of elements) {
        const k = key(el)
        index.set(k, index.has(k) ? null : el)
      }
      return index
    }
    const oldByKey = unique(previous), newByKey = unique(next)
    const signature = (el) => {
      const copy = el.cloneNode(true)
      for (const chips of copy.querySelectorAll("[data-file-chips]")) chips.replaceChildren()
      for (const busy of copy.querySelectorAll('[data-file-request-busy="true"]')) {
        busy.removeAttribute("data-file-request-busy");busy.removeAttribute("disabled")
      }
      // act() temporarily disables its control. That is request state to
      // preserve, not a change to the server-rendered action or permissions.
      for (const busy of copy.querySelectorAll('.act[aria-busy="true"]')) {
        busy.removeAttribute("aria-busy")
        busy.removeAttribute("disabled")
      }
      // tab() may leave an empty style attribute after restarting animation.
      for (const node of [copy, ...copy.querySelectorAll('[style=""]')])
        if (node.getAttribute("style") === "") node.removeAttribute("style")
      return copy.outerHTML
    }
    const keep = next.flatMap((replacement) => {
      const k = key(replacement), original = oldByKey.get(k)
      return original && newByKey.get(k) === replacement && signature(original) === signature(replacement)
        ? [{ original, replacement }] : []
    })
    // Preserve immutable attachment identity and metadata, never a changed
    // expiry/kind. The bytes and playback state belong to the retained node.
    const media = node => [...node.querySelectorAll("[data-media-key]")]
    const mediaKey = el => el.dataset.mediaKey
    const previousMedia = new Map(media(root).map(el=>[mediaKey(el),el]))
    const mediaKeep = media(template.content).flatMap(replacement=>{
      const original=previousMedia.get(mediaKey(replacement))
      return original && ["serial","index","kind","size"].every(key=>original.dataset[key]===replacement.dataset[key])
        ? [{original,replacement}] : []
    })
    keep.push(...mediaKeep)
    const oldRoots = [...root.childNodes]
    // Put the new parents in the live document BEFORE moving the original
    // composers into them. Native moveBefore preserves connection and focus.
    // Older browsers still retain the same nodes in this synchronous update;
    // the surface's draft/focus wrapper supplies their focus restoration.
    root.append(template.content)
    for (const { original, replacement } of keep) {
      if (typeof replacement.parentNode.moveBefore === "function" && root.isConnected) {
        replacement.parentNode.moveBefore(original, replacement)
        replacement.remove()
      } else replacement.replaceWith(original)
    }
    const retained = new Set(keep.map(({ original }) => original))
    for (const old of oldRoots) if (!retained.has(old)) old.remove()
    // insertBefore/replaceWith in the fallback retains identity but clears
    // native focus. Restore buttons too; the surface's draft wrapper only
    // tracks editable fields. No asynchronous work or focus change intervenes.
    if (active?.isConnected && root.ownerDocument.activeElement !== active
        && keep.some(({ original }) => original.contains(active)) && typeof active.focus === "function")
      active.focus({ preventScroll: true })
  }

  /**
   * Run an update inside a View Transition, or run it plainly.
   *
   * Shared because coherence is the point: the panel had view transitions, a
   * reduced-motion guard and a feature check, and the web board: the same
   * components, the same design system, the same product: redrew by
   * replacing its HTML with no continuity at all. Two surfaces wearing one
   * name is exactly the drift the design system exists to prevent, and it is
   * as true of motion as it is of colour.
   *
   * `kind` lands on <html data-transition> so a surface can name what is
   * moving and style the transition accordingly, and is removed afterwards so
   * it never describes a transition that already finished.
   *
   * Motion is decoration here and never the only carrier of meaning. The
   * update runs plainly when the surface disables snapshots, the reader
   * prefers reduced motion, the API is unavailable, or a transition is
   * already running. The caller is told which path ran.
   */
  const reducedMotion = typeof matchMedia === "function"
    ? matchMedia("(prefers-reduced-motion: reduce)")
    : { matches: false }
  let running = null
  // How long a view transition may hold the pointer-blocking overlay before it
  // is treated as hung. See transition().
  const transitionCeiling = 2000

  function transition(kind, update, { useViewTransitions = true } = {}) {
    const root = document.documentElement
    if (!useViewTransitions || typeof document.startViewTransition !== "function" ||
        reducedMotion.matches || running) {
      update(false)
      return false
    }
    root.dataset.transition = kind
    let started
    try {
      started = document.startViewTransition(() => update(true))
    } catch {
      delete root.dataset.transition
      update(false)
      return false
    }
    running = started

    // A TRANSITION THAT NEVER FINISHES MUST NOT LEAVE THE PAGE UNCLICKABLE.
    //
    // While one is live the browser paints a ::view-transition overlay ABOVE
    // the document, and it swallows pointer events. That is fine for the
    // quarter-second these animations last and it is not fine forever, and
    // nothing bounded it: `finished` was the only thing that cleared
    // `data-transition` and released the overlay, so a transition that never
    // settles leaves a board which renders perfectly and accepts no clicks at
    // all. The re-entry guard is not the problem; later updates see `running`
    // and redraw plainly, correctly. It is the overlay that never comes off.
    //
    // Caught by the web e2e, once: a tab click retried for thirty seconds
    // against `<html data-transition="tab-back"> intercepts pointer events`.
    // Thirty seconds is not a quarter-second animation, it is a hang. The
    // renderer can stop driving one for reasons the page does not control (a
    // backgrounded or throttled tab is the documented case), so this cannot be
    // fixed by being careful; it has to be bounded. Issue #84.
    //
    // Generous against the longest animation here, which is .34s, because the
    // ceiling exists to catch a hang and not to cut a slow frame short.
    const release = () => {
      if (running !== started) return
      clearTimeout(ceiling)
      running = null
      delete root.dataset.transition
    }
    const ceiling = setTimeout(() => {
      // Ask the browser to drop the overlay too. Deleting the attribute alone
      // would leave the transition running and the page still unclickable:
      // the attribute only selects the ANIMATIONS.
      try { started.skipTransition() } catch {}
      release()
    }, transitionCeiling)
    started.finished.finally(release)
    return true
  }


  /**
   * Keep the time-derived marks honest while nothing is happening.
   *
   * Both surfaces redraw when the board CHANGES, and never otherwise, so an
   * age rendered as "now" stayed "now", for as long as the fleet stayed quiet.
   * On a board whose entire purpose is answering "is that agent still alive",
   * the one field that decays with no event to announce it was the one field
   * nothing ever refreshed.
   *
   * It became urgent when liveness started encoding recency: an agent drawn at
   * `immediate` would go on pulsing as though mid-exchange an hour after its
   * last word. That is exactly the false precision Sol refused to fake when
   * the data was missing, arriving instead through a stale DOM: a mark that
   * lies is worse than a mark that says nothing.
   *
   * Deliberately NOT a redraw. It rewrites the two derived values in place, so
   * it cannot disturb a draft being typed, a popover being read, or where the
   * focus is: all of which a redraw costs. The interval is the finest bucket
   * boundary over four, which is enough to make the change look continuous and
   * cheap enough to leave running on a laptop all day.
   */
  function ticker(root = document, every = 5000) {
    const tick = () => {
      for (const el of root.querySelectorAll("time.age[datetime]")) {
        const iso = el.getAttribute("datetime")
        if (!iso) continue
        const now = ago(iso)
        if (el.textContent !== now) el.textContent = now
        const entry = el.closest("[data-recency]")
        if (!entry) continue
        const bucket = recency(iso)
        if (entry.dataset.recency !== bucket) entry.dataset.recency = bucket
      }
    }
    tick()
    const id = setInterval(tick, every)
    return () => clearInterval(id)
  }

  return {
    esc, ago, TERMINAL, VERDICT, fmtBytes,
    attentionHTML, matchesAgent, matchesSpace, matchesMail, matchesEvent, noMatchesHTML, identHTML, laneHTML, cadenceHTML, rosterHTML, bridgeBuildDriftHTML, contactAlertsHTML, messageHTML, eventHTML, agentBadges, explained, explainer, transition, ticker, recency,
    channelHTML, channelsHTML, servicesHTML, renderPreservingComposers,
    summaryHTML, emptyHTML, firstRunHTML,
  }
})()
