// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every tool declares `required` in its schema, and for a long time nothing
// enforced it. Arguments unmarshal into one struct, so an omitted parameter
// became that field's zero value and the handler answered about the zero value
// as though the caller had supplied it.
//
// Found by making the mistake: acknowledging an announcement with `serial`
// instead of `msg_serial` returned "no announcement at serial 0": a serial
// that appears nowhere in the request. The obvious reading is that the
// announcement is gone, and the actual fault, a parameter name, is not
// mentioned at all. A confident and specific error for a cause that is fiction.
func TestAMisnamedParameterIsNamed(t *testing.T) {
	for _, c := range []struct {
		tool, args string
		want       []string
	}{
		{
			"ack_announcement", `{"token":"t","serial":14}`,
			[]string{"msg_serial", "serial", "does not take"},
		},
		{
			"respond", `{"token":"t","serial":22,"disposition":"answer"}`,
			[]string{"msg_serial", "serial"},
		},
		// A plain omission names what is missing and does not invent a culprit.
		{"claim", `{"token":"t"}`, []string{"path", "mode"}},
		// An explicit null is not an answer.
		{"ack_announcement", `{"token":"t","msg_serial":null}`, []string{"msg_serial"}},
	} {
		err := checkRequired(c.tool, json.RawMessage(c.args), "", "")
		if err == nil {
			t.Errorf("%s(%s): accepted a call missing a required parameter", c.tool, c.args)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s(%s): error %q does not mention %q", c.tool, c.args, err, want)
			}
		}
	}
}

// Enforcement must not break the calls that are correct: including the two
// legitimate ways a token arrives.
func TestValidCallsAreNotRejected(t *testing.T) {
	for _, c := range []struct {
		tool, args, bearer string
	}{
		{"check_in", `{"token":"t"}`, ""},
		// The token may come from the Authorization header instead of the
		// arguments object, and the arguments object alone cannot see it.
		{"check_in", `{}`, "t"},
		{"claim", `{"token":"t","path":"/x","mode":"exclusive"}`, ""},
		{"ack_announcement", `{"token":"t","msg_serial":14}`, ""},
		// hook_poll requires session_id, but an EMPTY one is legitimate: the
		// documented fallback is that a harness whose session id differs from
		// the registered one is found by cwd instead. Present-but-empty is an
		// answer; absent is not. Enforcement must not collapse the two, because
		// that would break every harness relying on the fallback.
		{"hook_poll", `{"session_id":"","cwd":"/work","event":"Stop"}`, ""},
		{"hook_poll", `{"session_id":"s1","event":"Stop"}`, ""},
	} {
		if err := checkRequired(c.tool, json.RawMessage(c.args), c.bearer, ""); err != nil {
			t.Errorf("%s(%s) bearer=%q: rejected a valid call: %v", c.tool, c.args, c.bearer, err)
		}
	}
}

// The index is derived from toolDefs rather than restated, so a tool cannot
// declare one contract in its schema and be held to another. This checks the
// derivation actually found the schemas: an empty map would make every check
// above vacuously pass.
func TestRequiredIsDerivedFromTheSchemasThemselves(t *testing.T) {
	if len(requiredParams()) < 10 {
		t.Fatalf("only %d tools have required params indexed: the derivation is broken, "+
			"and every enforcement test above would pass vacuously", len(requiredParams()))
	}
	for tool, req := range requiredParams() {
		known := map[string]bool{}
		for _, p := range knownParams()[tool] {
			known[p] = true
		}
		for _, r := range req {
			if !known[r] {
				t.Errorf("%s requires %q but does not declare it as a property. "+
					"a parameter no caller can satisfy", tool, r)
			}
		}
	}
}

