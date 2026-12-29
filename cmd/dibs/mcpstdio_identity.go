// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/paths"
)

// enrichRegister fills in who the agent is, using the environment the harness
// gave us. The bridge is spawned BY the harness, so it inherits that
// environment: the agent itself never has to know or say any of this.
//
// The list is a strict allowlist, and it always will be. The same environment
// holds CODEX_API_KEY, OPENCODE_API_KEY, CODEX_ACCESS_TOKEN and friends; a
// prefix scan or a "copy everything interesting" heuristic would put
// credentials on a shared board. Only these keys, only these meanings.
//
// Anything the agent passed explicitly wins: it knows things the environment
// cannot, above all which model it is.
// Each entry names the harness that owns the variable. That gate is not
// decoration: environment is inherited transitively, so an opencode agent
// launched from a shell inside Claude Code sees CLAUDE_PID and
// CLAUDE_CODE_ENTRYPOINT, and would be labelled "claude-desktop": mislabelling
// agents in exactly the mixed fleet this feature exists to clarify. A variable
// is trusted only when the connected client says it owns it.
var identityEnv = []struct{ harness, env, field string }{
	{"claude", "CLAUDE_CODE_ENTRYPOINT", "surface"}, // "claude-desktop" vs "cli"
	{"claude", "CLAUDE_CODE_SESSION_ID", "session_id"},
	// CLAUDE_EFFORT is NOT here, and must not be.
	//
	// This table is applied to register and to nothing else, and register does
	// not declare `effort`: that is an update field. Since unknown arguments are
	// refused rather than ignored, injecting it did not add a field, it failed
	// the call: every Claude Code session with CLAUDE_EFFORT set got
	// `-32602 register does not take "effort"` and registered no agent at all.
	// Reproduced against the shipped v0.0.6 binary.
	//
	// Downstream that is total: no agent for the session, so lifecycle hooks
	// resolve nothing, so no mail is delivered and the claim guard returns allow.
	// It surfaced as an operator reporting that Dibs does not deliver messages.
	//
	// TestEveryEnrichedFieldIsOneRegisterDeclares now holds this table to
	// register's actual schema, so the next field added here cannot repeat it.
	{"opencode", "OPENCODE_CALLER", "surface"},
	{"pi", "PI_MODEL", "model"}, // pi is the one harness that publishes the model
	{"pi", "PI_PROVIDER", "provider"},
}

// clientIs reports whether the connected client is the named harness, per the
// name it gave at initialize. Unknown client ⇒ trust nothing harness-specific.
func clientIs(harness string) bool {
	if lastClientInfo == nil {
		return false
	}
	name, _ := lastClientInfo["name"].(string)
	title, _ := lastClientInfo["title"].(string)
	return strings.Contains(strings.ToLower(name+" "+title), harness)
}

// lastClientInfo is captured from the initialize handshake. The HTTP hop is
// stateless, so without this the harness identity the client already told us
// would never reach register.
var lastClientInfo map[string]any

// lastWantsUI records whether the client declared the MCP Apps extension at
// initialize. The HTTP hop is stateless, so the server cannot know this on its
// own: without forwarding it, every client looks like it cannot render.
var lastWantsUI bool

func noteClientInfo(msg map[string]any) {
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		return
	}
	ci, _ := params["clientInfo"].(map[string]any)
	if meta, ok := params["_meta"].(map[string]any); ok {
		if native, ok := meta["io.modelcontextprotocol/clientInfo"].(map[string]any); ok {
			ci = native
		}
	}
	if ci != nil {
		lastClientInfo = ci
	}
	if caps, ok := params["capabilities"].(map[string]any); ok {
		if ext, ok := caps["extensions"].(map[string]any); ok {
			_, lastWantsUI = ext["io.modelcontextprotocol/ui"]
		}
	}
}

func enrichRegister(line []byte) []byte {
	return enrichRegisterObserved(line, nil)
}

func enrichRegisterObserved(line []byte, statedNonce *bool) []byte {
	return enrichRegisterWithCustody(line, statedNonce, false, false)
}

