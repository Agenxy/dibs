// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hookcustody"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procinfo"
)

// Prompt is process-local input for exact socket-offer recognition. Never
// marshal this struct, log it, or forward its text/digest to the daemon.
type claudeHookInput struct {
	SessionID  string `json:"session_id"`
	Event      string `json:"hook_event_name"`
	CWD        string `json:"cwd"`
	AgentID    string `json:"agent_id"`
	Prompt     string `json:"prompt"`
	StopActive bool   `json:"stop_hook_active"`
}

const claudeHookDeadline = 2 * time.Second

func (in claudeHookInput) validNativeBoundary() bool {
	return in.AgentID == "" && core.LooksLikeThreadID(in.SessionID) &&
		(in.Event == "Stop" || in.Event == "SessionStart" || in.Event == "UserPromptSubmit")
}

// Every stage, including bounded stdin and native observation, shares one
// deadline. Failure is silent0 for this Claude-only command; Gemini's existing
// error contract and the daemon's legacy mcp_tool hook are unchanged.
func claudeHookPoll(input io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), claudeHookDeadline)
	defer cancel()
	ready := make(chan core.Result, 1)
	go func() { ready <- claudeHookResult(ctx, input) }()
	select {
	case out := <-ready:
		if len(out) != 0 && ctx.Err() == nil {
			raw, err := json.Marshal(out)
			if err == nil && len(raw) < 16*1024 {
				_, _ = os.Stdout.Write(append(raw, '\n'))
			}
		}
	case <-ctx.Done():
	}
	return nil
}

func claudeHookResult(ctx context.Context, input io.Reader) core.Result {
	raw, err := io.ReadAll(io.LimitReader(input, hookInputLimit+1))
	var in claudeHookInput
	if err != nil || len(raw) > hookInputLimit || json.Unmarshal(raw, &in) != nil || !in.validNativeBoundary() {
		return nil
	}
	started, err := procinfo.Inspect(os.Getpid())
	if err != nil {
		return nil
	}
	if _, ok := harnessenv.ClaudeProcessForHook(started.PID, procinfo.Stamp(started.Start), in.SessionID); !ok {
		return nil
	}
	route, err := newBridgeRoute()
	if err != nil {
		return nil
	}
	where, err := credentialRouteFor(route)
	if err != nil || where.profile.joined || where.profile.kind != localtransport.Local || ctx.Err() != nil {
		return nil
	}
	saved, err := hookcustody.Read(where.profile.dir, in.SessionID, where.board)
	if err != nil {
		return nil
	}
	return callClaudeHook(ctx, where, in, saved.Token)
}

func callClaudeHook(ctx context.Context, where bridgeCredentialRoute, in claudeHookInput, token string) core.Result {
	params := map[string]any{"session_id": in.SessionID, "event": in.Event}
	if in.Event == "UserPromptSubmit" && in.Prompt != "" {
		// Keep the normal bounded recovery available if the optional lookup
		// is unsupported or stalls on a busy daemon.
		lookup, cancel := context.WithTimeout(ctx, claudeHookDeadline/4)
		offer := claudeHookRPC(lookup, where, token, mcp.NativeHookOfferMethod, params)
		cancel()
		if matched := matchClaudeSocketOffer(in.Prompt, offer); matched != "" {
			params["offer_identity"] = matched
		}
	}
	return claudeHookRPC(ctx, where, token, mcp.NativeHookPollMethod, params)
}

func matchClaudeSocketOffer(prompt string, offer core.Result) string {
	identity, _ := offer["offer_identity"].(string)
	expected, _ := offer["offer_digest"].(string)
	if identity == "" || expected == "" {
		return ""
	}
	actual := sha256.Sum256([]byte(prompt))
	if hex.EncodeToString(actual[:]) == expected {
		return identity
	}
	return ""
}

func claudeHookRPC(
	ctx context.Context, where bridgeCredentialRoute, token, method string, params map[string]any,
) core.Result {
	// An explicit allowlist, NOT marshaling in: prompt and other harness input
	// cannot accidentally become protocol fields when a new hook field appears.
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, where.origin+"/mcp", bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	secret, err := localSecretIn(where.profile.dir)
	if err != nil || secret == "" {
		return nil
	}
	req.Header.Set("X-Dibs-Local", secret)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := daemonClientForProfile(where.profile.dir, claudeHookDeadline, &where.profile)
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	var reply struct {
		Result core.Result     `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 16*1024+1024))
	if resp.StatusCode != http.StatusOK || decoder.Decode(&reply) != nil ||
		len(reply.Error) != 0 || reply.Result["error"] != nil {
		return nil
	}
	if method == mcp.NativeHookPollMethod {
		event, _ := params["event"].(string)
		return claudeHookVersionContext(reply.Result, event, resp.Header.Get(mcp.DaemonBuildHeader))
	}
	return reply.Result
}

func claudeHookVersionContext(result core.Result, event, daemonBuild string) core.Result {
	if event != "SessionStart" {
		return result
	}
	info, ok := olderClaudePlugin(daemonBuild)
	if !ok {
		return result
	}
	candidate := maps.Clone(result)
	if candidate == nil {
		candidate = core.Result{}
	}
	if hook, ok := candidate["hookSpecificOutput"].(map[string]any); ok {
		candidate["hookSpecificOutput"] = maps.Clone(hook)
	}
	addVersionHookContext(candidate, clientVersionNotice{DaemonBuild: daemonBuild, Clients: []behindClient{info}})
	if raw, err := json.Marshal(candidate); err == nil && len(raw) < 16*1024 {
		return candidate
	}
	return result
}
