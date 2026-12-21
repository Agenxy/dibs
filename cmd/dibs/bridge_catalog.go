// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/json"
	"sync"

	"github.com/agenxy/dibs/internal/mcp"
)

// This records the complete catalog after a successful stdout write, from the
// daemon or an explicitly marked compiled bootstrap. Both are bytes the harness
// holds; neither proves host adoption or that the board was connected.
var servedCatalog struct {
	sync.Mutex
	hash     string
	revision uint64
}

func catalogServed() (string, uint64) {
	servedCatalog.Lock()
	defer servedCatalog.Unlock()
	return servedCatalog.hash, servedCatalog.revision
}

func restoreCatalog(hash string, revision uint64) {
	servedCatalog.Lock()
	defer servedCatalog.Unlock()
	servedCatalog.hash, servedCatalog.revision = hash, revision
}

func catalogOnReply(changed chan<- struct{}, next func([]byte, []byte)) func([]byte, []byte) {
	// The single stdin loop in runBridge invokes this callback synchronously through forward.
	var lastDigest [sha256.Size]byte
	var lastHash string
	return func(request, reply []byte) {
		next(request, reply)
		if methodOf(request) != "tools/list" {
			return
		}
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		var res struct {
			ID     json.RawMessage `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result struct {
				Tools      json.RawMessage `json:"tools"`
				NextCursor string          `json:"nextCursor"`
			} `json:"result"`
		}
		if json.Unmarshal(request, &req) != nil || json.Unmarshal(reply, &res) != nil ||
			string(req.ID) != string(res.ID) || len(req.ID) == 0 || len(res.Error) > 0 ||
			res.Result.NextCursor != "" {
			return
		}
		// Repeated lists carry the same catalog with a new request ID. Keep
		// its digest and rebuild the canonical fingerprint when the bytes move.
		digest := sha256.Sum256(res.Result.Tools)
		if lastHash == "" || digest != lastDigest {
			var tools []any
			if json.Unmarshal(res.Result.Tools, &tools) != nil || tools == nil {
				return
			}
			lastDigest, lastHash = digest, mcp.FingerprintTools(tools)
		}
		servedCatalog.Lock()
		if servedCatalog.hash != lastHash {
			servedCatalog.hash = lastHash
			servedCatalog.revision++
		}
		servedCatalog.Unlock()
		// The existing event-driven metadata worker reports even if the
		// harness makes no later call. No timer, agent token or model contact.
		select {
		case changed <- struct{}{}:
		default:
		}
	}
}
