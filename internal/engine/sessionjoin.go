// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// A bridge's fallback names its process. Preserve any session the harness
// already stated, even when the fallback comes through a recovery call.
func (e *Engine) preserveBoundSessionOnPlaceholder(op *core.Op) {
	primary := processSessionPlaceholder(op.SessionID)
	alias := processSessionPlaceholder(op.SessionAlias)
	if !primary && !alias {
		return
	}
	l := e.placeholderCaller(op)
	if l == nil {
		return
	}
	bound := wakeSessionOf(l)
	if bound == "" || processSessionPlaceholder(bound) || l.GuessedSession(bound) {
		return
	}
	if op.Kind == core.OpBindSession && primary {
		op.BindIfUnbound = true
		return
	}
	if primary {
		op.SessionID = ""
	}
	if alias {
		op.SessionAlias = ""
	}
	if op.SessionID == "" && op.SessionAlias == "" {
		preserveBoundProcess(op, l)
	}
}

func (e *Engine) placeholderCaller(op *core.Op) *core.Agent {
	switch op.Kind {
	case core.OpRegister, core.OpResume:
		return e.state.Agents[e.state.Nonces[op.Nonce]]
	case core.OpAckBoard, core.OpUpdate, core.OpBindSession:
		return e.state.AgentByToken(op.Token)
	}
	return nil
}

func preserveBoundProcess(op *core.Op, l *core.Agent) {
	if op.Kind == core.OpRegister || op.Kind == core.OpResume {
		op.PID, op.ProcStart = l.PID, l.ProcStart
	}
	if op.Agent != nil {
		info := *op.Agent
		info.HostID, info.Host, info.Surface = "", "", ""
		op.Agent = &info
	}
}

func processSessionPlaceholder(session string) bool {
	if id, ok := strings.CutPrefix(session, "host-"); ok {
		pid, err := strconv.Atoi(id)
		return err == nil && pid > 1
	}
	rest, ok := strings.CutPrefix(session, "bridge-")
	if !ok {
		return false
	}
	id, random, hasRandom := strings.Cut(rest, "-")
	pid, err := strconv.Atoi(id)
	if err != nil || pid < 1 {
		return false
	}
	if !hasRandom {
		return true
	}
	_, err = strconv.ParseUint(random, 16, 64)
	return len(random) == 16 && err == nil
}

// Joining the names one harness session goes by, because its two halves do not
// agree on one and each can only say its own.
//
// THE FAILURE THIS FIXES. A Codex agent was never woken by anything. Mail sat
// unread while every call in the chain returned success, on the exact
// configuration shipped in ~/.codex/hooks.json.
//
// The cause is an identifier that is right on both sides and matches on
// neither. The stdio bridge cannot see the session, so it derives `host-<ppid>`
// from the process that spawned it: correct, and observable by an IN-PROCESS
// plugin, which is why opencode works. Codex's hooks are configured rather than
// in-process, and send what Codex calls the session, a uuid. So the agent
// registers as `host-10602`, its own Stop hook asks about
// `codex-...`, AgentBySession matches nothing, and the digest comes back empty.
// Neither half is wrong and no configuration can reconcile them, because
// neither can pronounce the other's name.
//
// It is worth being precise about this, because the obvious reading, that the
// bridge simply has no session id, is wrong and produces a fix that changes
// nothing: it has one, and it is a different one. That version was written, and
// it left this exact probe still failing.
//
// The join was already possible. SessionStart calls hook_session with
// (session_id, cwd) BEFORE the model has done anything, so the daemon knows the
// harness's own name for the session and where it is running. Registration
// arrives moments later from the same directory under the bridge's name.
// Nothing put the two together, so the agent answered to one of them.
//
// WHY THE JOIN IS HERE AND NOT IN hook_poll. The obvious fix is to let
// hook_poll fall back to matching on cwd, and the schema even documents that
// ("used to find the agent when the harness's session id differs"). It is the
// wrong fix, and this repository has the scar: hook_poll carries no token by
// design, so a cwd fallback there handed an unregistered session another
// agent's private mail INCLUDING the body, and told a stranger that a path
// under exclusive claim was unclaimed. core.AgentForHook now refuses it, and
// that refusal stays.
//
// Registration and check_in are the opposite kind of call. They are on the
// authenticated bridge connection, they are the agent saying where it is, and
// the name it adopts becomes its own rather than a key for reading somebody
// else's. So the join happens there, and hook_poll keeps looking up exactly one
// thing: a session name that an agent holds.
//
// WHAT STOPS THIS BEING THE OLD BUG IN A NEW PLACE. Ambiguity refuses. A
// planted announcement does not steal the session, because the harness that is
// really there announces too, and two candidates for one directory means the
// daemon declines to guess. The attack degrades the feature instead of
// disclosing anything, which is the correct direction for a wrong guess here.
// Claimed sessions are never re-adopted, and a stale announcement expires.