func enrichRegisterWithCustody(line []byte, statedNonce *bool, managed, secondary bool) []byte {
	var msg map[string]any
	if json.Unmarshal(line, &msg) != nil {
		return line
	}
	if msg["method"] == "initialize" || msg["method"] == "server/discover" {
		noteClientInfo(msg)
		return line
	}
	// Every tools/call carries the renderer signal and this session's id, so
	// the server can decide per call whether a panel payload is worth sending,
	// and can attach an agent to the session it is actually running in.
	//
	// The session id used to ride on `register` alone, which is the one call an
	// agent might not make through this bridge. Register out of band, or with a
	// harness that was configured before the bridge existed, and the agent is
	// on the board with no session for the rest of its life: every lifecycle
	// hook then quotes a session id that matches nothing, AgentForHook returns
	// nil, and mail is never pushed into that session. Measured on this
	// machine, where 9 wake polls in a row resolved to no agent while the board
	// held unread mail for the agent sitting in that very directory.
	//
	// Sending it on every call is what makes that self-healing: the first
	// authenticated call the agent makes through this bridge is enough.
	if msg["method"] == "tools/call" {
		if params, ok := msg["params"].(map[string]any); ok {
			meta, _ := params["_meta"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
				params["_meta"] = meta
			}
			if lastWantsUI {
				meta["com.dibs/ui"] = true
			}
			// A CLIENT THAT KNOWS ITS OWN SESSION IS BELIEVED. The id
			// derived here is a fallback for a client that states none:
			// this bridge reads a Claude sidecar or falls back to
			// `host-<ppid>`, neither of which is right for a harness that
			// has its own session identifier and is speaking through this
			// bridge on purpose. Overwriting it is what kept pi from
			// delegating to this binary at all, and made it re-implement
			// the whole client instead: a thousand lines of policy in
			// TypeScript, each rule arriving a release late. Same shape
			// as the caller's own User-Agent, and as a path named for
			// another agent: what the caller states about ITSELF stands.
			warnIfThisLooksRemote(meta)
			if !remoteSession {
				stampLocalBridgeSurface(params, meta)
				enrichAntigravity(meta)
			}
			if _, stated := meta["com.dibs/session"].(string); !stated {
				// A remote conversation's session is the one IT names. This
				// bridge's own session id belongs to the machine running the
				// tunnel and would bind a browser tab to a process tree it
				// has nothing to do with.
				sid := sessionID()
				if remoteSession {
					sid = remoteSessionID(meta)
					remoteRegisterSession = sid
				}
				if sid != "" {
					meta["com.dibs/session"] = sid
				}
			}
			// WHICH COMPUTER, for a daemon that serves more than one.
			//
			// Sent on every call for the same reason the session id is: the one
			// call an agent might not make through this bridge is the one that
			// would otherwise have carried it. A bridge on the daemon's own
			// machine asserts the daemon's own id (its data directory holds
			// the node id), so the daemon reads the same value either way.
			//
			// Not for a caller that is not here. Everything below this line
			// is an observation about THIS computer, and for a relayed
			// conversation every one of them is a statement about the wrong
			// machine. See mcpstdio_remote.go.
			if hid := hostID(); hid != "" && !remoteSession {
				meta[mcp.HostMetaKey] = hid
			}
			if remoteSession {
				// Stating "nowhere" rather than leaving it blank, because the
				// daemon reads a blank from loopback as "here".
				meta[mcp.HostlessMetaKey] = true
			}
			// WHICH CHECKOUT, as this machine sees it. A hub on another computer
			// cannot ask Git about a path that exists only here, and the
			// repository rule for two clones on two machines needs the answer;
			// a daemon on THIS machine ignores it and derives its own.
			if !remoteSession {
				if !antigravityBridgeMarked(params) {
					supplyWorkingDirectory(params)
				}
				stampRepo(params)
			}
			if tid, _ := meta["threadId"].(string); strings.TrimSpace(tid) != "" {
				noteThread(strings.TrimSpace(tid))
			}
			canonicalisePathArgs(params)
			if out, err := json.Marshal(msg); err == nil {
				line = out
			}
		}
	}
	params, _ := msg["params"].(map[string]any)
	if params == nil || params["name"] != "register" {
		return line
	}
	if lastClientInfo != nil {
		params["clientInfo"] = lastClientInfo
	}
	args, _ := params["arguments"].(map[string]any)
	if args == nil {
		args = map[string]any{}
		params["arguments"] = args
	}
	sharedAntigravity := antigravityBridgeMarked(params)
	var touched bool
	if sharedAntigravity {
		delete(args, "pid")
		delete(args, "session_id")
		touched = true
	}
	// Host, cwd and branch are observed for every harness; session id, title and
	// surface come from Claude Code's on-disk sidecar and so are Claude-only.
	// Anything the caller already filled in wins: we only supply what is blank.
	for k, v := range sessionContext(clientIs("claude")) {
		if remoteSession {
			break // host, cwd and branch are this machine's, and the caller is not on it
		}
		if sharedAntigravity && (k == "cwd" || k == "branch" || k == "session_id") {
			continue // the bridge has no working directory specific to this conversation
		}
		if cur, ok := args[k].(string); ok && cur != "" {
			continue
		}
		args[k] = v
		touched = true
	}
	for _, e := range identityEnv {
		if !clientIs(e.harness) {
			continue
		}
		v := os.Getenv(e.env)
		if v == "" {
			continue
		}
		if cur, ok := args[e.field].(string); ok && cur != "" {
			continue // the agent already said; it knows better
		}
		args[e.field] = v
		touched = true
	}
	// The bridge's own pid is the session's liveness, so the agent never has to
	// find one.
	//
	// pid drives the sweep's dead-agent detection (kill(pid,0) plus start-time).
	// Left to the model it is either absent. `"pid": 0`, which suppresses the
	// proc_alive signal entirely, or wrong: a live glm-4.6 run sent the literal
	// string "$$", failed, then shelled out to `echo $$` to recover.
	//
	// This process is the better answer regardless. It is spawned when the
	// session starts and exits when the session ends, so "is this pid alive" and
	// "is this agent still connected" are the same question. The harness's own
	// pid is not reachable: harnesses wrap the bridge, so the parent is a
	// watchdog or a launcher, not the agent.
	//
	// Except for a caller that is not here, where this process's liveness
	// answers the wrong question. One tunnel serves many conversations and
	// outlives all of them, so a browser tab closed last week would read as
	// alive for as long as the tunnel runs. No pid suppresses the proc_alive
	// signal, which leaves `last_coordination_at` to say whether a remote
	// participant is still about: the only evidence there actually is.
	if cur, ok := args["pid"].(float64); (!ok || cur == 0) && !remoteSession && !sharedAntigravity {
		args["pid"] = os.Getpid()
		touched = true
	}
	// The NONCE, which is the credential the agent cannot be relied on to keep.
	//
	// See mcpstdio_nonce.go for why this belongs to the bridge. Briefly: the
	// nonce exists to survive a context ending, and it is the agent's context
	// that holds it, so it does not. The bridge is the only party here with a
	// memory that spans sessions.
	//
	// Same rule as every other field above: what the agent supplied wins, and
	// this only fills a blank. A supplied nonce is remembered too, so an agent
	// that manages its own credential once does not have to manage it twice.
	nonceBefore, _ := args["nonce"].(string)
	hadRecovery := args["recovery_nonces"] != nil
	if statedNonce != nil {
		*statedNonce = nonceBefore != "" || hadRecovery
	}
	pinned := pinnedNonce()
	if sharedAntigravity || secondary {
		pinned = "" // a process-wide credential cannot identify a conversation
	}
	if !managed {
		if err := enrichNonce(args, pinned, registrationNonceScope(params)); err != nil {
			return nonceCacheRefusal(line, err)
		}
	}
	nonceAfter, _ := args["nonce"].(string)
	_, hasRecovery := args["recovery_nonces"]
	if nonceBefore != nonceAfter || (!hadRecovery && hasRecovery) {
		touched = true
	}
	// DIBS_HARNESS names the harness when its MCP client will not.
	//
	// Most clients identify themselves at initialize and this never fires. Some
	// announce their SDK instead: hermes uses the official Python SDK and arrives
	// as {"name":"mcp","version":"0.1.0"}, which reads as `harness: mcp` on the
	// board: useless on a mixed fleet, and identical for every Python-SDK
	// client.
	//
	// This is set in the harness's own MCP server config (hermes, codex and
	// opencode all support an `env` block there), so it is stated once by the
	// person wiring Dibs up, not guessed per call and never asked of the model.
	// Deriving it from the parent process was tried and removed: harnesses wrap
	// the bridge: hermes under tools/mcp_stdio_watchdog.py, Claude Desktop under
	// a `disclaimer` helper, so the parent is never the harness.
	if h := strings.TrimSpace(os.Getenv("DIBS_HARNESS")); h != "" {
		if cur, ok := args["harness"].(string); !ok || cur == "" {
			args["harness"] = h
			touched = true
		}
	}
	// Last resort for session_id, and the thing that makes reattach work at
	// all outside Claude Code.
	//
	// Reattach keys on (name, session_id). session_id is an ARGUMENT, so it
	// only gets set if the model types it, and models do not: a live opencode
	// run sent `"session_id":""` every time, so three consecutive runs of the
	// same agent produced oc-alpha, oc-alpha-2 and oc-alpha-3. A question sent
	// to the second was invisible to the third: the agent's own address changed
	// underneath it, silently.
	//
	// The bridge process is the right thing to key on. Harnesses spawn one
	// stdio bridge per session and hold it for that session's lifetime,
	// opencode's MCP.connectLocal passes no session identifier of its own, just
	// process.env plus user config, so there is nothing else to observe. THIS
	// PROCESS is the session: re-registering inside it reattaches, while a
	// genuinely new session gets a new bridge and correctly gets a new agent.
	//
	// sessionID(), NOT bridgeSessionID(), and the difference is the whole wake
	// path for Claude Code.
	//
	// sessionID() prefers the harness's OWN session id, read from the sidecar it
	// writes at ~/.claude/sessions/<pid>.json, and falls back to the bridge's
	// `host-<ppid>` only when there is nothing better. This line called the
	// fallback directly, so an agent registered under `host-<ppid>` as its
	// PRIMARY session id, while its lifecycle hooks quote the harness session id
	// the sidecar names. Those never match, so hook_poll resolved that agent to
	// nobody and its mail was never delivered by a wake.
	//
	// Worse, it could not heal. The ambient repair binds the id from
	// `_meta com.dibs/session`, which is this same correct value and is already
	// sent on every call, but it only binds when the agent has NO session id.
	// The primary was already filled with the wrong one, so the repair was
	// permanently a no-op and the agent stayed unreachable for the life of the
	// board. Measured on this project's own board: register bound `host-5360`
	// while the sidecar and the hooks both said
	// 19d67315-7718-491e-be3f-3864f577eeed.
	//
	// The fallback still matters and is unchanged for harnesses that write no
	// sidecar: opencode passes no session identifier at all, and the bridge
	// process is the right thing to key on there.
	if cur, ok := args["session_id"].(string); !ok || cur == "" {
		// A relayed conversation's session is the one the client named, and
		// `host-<ppid>` here would key every ChatGPT conversation coming
		// through one tunnel to the same id: they would reattach to each
		// other's agent. Absent, nothing is filled in, because the
		// documentation for that field says to tolerate its absence and a
		// made-up id is worse than none.
		switch {
		case !remoteSession && !sharedAntigravity:
			args["session_id"] = sessionID()
			touched = true
		case remoteRegisterSession != "":
			args["session_id"] = remoteRegisterSession
			touched = true
		}
	}
	if !touched && lastClientInfo == nil {
		return line
	}
	// Again, after the fill-in: the cwd the sidecar supplies is the
	// spelling the person typed, and it is compared like any other.
	canonicalisePathArgs(params)
	// AND THE REPOSITORY, AGAIN. The identity above was computed while the
	// register's cwd was blank, from the bridge's own process directory;
	// the sidecar has since named the session's real checkout, and a hub on
	// another machine recorded that directory beside the wrong repository
	// (or none), so every claim made there carried the wrong
	// repository-relative key. Round sixteen of the pre-release review.
	if !remoteSession {
		stampRepo(params)
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return line // never drop a request because enrichment failed
	}
	return out
}

