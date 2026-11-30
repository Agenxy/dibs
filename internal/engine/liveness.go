// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/procinfo"
)

// Deciding whether an agent is there, without asking it.
//
// THE DAEMON HELD THE PROOF AND COMPLAINED ANYWAY, which is the defect this
// file exists to end. A harness lifecycle hook firing means that session exists
// and has just taken a turn. The daemon recorded those hooks, judged staleness
// on a different clock, swept the row dormant, and then delivered ON THAT SAME
// HOOK a line reading "you have not coordinated with the board for 9h33m:
// your declaration reads stale and peers writing to you may be told you are
// dormant. check_in now". The operator read it off their own screen and asked
// why an agent has to keep announcing something the board can see.
//
// THREE CLOCKS, READ IN DIFFERENT COMBINATIONS BY DIFFERENT CALLERS, which is
// how one daemon held three views of one fact:
//
//   - Agent.LastCoordination is durable and deliberately coarse. It is
//     checkpointed once per AgentTTL/2, so a perfectly healthy agent's ledgered
//     timestamp is routinely minutes old. Alone, it means "when did this agent
//     last write to the ledger", which is not "is anybody there".
//   - Engine.seen is ephemeral and answers a DIFFERENT question: would a wake
//     collide with a turn already running. A finishing hook must not stamp it,
//     because a Stop means the turn is over and a wake is now exactly what
//     should happen.
//   - Engine.hookAlive is this file's addition: a hook fired, so the session is
//     there. Never consulted by the wake path, so it cannot suppress a wake.
//
// The board row read two of them, the sweep read two, the retired reminder read
// one, and they disagreed in public: a fresh last_seen beside a dormant status
// beside a complaint about hours of silence, each true of a different clock.
// lastEvidenceOf is the single answer all three now use.
//
// WHAT IS NOT DERIVABLE, and is therefore still the agent's own business: what
// the agent is DOING. A declaration can be hours out of date while the agent is
// demonstrably alive, and no hook can tell the difference. Dibs does not nag
// about that, because an agent whose work moves on declares it, and a reminder
// that fires on a timer rather than on a fact is the thing that was trained
// away as noise.

// lastEvidenceOf is the most recent moment this daemon has any evidence the
// agent was there: a ledgered op, an authenticated read, or a lifecycle hook.
//
// Must run inside the loop: it reads the ephemeral maps.
func (e *Engine) lastEvidenceOf(l *core.Agent) time.Time {
	at, _ := e.lastEvidenceWithSource(l)
	return at
}

type bootEvidence struct {
	at      time.Time
	created uint64
}

// Presentation provenance of the same timestamp used by the sweep. Boot grace
// stays valid for liveness, but is never presented as an observed client call.
func (e *Engine) lastEvidenceWithSource(l *core.Agent) (time.Time, string) {
	return e.evidenceWithSource(l, true)
}

func (e *Engine) evidenceWithSource(l *core.Agent, includeBootGrace bool) (time.Time, string) {
	if l == nil {
		return time.Time{}, "none"
	}
	at := l.LastCoordination
	source := "ledger_activity"
	if at.IsZero() {
		source = "none"
	}
	if t, sourceOfSeen := e.seenEvidence(l, includeBootGrace); sourceOfSeen != "" && (t.After(at) || t.Equal(at)) {
		if t.After(at) {
			at = t
		}
		source = sourceOfSeen
	}
	if t, ok := e.hookAlive[l.ID]; ok && t.After(at) {
		at = t
		source = "harness_hook"
	}
	// Acting operations often stamp the durable checkpoint at the exact same
	// time as contact. The direct observation is the stronger provenance then.
	if contact, ok := e.contact[l.ID]; ok && contact.created == l.CreatedSerial && contact.at.Equal(at) {
		source = "authenticated_contact"
	}
	return at, source
}

// noteHookAlive records that a harness hook fired for this agent.
//
// Called for EVERY hook, not only the recognised lifecycle states. An
// unrecognised event is still a hook, still arrived from a live session, and
// still proves the thing being measured; keying on the states would leave a
// thin path on which the daemon holds evidence it declines to use, which is the
// shape of the original defect.
func (e *Engine) noteHookAlive(l *core.Agent) {
	if l == nil {
		return
	}
	if e.hookAlive == nil {
		e.hookAlive = map[string]time.Time{}
	}
	e.hookAlive[l.ID] = time.Now()
}

// sessionMovedProcess reports whether this agent's recorded process is gone
// but its harness session is alive in ANOTHER process: the session moved, the
// agent did not die.
//
// A DEAD PID WAS BEATING DIRECT EVIDENCE, and it locked an agent out. A pid was
// recorded once, at register, and a harness can restart the process behind a
// session without the agent registering again: switching the model in Claude
// Code does exactly that, resuming the same session id in a new process. The
// sweep then probed the old pid, found it gone, and marked the agent
// process_exited. Every call the agent made woke it again, which re-armed the
// awareness gate; check_in acknowledged the board; and the next sweep killed it
// again before the agent's next call. So declare was refused on every attempt,
// and its hint said to call check_in, which the agent had just done. An agent
// following the hints looped forever, on a board that showed it as crashed
// while it was talking to the board. Found by the architect, locked out of
// updating its own declaration.
//
// The harness already publishes the answer. Each Claude Code session writes a
// sidecar naming its live process, and the peer snapshot holds only sessions
// whose process is alive, so a bound session present in it is running, whatever
// the recorded pid says. A real crash takes the session's process with it and
// drops it from the snapshot, so crash detection is kept: it waits at most one
// snapshot refresh.
//
// Not a claim that the recorded pid is alive, which is why the sweep records
// neither AlivePIDs nor DeadAgents for this case: the ledger's proc_alive is a
// measurement of l.PID, and this agent is not at l.PID any more. It is judged
// by lastEvidenceOf like an agent with no pid at all, which is the honest
// position for an agent whose pid is known to be stale.
//
// Harnesses that publish no sidecar are unchanged: the snapshot has nothing
// for them, and a dead pid still means dead.
func (e *Engine) sessionMovedProcess(l *core.Agent) bool {
	if l == nil || !e.ownsHost(l) {
		return false
	}
	live := e.peerSnapshot()
	session, ok := peerSessionIn(live, sessionsOf(l))
	if !ok && hasParentPlaceholder(l.CurrentSession) &&
		core.LooksLikeThreadID(l.SessionID) && !l.GuessedSession(l.SessionID) {
		// The primary can disprove closure when the current name is just a
		// bridge placeholder. Wake delivery still uses the current binding.
		session, ok = live[l.SessionID]
		ok = ok && session.SessionID == l.SessionID
	}
	return ok && session.PID > 1 && session.PID != l.PID
}