// The shipped hook definitions must satisfy the schemas they call.
//
// Nothing connected the two before: hooks.json is data, the schemas are Go, and
// a rename on either side would be found by an operator whose edits stopped
// being guarded: a silent failure, since guard_path fails open by design.
//
// Enforcement of `required` made this worse before it made it better: with the
// schemas now actually binding, a hook that omits a required parameter goes
// from "quietly wrong" to "hard error at every edit". So the two artifacts get
// checked against each other here.
func TestShippedHooksSatisfyTheSchemasTheyCall(t *testing.T) {
	// BOTH LAYOUTS. This globbed `plugins/*/hooks/hooks.json` and said in a
	// comment that Codex uses it, and Codex does not: it reads a hooks.json at
	// the ROOT of its config directory, which is how the plugin ships it. So the
	// one plugin whose hooks carry required parameters was outside the test that
	// checks required parameters, and removing `session_id` from every Codex
	// hook would have left this green. hookschema_test.go sees both layouts and
	// checks only the keys that are present, so neither noticed.
	var files []string
	for _, pat := range []string{
		"../../plugins/*/hooks/hooks.json", // Claude Code
		"../../plugins/*/hooks.json",       // Codex
	} {
		found, _ := filepath.Glob(pat)
		files = append(files, found...)
	}
	if len(files) == 0 {
		t.Skip("no shipped hook definitions to check")
	}

	seen := 0
	where := ""
	var walk func(any)
	walk = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			if v["type"] == "mcp_tool" {
				tool, _ := v["tool"].(string)
				input, _ := v["input"].(map[string]any)
				args, _ := json.Marshal(input)
				seen++
				// The bearer token is supplied by the host's MCP config, not by
				// the hook, so hooks legitimately omit it.
				if err := checkRequired(tool, args, "hook-supplied-token", ""); err != nil {
					t.Errorf("%s calls %s but the schema rejects it: %v", where, tool, err)
				}
				if _, known := knownParams()[tool]; !known {
					t.Errorf("%s calls %q, which is not a tool this server serves:\n"+
						"  a hook wired to a tool that does not exist fails silently at runtime,\n"+
						"  which is indistinguishable from the hook never having been written",
						where, tool)
				}
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	for _, f := range files {
		raw, err := os.ReadFile(f) // #nosec G304 -- a repo path from a glob
		if err != nil {
			t.Errorf("cannot read %s: %v", f, err)
			continue
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Errorf("%s is not valid JSON: %v", f, err)
			continue
		}
		where = f
		walk(doc)
	}

	if seen == 0 {
		t.Error("found no mcp_tool hooks to check: the walk is broken, and this " +
			"test would pass no matter how wrong hooks.json got")
	}
}

// A tool the server HANDLES but does not DECLARE is a tool no agent can use.
//
// vouch_child was in exactly that state, and it mattered more than a missing
// entry usually would. register's `parent` parameter told agents "you
// inherit its agents and do not join, queue or count separately", but lineage
// grants nothing unless the parent vouched with a one-time nonce, and
// vouch_child, the only way to issue one, was absent from tools/list. So the
// documented inheritance was unreachable: every subagent naming a parent got
// none of what the parameter promised, silently, and was queued like a stranger.
//
// Nothing failed. That is the point: a capability that quietly does nothing
// reads as a capability that works.
func TestEveryDispatchedToolIsDeclared(t *testing.T) {
	src, err := os.ReadFile("mcp.go")
	if err != nil {
		t.Fatalf("reading mcp.go: %v", err)
	}
	declared := map[string]bool{}
	for _, d := range toolDefs() {
		if n, _ := d["name"].(string); n != "" {
			declared[n] = true
		}
	}
	// MCP protocol methods and Go type-switch cases share the `case "x":` shape;
	// only names that map to a core op are tools.
	protocol := map[string]bool{
		"initialize": true, "ping": true, "string": true, "bool": true,
		"number": true, "float64": true, "int": true,
	}

	re := regexp.MustCompile(`case "([a-z_]+)":`)
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		name := m[1]
		if protocol[name] || declared[name] {
			continue
		}
		t.Errorf("%q is dispatched but not in toolDefs: it is absent from tools/list, "+
			"so no agent can discover or call it, and nothing reports that", name)
	}

	if len(declared) < 30 {
		t.Errorf("only %d tools declared: the parse is broken and this test would "+
			"pass vacuously", len(declared))
	}
}

// A call that quietly does nothing is worse than a call that fails.
//
// The unknown-argument check used to live behind "and something required is
// missing", so a WELL-FORMED call carrying a misnamed field was answered
// {"ok": true} and changed nothing. update accepts only "description";
// update(pid: 1234) reported success and did not touch the agent. Found by
// driving a real board and wondering why three agents stayed stale after I had
// just pointed them at live processes.
//
// This is the worst failure this server can produce. An agent cannot see the
// board it is not looking at: its only evidence that anything happened is
// what these tools return. Answering "ok" for work not done means the agent
// proceeds on it, and the entire product is other agents trusting that.
func TestAWellFormedCallWithAMisnamedFieldIsRefused(t *testing.T) {
	for _, c := range []struct{ tool, args, want string }{
		// The one that was actually found, and the shape of it: every required
		// field present, so nothing was "missing", and a typo rides along free.
		{"update", `{"token":"t","pid":1234}`, "pid"},
		{"update", `{"token":"t","desc":"x"}`, "desc"},
		{"declare", `{"token":"t","text":"x","urgency":"high"}`, "urgency"},
	} {
		err := checkRequired(c.tool, []byte(c.args), "", "")
		if err == nil {
			t.Errorf("%s(%s) was accepted: a field the tool does not take was "+
				"ignored and the caller told it succeeded", c.tool, c.args)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the refusal must name the offending field %q, got: %v",
				c.tool, c.want, err)
		}
		// It must also say nothing happened. "Invalid argument" leaves an agent
		// unsure whether it half-applied.
		if !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("%s: the refusal must say nothing was changed, got: %v", c.tool, err)
		}
	}
}