var appShellThreadOwner = harnessenv.AppShellThreadOwner

// stampLocalBridgeSurface takes the app from the process tree. Native Codex
// calls supply threadId themselves. A bridge started by a shell tool sees no
// app MCP metadata, but that shell inherits Codex's own thread identifier.
func stampLocalBridgeSurface(params, meta map[string]any) {
	surface := bridgeSurface()
	if surface == "" {
		return
	}
	meta[mcp.SurfaceMetaKey] = surface
	if surface != harnessenv.ChatGPTApp {
		return
	}
	thread, _ := meta["threadId"].(string)
	session, _ := meta[mcp.SessionMetaKey].(string)
	args, _ := params["arguments"].(map[string]any)
	explicit, _ := args["session_id"].(string)
	if strings.TrimSpace(thread) != "" || strings.TrimSpace(session) != "" || strings.TrimSpace(explicit) != "" {
		return
	}
	if id := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID")); core.LooksLikeThreadID(id) &&
		appShellThreadOwner(os.Getpid()) {
		meta["threadId"] = id
	}
}

// Only Claude's published identity is stable. The parent placeholder is
// evidence for one call while the sidecar is absent or being rewritten.
var knownSessionID atomic.Pointer[string]

func sessionID() string {
	if id := knownSessionID.Load(); id != nil {
		return *id
	}
	if side, _, ok := readClaudeSidecar(clientIs("claude")); ok && side.SessionID != "" {
		knownSessionID.CompareAndSwap(nil, &side.SessionID)
		return *knownSessionID.Load()
	}
	return bridgeSessionID()
}