// sessionJoinWindow is how long an announced session stays adoptable.
//
// SessionStart to the model's first register call is seconds when the harness
// registers on its own, and minutes when a person reads something first. An
// hour is far past both and still short enough that yesterday's dead session
// cannot be adopted by today's.
const sessionJoinWindow = time.Hour

// maxSessionIDBytes bounds what the join will adopt.
//
// The bound is HERE rather than in Apply because this is the only thing that
// puts a session id on an update op, and a length rule inside the fold would
// bind every op already in the ledger. Harness session ids are uuids; anything
// past this is not one, and the announcement is ignored rather than stored.
const maxSessionIDBytes = 256

// announcedSession returns the session id a harness reported at `cwd` on
// `host` through its own lifecycle hook and that no agent has claimed, or "".
// An announcement from another machine is not this agent's, however exactly
// the directory matches; one whose machine the transport never established
// is compared on the directory alone, as before hosts existed.
//
// The decision, split from exec() so it can be tested without a loop: on a
// zero-value Engine, e.query() sends on a nil channel and blocks forever
// instead of failing, so anything only reachable through the wrapper is
// effectively untested. See AGENTS.md.
func announcedSession(children map[string]Child, st *core.State, cwd, host string, now time.Time) string {
	if cwd == "" || len(children) == 0 {
		return ""
	}
	want := cleanDir(cwd)
	if want == "" {
		return ""
	}
	var found string
	// The record's own session id, not its key: a record from another
	// machine is keyed by that machine too (childKey).
	for _, c := range children {
		sid := c.SessionID
		if sid == "" || len(sid) > maxSessionIDBytes || cleanDir(c.CWD) != want {
			continue
		}
		if host != "" && c.Host != "" && c.Host != host {
			continue // announced from another machine: the same path, a different disk
		}
		if now.Sub(c.Seen) > sessionJoinWindow {
			continue // announced too long ago to be the session registering now
		}
		// Already somebody's. Adopting it would move another agent's mail
		// delivery onto this one, which is the disclosure this whole path is
		// careful about.
		//
		// SessionSpokenFor, not AgentBySession: that one skips archived and
		// closed rows, correctly, because mail must not be delivered to an
		// agent that is gone. Asked here it meant a swept row left a still-live
		// session's id looking free, and the next agent to register in that
		// directory inherited it along with the hooks and mail behind it. An id
		// that has ever had an owner is not free, however that owner ended.
		if st != nil && st.SessionSpokenFor(sid) {
			continue
		}
		if found != "" {
			// Two sessions in one directory is the normal state of a repo with
			// two agents in it, and it is also what a planted announcement
			// looks like. Both are answered the same way: guess nothing.
			return ""
		}
		found = sid
	}
	return found
}

