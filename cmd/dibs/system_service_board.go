// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

// Route system recognition BEFORE private-board and GUI diagnostics. A person
// outside the dedicated UID may read the root plist but not even stat a board
// child. That is an unmeasured fact, not an unstarted daemon or a GUI repair.
func (d *diagnosis) checkSystemBoardEvidence(dir string) {
	node := d.readSystemBoardNode(dir)
	d.checkUpgradeInventory(dir)
	d.auditPrivateData(dir)
	d.checkHostAuthority(dir)
	d.checkBackup(dir, time.Now())
	d.checkSystemLedger(dir)
	if node != "" {
		d.checkSystemBoardEndpoint(dir, node)
	} else {
		d.warn("authenticated system board not checked", "a verified local node_id is required to compare the running board")
	}
}

func (d *diagnosis) readSystemBoardNode(dir string) string {
	body, err := os.ReadFile(filepath.Join(dir, "node_id")) // #nosec G304 -- public identity in the selected board
	switch {
	case errors.Is(err, os.ErrNotExist):
		d.bad("system board node_id is missing",
			"preserve the whole board and recover its original identity; do not start a new board")
	case err != nil:
		d.warn("system board identity not checked",
			"node_id cannot be read by this account: "+err.Error()+"; inspect as the service account without widening access")
	case strings.TrimSpace(string(body)) == "":
		d.bad("system board node_id is blank",
			"preserve the whole board and recover its original identity; do not invent a replacement")
	default:
		return strings.TrimSpace(string(body))
	}
	return ""
}

func (d *diagnosis) checkSystemLedger(dir string) {
	r, err := verifyChain(filepath.Join(dir, "ledger.jsonl"))
	switch {
	case errors.Is(err, os.ErrPermission):
		d.warn("system board ledger not checked", "read denied; inspect as the service account without widening permissions")
	case err != nil:
		d.bad("system board ledger does not verify: "+err.Error(),
			"preserve the whole board and investigate; do not delete or overwrite the ledger")
	case r.Torn:
		d.warn("system board ledger has an incomplete final record",
			"preserve it; only the daemon holding the board lock may handle an interrupted write")
	default:
		d.ok(fmt.Sprintf("system board ledger chain intact (%d lines)", r.Lines))
	}
}

func (d *diagnosis) checkSystemBoardEndpoint(dir, node string) {
	secret, err := localtransport.ReadPrivateFile(filepath.Join(dir, "local.secret"))
	if err != nil {
		d.warn("authenticated system board not checked", "local secret is unreadable; inspect as the service account")
		return
	}
	client := daemonClientIn(dir, 3*time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodGet, originIn(dir)+"/api/board", nil)
	if err != nil {
		d.warn("authenticated system board not checked", err.Error())
		return
	}
	req.Header.Set("X-Dibs-Local", strings.TrimSpace(string(secret)))
	resp, err := client.Do(req)
	if err != nil {
		d.warn("authenticated system board not checked",
			"administrator: inspect the system job, listener and private logs; "+err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	var board struct {
		Node   string `json:"node"`
		Serial uint64 `json:"serial"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&board); err != nil ||
		resp.StatusCode != http.StatusOK || board.Node == "" {
		d.warn("authenticated system board not checked", "endpoint refused or returned an unrecognized response")
		return
	}
	if board.Node != node {
		d.bad("system listener serves a different board",
			"administrator: verify the exact process, selected directory and listener; never start a second supervisor")
		return
	}
	d.ok(fmt.Sprintf("authenticated system board answers with the expected node at serial %d", board.Serial))
	d.checkSystemIncidentProtection(dir, resp.Header)
}