// servedThread is the harness thread this bridge is running inside, as the
// harness names it on native tool calls (`_meta.threadId`). It is what the
// self-wake stream says it serves, in
// preference to the process-derived session id: the daemon measures a
// thread against the agent's current session, and a bridge left behind by
// an identity the hooks moved to another thread must not go on waking the
// thread it serves. Found by the pre-release review, round sixty.
var servedThread struct {
	mu sync.Mutex
	id string
}

func noteThread(id string) {
	servedThread.mu.Lock()
	defer servedThread.mu.Unlock()
	servedThread.id = id
}

func threadServed() string {
	servedThread.mu.Lock()
	defer servedThread.mu.Unlock()
	return servedThread.id
}

// streamSession is the session a self-wake stream says it serves: the
// thread the harness named, else the bridge's own session id.
func streamSession() string {
	if tid := threadServed(); tid != "" {
		return tid
	}
	return sessionID()
}

// repoMeta resolves the checkout the call is about, on this machine, for a
// hub that may be elsewhere. The cwd is the one the call names (register and
// update carry it) or the session's own; a call about no directory sends
// nothing rather than a guess.
func repoMeta(params map[string]any) map[string]string {
	cwd := ""
	if args, ok := params["arguments"].(map[string]any); ok {
		cwd, _ = args["cwd"].(string)
	}
	if strings.TrimSpace(cwd) == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	id := paths.Identify(paths.Canonical(cwd))
	dir, remote, roots, ok := id.Identity()
	if !ok && id.WorktreeID == "" {
		// Not a checkout, and the directory is still where this caller
		// is: resume has no other way to say so.
		return repoFields(runtime.GOOS, "", "", "", "", paths.Canonical(cwd))
	}
	return repoFields(runtime.GOOS, dir, remote, roots, id.WorktreeID, paths.Canonical(cwd))
}