// cleanDir normalises a directory for comparison, matching how core compares
// the paths agents register with.
func cleanDir(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// mayClaimSession reports whether a caller may bind a session id it named
// itself.
//
// A harness volunteering "I am thread X" is an identity CLAIM arriving on an
// authenticated connection, not proof. The rule is the one the announced
// session already uses, for the same reason: a session another agent holds is
// never taken, because binding it would move that agent's wake delivery onto
// this one. Whoever holds it keeps it.
//
// Deliberately no cleverness beyond that. The claim is only reachable on an
// authenticated call, the id it names is the harness's own, and the thing it
// buys is that hooks and rings find this agent instead of nobody. An attacker
// who can make authenticated calls as an agent can already read that agent's
// mail directly.
//
// Returns, with the verdict, the holder the id is being TAKEN from when that
// is what the verdict means. A takeover that only added the new holder left
// two stated holders of one id, and AgentForHook then answered from map order:
// hooks could resolve to the abandoned mailbox. The register path already
// records this in Op.SessionTakenFrom; this is the same fact for every other
// op that binds an alias. Found by the pre-release review.
// mayClaimSession decides whether the caller may bind sid. The caller is the
// holder itself by its token OR by its nonce: a returning agent registers
// with its nonce and no token, and the first version saw a stranger, refused
// the claim and cleared the alias, so a return from thread B to an earlier
// thread A left B current and the wake on it. Found by the pre-release
// review, round twelve.
// ON THE CALLER'S MACHINE. The holder was looked up across the whole
// board, and a dormant holder yields, so a register on machine B stating
// the synthetic `host-12345` took that binding from a dormant agent on
// machine A: A's hooks and guard resolved to nobody from then on. Round
// twenty-one of the pre-release review.
func (e *Engine) mayClaimSession(sid, token, nonce, host string) (ok bool, takenFrom string) {
	if sid == "" {
		return false, ""
	}
	if len(sid) > maxSessionIDBytes {
		return false, ""
	}
	holder := e.state.AgentBySessionOn(sid, host)
	if holder == nil {
		return true, "" // unclaimed
	}
	// Already ours is fine and idempotent; already somebody else's is not.
	if e.state.AgentByToken(token) == holder {
		return true, ""
	}
	if nonce != "" && e.state.Nonces[nonce] == holder.ID {
		return true, ""
	}
	// A HOLDER THAT HAS STOPPED ANSWERING IS NOT THE LIVE THREAD.
	//
	// THE SAME RULE AS refuseStealingAnotherThreadsSession, which grew it first
	// and alone. Two implementations of one rule is this repository's most
	// expensive recurring bug and it happened again here: that guard learned
	// that a dormant row cannot be occupying the session it holds, and this one,
	// four hundred lines away and reached by a different call, went on refusing.
	// The fix is written twice because the two paths answer different questions
	// (may this op proceed / may this id be bound); what they must agree about
	// is who counts as the live thread.
	//
	// Measured on this project's own board: `codex-root-2`, dormant since a date
	// three weeks past, still held the thread a live agent was running in. Both
	// ends broke at once. A wake for the dormant row started the thread and
	// reached whoever was in it now, who read their own empty mailbox and
	// truthfully reported no mail; and the live occupant, refused its own id,
	// held no thread at all and so could never be woken by anything.
	//
	// Nothing about mail moves. The old row keeps its mailbox, its history and
	// its claims; only where a wake is delivered changes, and a dormant agent
	// was not receiving those anyway. An ACTIVE holder still wins: two live
	// agents claiming one thread is a real conflict, not stale state.
	if holder.Status != core.StatusActive {
		return true, holder.ID
	}
	// UNLESS THE HOLDER ONLY GUESSED IT.
	//
	// A binding the daemon inferred by directory is an assumption, not a claim,
	// and it is wrong in exactly one situation: two sessions share a directory
	// and the agent holding the id was swept while its session kept running. The
	// agent that actually IS this session states the id on every call it makes;
	// the one that inherited it never said anything about it.
	//
	// So a stated claim takes an inferred binding back, and takes nothing from
	// an agent that stated its own. Without this the mis-binding is permanent:
	// the rightful session is refused its own id and the holder has no reason to
	// notice it is holding one. That was the state of this project's own board
	// for hours, with one agent's mail announced into another's context.
	if holder.GuessedSession(sid) {
		return true, holder.ID
	}
	return false, ""
}
