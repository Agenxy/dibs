// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

// The release is local to the connection that already owns both watches.
// A direct tool call to the daemon cannot close a bridge's connection.
func (b *bridgeBootstrap) releaseRecoveryWatch(line []byte, req *http.Request) bool {
	in, ok := parseBridgeCredentialInput(line)
	if !ok || in.tool != "recover_agent" || in.args["release_source_watch"] != true {
		return false
	}
	source, _ := in.args["agent"].(string)
	token, _ := in.args["token"].(string)
	if _, supplied := in.args["token"]; !supplied {
		token, _ = strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	}
	result := core.Result{
		"code":    "E_INBOX_WATCH_RELEASE",
		"message": "this bridge could not release the original inbox watch",
		"hint": "use recover_agent with only release_source_watch:true, the exact source agent ID, " +
			"and the replacement credential on the session's bridge that holds both watches",
	}
	// Validate the whole operation before stopping a stream. In particular a
	// release mixed with a preview or approval is never treated as either.
	for key := range in.args {
		switch key {
		case "release_source_watch", "agent", "token":
		default:
			writeWatchReleaseReply(b.out, line, result)
			return true
		}
	}
	if b.watcher != nil && in.message["jsonrpc"] == "2.0" && b.watcher.releaseSource(source, token) {
		result = core.Result{
			"ok": true, "watch_release_requested": true,
			"hint": "ask the coordinator to preview merge_agents after a full idle window from the source watch closing",
		}
	}
	writeWatchReleaseReply(b.out, line, result)
	return true
}

func writeWatchReleaseReply(out *syncWriter, line []byte, result core.Result) {
	body, _ := json.Marshal(result)
	reply, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": idOf(line), "result": map[string]any{
			"isError": result["ok"] != true,
			"content": []map[string]any{{"type": "text", "text": string(body)}},
		},
	})
	out.line(reply)
}

func (iw *inboxWatcher) releaseSource(id, token string) bool {
	session := streamSession()
	iw.mu.Lock()
	defer iw.mu.Unlock()
	source := iw.streams[id]
	if id == "" || source == nil || session == "" || source.session != session || token == "" {
		return false
	}
	for _, watcher := range iw.streams {
		if watcher != source && watcher.session == session && sameBridgeCredential(watcher.token, token) {
			iw.stopSource(source)
			return true
		}
	}
	return false
}

// Caller holds iw.mu. Drop the carried watch as well as its live transport,
// so an in-place bridge upgrade cannot open it again from an old cursor.
func (iw *inboxWatcher) stopSource(source *inboxStream) {
	source.released = true
	source.cancel()
	delete(iw.streams, source.key)
	delete(iw.native, source.token)
	delete(iw.failedOffers, source.key)
	iw.arrivals = slices.DeleteFunc(iw.arrivals, func(arrival bridgeWakeArrival) bool {
		return arrival.stream == source
	})
	liveWake.mu.Lock()
	delete(liveWake.streams, source.key)
	liveWake.mu.Unlock()
}