// repoFields is the checkout as it travels: the two PATHS spelled the way
// every other path this bridge sends is, and the remote and the root
// commits untouched, because those are fingerprints and not paths.
//
// SPELLED LIKE THE CLAIM, or the two never meet. The claim arguments go
// through portableSpelling and this did not, so a Windows bridge sent the
// hub `C:/work/repo/file.go` beside a checkout at `C:\work\repo`: the
// root is not a prefix of the path any more, the claim records an empty
// repository-relative path, and the portable rule that exists so a
// conflict is seen across two clones of one project never fires. Round
// forty-one of the pre-release review.
func repoFields(goos, dir, remote, roots, root, cwd string) map[string]string {
	return map[string]string{
		"dir": spellFor(goos, dir), "remote": remote, "roots": roots,
		"root": spellFor(goos, root),
		// AND WHERE THE CALLER IS, which some calls cannot say for
		// themselves: `resume` takes a nonce and nothing about location,
		// so an agent that registered on a desktop and resumed on a
		// laptop kept the desktop's directory and repository identity.
		// Its new claims then had no repository-relative key and two
		// agents held one tracked file in clones of one project, and its
		// wakes named a directory on the machine it had left. Round
		// fifty-four of the pre-release review.
		"cwd": spellFor(goos, cwd),
	}
}