// And a correct call must still be a correct call: strictness that rejects
// valid work is a worse bug than the one it fixes.
func TestValidCallsAreStillAccepted(t *testing.T) {
	for _, c := range []struct{ tool, args string }{
		{"update", `{"token":"t","description":"new"}`},
		{"declare", `{"token":"t","text":"doing the thing"}`},
		// Session-addressed hook tools do not declare "token" and our own
		// shipped hooks send it: authentication is orthogonal to the domain
		// schema and must not be read as a misnamed field.
		{"hook_poll", `{"token":"t","session_id":"s","event":"Stop"}`},
		{"guard_path", `{"token":"t","session_id":"s","path":"/tmp/x"}`},
	} {
		if err := checkRequired(c.tool, []byte(c.args), "", ""); err != nil {
			t.Errorf("%s(%s) was refused: %v", c.tool, c.args, err)
		}
	}
}

// Everything the bridge injects must be a parameter the tool declares.
//
// `dibs mcp-stdio` enriches register with what it can discover about the
// caller: cwd, branch, host, harness, surface, session id, title. Three of
// those (surface, harness, host) were never in the schema. The server stored
// them anyway, so nothing looked broken; but no agent could discover them, no
// documentation described them, and the moment unknown arguments started being
// REFUSED rather than ignored, the bridge's own calls were rejected. Every
// real harness path, opencode, codex, pi, went through that call.
//
// A schema that under-describes its tool is not a smaller problem than one
// that over-describes it. This pins the two together.
func TestTheBridgeOnlySendsFieldsTheSchemaDeclares(t *testing.T) {
	// Kept as a literal list rather than parsed out of cmd/dibs: this must
	// fail when somebody ADDS an injection there, and a parser that follows
	// the source automatically would simply agree with it.
	injected := []string{
		"pid", "cwd", "branch", "host", "harness", "surface", "session_id", "title",
	}
	known := map[string]bool{}
	for _, p := range knownParams()["register"] {
		known[p] = true
	}
	for _, f := range injected {
		if !known[f] {
			t.Errorf("the stdio bridge injects %q into register and the schema does not declare it\n"+
				"  the value is stored but undiscoverable, and strict argument checking will refuse\n"+
				"  every call the bridge makes, which is every real harness", f)
		}
	}
	// And the check has to be looking at something. A typo in the tool name
	// would make this pass against an empty set.
	if len(known) < len(injected) {
		t.Fatalf("register declares %d params, fewer than the %d the bridge injects. "+
			"this test is not reading the schema it thinks it is", len(known), len(injected))
	}
}