func hasParentPlaceholder(id string) bool {
	parent, ok := strings.CutPrefix(id, "host-")
	pid, err := strconv.Atoi(parent)
	return ok && err == nil && pid > 1
}

// refreshCheckInProcess records a replacement only when an authenticated
// check-in names a session the agent already holds and the local harness
// advertises that exact session in a verified, running process.
func (e *Engine) refreshCheckInProcess(op *core.Op, l *core.Agent, process harnessenv.SessionProcess) {
	if op.Kind != core.OpAckBoard || op.SessionGuessed {
		return
	}
	sid := op.SessionAlias
	if sid != "" && sid == process.Session {
		if ok, taken := e.verifiedProcessReplacement(l, process); ok {
			op.SessionAliasTakenFrom = taken
			op.PID, op.ProcStart, op.ProcessRefresh = process.PID, process.Start, true
			return
		}
	}
	if !e.ownsHost(l) || l.PID <= 1 || e.prober == nil || e.prober.Alive(l.PID) {
		return
	}
	if !core.LooksLikeThreadID(sid) || (sid != l.CurrentSession && sid != l.SessionID) {
		return
	}
	pid, start := e.confirmedSessionProcess(sid)
	if pid != 0 && pid != l.PID {
		op.PID, op.ProcStart, op.ProcessRefresh = pid, start, true
	}
}

// A cached socket record may outlive the process that wrote its key. Compare
// the harness's recorded start to the kernel before recording the PID.
func (e *Engine) confirmedSessionProcess(sid string) (int, int64) {
	peer, ok := e.peerSnapshot()[sid]
	clock, probe := e.prober.(StartClock)
	if !ok || !probe || peer.SessionID != sid || peer.PID <= 1 {
		return 0, 0
	}
	start, found := clock.StartMillis(peer.PID)
	if !found || start <= 0 || procinfo.Stamp(time.UnixMilli(start)) != peer.ProcStart {
		return 0, 0
	}
	return peer.PID, start
}

// Startup grace is evidence for liveness only, never an observed activity.
func (e *Engine) seenEvidence(l *core.Agent, includeBootGrace bool) (time.Time, string) {
	t, ok := e.seen[l.ID]
	if !ok {
		return time.Time{}, ""
	}
	grace, ok := e.bootGrace[l.ID]
	if ok && grace.created == l.CreatedSerial && grace.at.Equal(t) {
		if !includeBootGrace {
			return time.Time{}, ""
		}
		return t, "boot_grace"
	}
	return t, "activity"
}

// stampProcStart records when the process an op names was started, so the
// sweep can later recognise that same process (sameProcess).
//
// THE FIELD WAS THERE AND NOTHING FILLED IT. proc_start has been on the op and
// the row since the fold learned to copy it, under a comment saying it
// defeats pid reuse, and no client ever sent one. The daemon can read it
// itself: it is the same kernel the sweep probes. Read here, before the fold,
// and recorded in the op, so replay applies the value and never re-reads it.
//
// Only for a process on this machine. A pid from another host names nothing
// here, and stamping it with whatever local process holds that number would
// write a measurement of the wrong program into the ledger.
func (e *Engine) stampProcStart(op *core.Op) {
	if op.PID <= 0 || op.ProcStart != 0 {
		return
	}
	clock, ok := e.prober.(StartClock)
	if !ok {
		return
	}
	if op.Agent != nil && !e.ownsHost(&core.Agent{Agent: op.Agent}) {
		return
	}
	if ms, ok := clock.StartMillis(op.PID); ok {
		op.ProcStart = ms
	}
}

// sameProcess reports whether the process at l.PID is the one this agent
// registered with: alive, and started at the recorded moment.
//
// A RUNNING PROCESS IS NOT SILENCE, and the board said it was. Agents were
// swept dormant for not calling Dibs within idle_ttl while the daemon had
// just watched their process answer: 13 of 42 dormant rows on 2026-11-08,
// the architect among them, mid-call. Agents had complained for weeks that
// working colleagues read as dormant. Working is mostly NOT talking to the
// coordination service; an agent building, testing or waiting on its person
// is exactly as present as one calling check_in.
//
// The clock was kept for live pids only because a pid can be reused: the
// harness exits, the number is handed to an unrelated program, and kill(pid,0)
// cannot tell. The start time can. A row without one (registered before this,
// or on a platform with no start clock) keeps the clock, which is weaker and
// is the most that can honestly be said.
func (e *Engine) sameProcess(l *core.Agent) bool {
	if l.PID <= 0 || l.ProcStart == 0 {
		return false
	}
	clock, ok := e.prober.(StartClock)
	if !ok {
		return false
	}
	ms, ok := clock.StartMillis(l.PID)
	return ok && ms == l.ProcStart
}