// hookCWD names the hook tools whose `cwd` argument means "the directory
// the harness is working in". It is deliberately not every tool with a cwd:
// `register` and `update` take theirs from the harness's own sidecar where
// there is one, and that answer is better than this process's.
var hookCWD = map[string]bool{
	"guard_path": true, "hook_poll": true, "hook_session": true, "hook_blocked": true,
}

// supplyWorkingDirectory fills in a hook call's `cwd` when the caller left
// it blank, from the directory this bridge runs in.
//
// The bridge is spawned by the harness and inherits its working directory,
// so this process's cwd IS the harness's, resolved and spelled the way the
// daemon compares it. The argument's job is to find the agent when the
// harness's session id differs from the registered one, and a blank one
// finds nothing.
//
// This exists because the rule moved. The opencode plugin used to measure
// and canonicalise its own cwd and send it; it is a transport now and
// states nothing about this machine, which is the point. A rule the
// transport dropped has to land somewhere, and the bridge is the one place
// that knows the answer for every harness at once. `repoMeta` has made the
// same fallback for the `_meta` stamp all along, so the two now agree by
// construction rather than by both being right.
func supplyWorkingDirectory(params map[string]any) {
	name, _ := params["name"].(string)
	if !hookCWD[name] {
		return
	}
	args, _ := params["arguments"].(map[string]any)
	if args == nil {
		return
	}
	if cur, _ := args["cwd"].(string); strings.TrimSpace(cur) != "" {
		return // the caller said; canonicalisePathArgs will spell it
	}
	wd, err := os.Getwd()
	if err != nil {
		return // no directory to offer is better than a wrong one
	}
	args["cwd"] = wd
}

// stampRepo puts the checkout the call's cwd names into `_meta`, replacing
// what an earlier pass wrote, or removing it when the cwd names no checkout:
// a stale identity beside a corrected directory is worse than none.
func stampRepo(params map[string]any) {
	meta, _ := params["_meta"].(map[string]any)
	if meta == nil {
		return
	}
	if repo := repoMeta(params); repo != nil {
		meta[mcp.RepoMetaKey] = repo
		return
	}
	delete(meta, mcp.RepoMetaKey)
}

// pathArgs names, per tool, the arguments that are paths on THIS machine.
var pathArgs = map[string][]string{
	"claim":         {"path"},
	"release":       {"path"},
	"force_release": {"path"},
	"guard_path":    {"path", "cwd"},
	"hook_poll":     {"cwd"},
	"hook_session":  {"cwd"},
	"hook_blocked":  {"cwd"},
	// The working directory an agent states at registration, or corrects,
	// is compared against the repository root the bridge resolves for it
	// (repoMeta canonicalises), and against what a remote hub records: a
	// macOS checkout registered as /tmp/repo beside a root of
	// /private/tmp/repo had its index shipment refused for naming a root
	// that was not the agent's. Round nine of the pre-release review.
	"register": {"cwd"},
	"update":   {"cwd"},
	// THE STRONGEST SIGNAL AN AGENT GIVES, and it was the one path
	// argument nobody canonicalised: `declare` was not in this table at
	// all, so a Windows agent's `C:\repo\pkg` never met the `C:/repo`
	// root its own registration recorded and could be made relative to
	// nothing, and a macOS agent's /tmp spelling had the same problem
	// against a resolved /private/tmp root. Round forty-two of the
	// pre-release review.
	"declare": {"dirs"},
}