// A PreToolUse `command` hook must not be able to fail.
//
// Claude Code treats a non-zero PreToolUse hook as a REJECTION: the tool call
// is blocked. So a hook that shells out has the power to break every Bash
// command the agent issues, and it exercised that power: a `dibs hook-spawn`
// hook shipped against an older `dibs` binary that had no such subcommand,
// which exited 2 AND printed its usage text to stdout, where hook output is
// parsed. Every Bash invocation in that session was rejected. Observed in a
// real session, not reasoned about.
//
// Version skew between a plugin and the binary it calls is the normal state of
// an install that has been upgraded halfway, so the hook has to survive it: run
// the command, emit its output only if it succeeded AND looks like the JSON a
// hook returns, and exit 0 no matter what.
func TestCommandHooksCannotBreakTheToolTheyDecorate(t *testing.T) {
	files, _ := filepath.Glob("../../plugins/*/hooks/hooks.json")
	if len(files) == 0 {
		t.Skip("no shipped hook definitions")
	}
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f) // #nosec G304 -- a repo path from a glob
		if err != nil {
			t.Errorf("cannot read %s: %v", f, err)
			continue
		}
		var doc struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for event, entries := range doc.Hooks {
			for _, e := range entries {
				for _, h := range e.Hooks {
					if h.Type != "command" {
						continue
					}
					// Gemini warns about a failed SessionStart and still runs
					// the prompt, including when a stale binary exits 2 with
					// usage text. Keep this exception on the measured hook.
					if filepath.ToSlash(f) == "../../plugins/gemini-cli/hooks/hooks.json" &&
						event == "SessionStart" && h.Command == "dibs hook-poll" {
						continue
					}
					checked++
					if !strings.Contains(h.Command, "exit 0") {
						t.Errorf("%s %s runs a command hook that can fail:\n  %s\n"+
							"  A non-zero PreToolUse hook BLOCKS the tool call. This must end in\n"+
							"  `exit 0` so a missing or outdated binary degrades to no stamping\n"+
							"  rather than to an agent that cannot run anything.",
							f, event, h.Command)
					}
					if !strings.Contains(h.Command, `case "$out" in`) {
						t.Errorf("%s %s emits its command's stdout unconditionally:\n  %s\n"+
							"  Hook stdout is PARSED. An older binary printed its usage text there\n"+
							"  and the harness tried to read it as a hook decision.", f, event, h.Command)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Error("no command hooks were examined: the walk is broken and this test " +
			"would pass however dangerous the hooks became")
	}
}

// The refusal should name the word this surface uses, when there is one.
//
// k7-b called close_space with `reason`, which is what it is called nearly
// everywhere else, and was told only that `reason` is not accepted. The tool
// does record why a space was closed; the parameter is `note`. The refusal was
// correct and left them to guess, which is a hint that names the fault and not
// the fix, and this repository's rule is that every error carries the
// corrective call.
//
// Deliberately not an alias. Accepting both spellings would put two names for
// one thing into a schema that is the ONLY documentation an agent has.
func TestARefusalNamesTheParameterTheCallerMeant(t *testing.T) {
	err := checkRequired("close_space", []byte(`{"token":"t","space":"s","reason":"done"}`), "", "")
	if err == nil {
		t.Fatal("close_space accepted an argument it does not declare")
	}
	if !strings.Contains(err.Error(), `"reason" is "note"`) {
		t.Errorf("err = %v: it refuses without naming the word this tool uses", err)
	}
	// And a genuinely unknown argument is still just refused, with no invented
	// suggestion: a wrong fix is worse than none.
	err = checkRequired("close_space", []byte(`{"token":"t","space":"s","zzz":1}`), "", "")
	if err == nil {
		t.Fatal("an unknown argument was accepted")
	}
	if strings.Contains(err.Error(), " is ") {
		t.Errorf("err = %v: it invented a suggestion for an argument with no counterpart", err)
	}
	// A synonym the tool does not have either must not be suggested: `note` is
	// not a parameter of check_in, so nothing should be offered.
	err = checkRequired("check_in", []byte(`{"token":"t","reason":"x"}`), "", "")
	if err == nil {
		t.Fatal("check_in accepted an argument it does not declare")
	}
	if strings.Contains(err.Error(), `is "note"`) {
		t.Errorf("err = %v: it offered a parameter this tool does not take", err)
	}
}

// An unknown argument sometimes means the caller wanted a different TOOL.
//
// k7-b called read_mail(agent:…) because read_mail reads like a lister when
// `inbox` is the lister, and check_in(view:…) because `view` is real on `board`.
// Both refusals were correct and neither said where to go. Renaming read_mail is
// the deeper fix and breaks every installed plugin, so the surface stays and the
// error carries the map.
func TestARefusalNamesTheToolTheCallerWanted(t *testing.T) {
	err := checkRequired("read_mail", []byte(`{"token":"t","agent":"k7-b"}`), "", "")
	if err == nil {
		t.Fatal("read_mail accepted an argument it does not declare")
	}
	if !strings.Contains(err.Error(), "inbox lists your mail") {
		t.Errorf("err = %v: it refuses without naming the tool that does this", err)
	}
	err = checkRequired("check_in", []byte(`{"token":"t","view":"compact"}`), "", "")
	if err == nil {
		t.Fatal("check_in accepted an argument it does not declare")
	}
	if !strings.Contains(err.Error(), "board(view:") {
		t.Errorf("err = %v: it does not say where `view` lives", err)
	}
}

// With no known fix for the field, the refusal lists what the tool DOES take.
// A ChatGPT seat ended its turn on a respond call it could not correct: the
// error named the field it sent and told it to "check the tool's schema",
// which was the schema it had already misread.
func TestAnUnknownParameterListsTheAcceptedOnes(t *testing.T) {
	for _, c := range []struct{ tool, args string }{
		{"respond", `{"token":"t","msg_serial":7,"disposition":"done","zzz":"x"}`},
		{"respond", `{"token":"t","zzz":"x"}`},
	} {
		err := checkRequired(c.tool, json.RawMessage(c.args), "", "")
		if err == nil {
			t.Fatalf("%s(%s): accepted an argument it does not declare", c.tool, c.args)
		}
		for _, want := range append([]string{`"zzz"`, "respond takes"}, knownParams()["respond"]...) {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s(%s): error %q does not mention %q", c.tool, c.args, err, want)
			}
		}
	}
	// A known synonym keeps its specific fix instead of the whole list.
	err := checkRequired("close_space", json.RawMessage(`{"token":"t","space":"s","reason":"done"}`), "", "")
	if err == nil || !strings.Contains(err.Error(), `"reason" is "note"`) || strings.Contains(err.Error(), "close_space takes") {
		t.Errorf("synonym fix was replaced by the full list: %v", err)
	}
}