// canonicalisePathArgs resolves a call's path arguments on the machine they
// name, which is this one.
//
// The daemon canonicalises paths at ingress (symlinks, /private) so two
// spellings of one directory meet, and it can only do that for its own
// filesystem: a path from a bridge on another machine names nothing there,
// and resolving it against the hub's disk gave a Linux member's /tmp/repo
// the macOS hub's /private/tmp/repo. So the hub now leaves a remote caller's
// paths alone, and the spelling the agent typed has to meet the spelling its
// bridge registered (os.Getwd, which is resolved) somewhere: here, where the
// filesystem is. Absolute paths only; a relative one is refused by the
// daemon with the hint that explains why, and rewriting it here would hide
// that. Round five of the pre-release review, through the two-host suite.
func canonicalisePathArgs(params map[string]any) {
	name, _ := params["name"].(string)
	keys, ok := pathArgs[name]
	if !ok {
		return
	}
	// A PATH NAMED ON SOMEBODY ELSE'S BEHALF IS NOT THIS MACHINE'S TO
	// RESOLVE. force_release with an `agent` quotes the path the board
	// shows, which is the holder's spelling on the holder's machine;
	// resolving it here turned a Linux agent's /tmp/repo/file.go into
	// this Mac's /private/tmp/repo/file.go and the daemon then found no
	// such claim. Round forty-six of the pre-release review.
	if name == "force_release" {
		if args, _ := params["arguments"].(map[string]any); args != nil {
			if who, _ := args["agent"].(string); who != "" {
				return
			}
		}
	}
	args, _ := params["arguments"].(map[string]any)
	if args == nil {
		return
	}
	for _, k := range keys {
		switch v := args[k].(type) {
		case string:
			if p := canonicaliseOne(v); p != "" {
				args[k] = p
			}
		case []any:
			// `dirs` is a list, and a list of paths needs the same
			// treatment one path does. A relative entry is left alone:
			// declare accepts one, relative to the agent's own root.
			for i, e := range v {
				if p := canonicaliseOne(e); p != "" {
					v[i] = p
				}
			}
		}
	}
}

// canonicaliseOne is one path argument resolved here and spelled the way
// this machine's paths travel, or "" when it is not an absolute path this
// side should touch.
func canonicaliseOne(v any) string {
	p, _ := v.(string)
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	return portableSpelling(paths.Canonical(p))
}

// portableSpelling is how this machine's paths travel: with `/` as the
// separator when this is a Windows machine, and untouched otherwise, since
// a backslash is an ordinary character in a unix filename. The bridge is
// the one place that knows which; a daemon on another machine cannot tell
// a Windows spelling from a unix name with a backslash in it. Round
// thirteen of the pre-release review.
func portableSpelling(p string) string { return spellFor(runtime.GOOS, p) }

// spellFor is portableSpelling with the platform named, so a test on any
// machine can ask what a Windows bridge sends.
func spellFor(goos, p string) string {
	if goos != "windows" {
		return p
	}
	return strings.ReplaceAll(p, "\\", "/")
}

// The bridge's successful ancestry observation is cached for its lifetime.
// Failed inventories remain unknown and may be retried by a later request.
var detectedSurface = func(ctx context.Context) (string, error) {
	return harnessenv.DetectContext(ctx, os.Getpid())
}

// bridgeSurface is what the bridge states as its app. A Codex that is NOT under
// the app states that too, rather than nothing: a thread started in the app
// and later run from a terminal has moved, and a blank would leave the board
// believing it still lives in the app (identity fields merge, so a blank
// changes nothing), which would have every wake open the app on a thread the
// operator is driving somewhere else.
func bridgeSurface() string {
	wait := time.NewTimer(bridgeSurfaceBudget)
	defer wait.Stop()
	select {
	case <-bridgeAncestry.prime():
	case <-wait.C:
	}
	s, known := bridgeAncestry.result()
	if !known {
		return "" // unavailable is not evidence of a terminal or an app
	}
	if s != "" {
		return s
	}
	if clientIs("codex") {
		return harnessenv.CodexOutsideApp
	}
	return ""
}
