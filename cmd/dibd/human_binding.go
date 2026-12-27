// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

func registerHumanBindingFlags(fs *flag.FlagSet, o *daemonOpts) {
	o.previewHumanBinding = fs.String("preview-human-binding", "", "preview the exact operator row on a stopped board")
	o.bindHuman = fs.String("bind-human", "", "bind the operator to the selected row on a stopped board")
	o.humanBindingCut = fs.String("human-binding-cut", "", "confirmation cut returned by -preview-human-binding")
}

func humanBindingRequested(fs *flag.FlagSet) bool {
	requested := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "preview-human-binding", "bind-human", "human-binding-cut":
			requested = true
		}
	})
	return requested
}

func humanBindingCommand(fs *flag.FlagSet, o *daemonOpts, out io.Writer) error {
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if fs.NArg() == 0 && seen["dir"] && filepath.IsAbs(*o.dir) {
		dir := filepath.Clean(*o.dir)
		switch {
		case restoreFlags(seen, "preview-human-binding") && *o.previewHumanBinding != "":
			return bindStoppedHuman(dir, *o.previewHumanBinding, "", out)
		case restoreFlags(seen, "bind-human", "human-binding-cut") && *o.bindHuman != "" && *o.humanBindingCut != "":
			return bindStoppedHuman(dir, *o.bindHuman, *o.humanBindingCut, out)
		}
	}
	return errors.New("use dibd -dir <absolute-profile> -preview-human-binding <row-id>, then " +
		"dibd -dir <absolute-profile> -bind-human <row-id> -human-binding-cut <confirmed-cut>")
}

func bindStoppedHuman(dir, id, confirmation string, out io.Writer) error {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return err
	}
	unlock, err := paths.LockBoardDirectory(dir)
	if err != nil {
		return fmt.Errorf("cannot lock the board; stop dibd and its supervisor, then retry: %w", err)
	}
	defer unlock()
	if err := boardbackup.CheckRestoreStart(dir, true); err != nil {
		return err
	}
	limits, err := conversionLimits(dir)
	if err != nil {
		return err
	}
	node, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "node_id"))
	if err != nil {
		return err
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "ledger.jsonl")
	state := core.NewState(string(node), limits)
	cut, err := inspectHumanBindingCut(file, box, state)
	if err != nil {
		return err
	}
	if err := verifyIncidentPreflight(dir, state, false); err != nil {
		return err
	}
	preview, err := state.PreviewHumanBinding(id)
	if err != nil {
		return err
	}
	account := engine.LegacyServingHumanNonce()
	extra := state.Nonces[account]
	created := state.Agents[id].CreatedSerial
	cut = fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %d %q", cut, id, created, account)))
	conflict := state.OpenHumanBindingConflict(id, extra)
	preview["cut"] = cut
	if conflict > 0 {
		preview["conflicting_row"], preview["conflicting_open_asks"] = extra, conflict
		preview["hint"] = "open the current-account mailbox and resolve or withdraw its open requests and questions. " +
			"Then stop the board and preview again"
	}
	if confirmation == "" {
		return json.NewEncoder(out).Encode(preview)
	}
	if confirmation != cut || conflict > 0 {
		if err := json.NewEncoder(out).Encode(preview); err != nil {
			return err
		}
		return errors.New("binding refused. Review the current preview " +
			"and resolve any conflicting open mail before confirming")
	}
	return appendHumanBinding(file, box, state, id, created, out)
}

func inspectHumanBindingCut(path string, box *ledger.Box, state *core.State) (string, error) {
	log, err := ledger.OpenReadOnly(path, state.NodeID, box)
	if err != nil {
		return "", err
	}
	defer func() { _ = log.Close() }()
	torn := false
	log.OnTornTail = func(int, int64) { torn = true }
	if _, err := log.Replay(state); err != nil {
		return "", err
	}
	if torn {
		return "", errors.New("board has an unfinished journal record; verify and repair the stopped board before retrying")
	}
	return fmt.Sprintf("%d:%s", state.Serial, log.HeadHash()), nil
}

func appendHumanBinding(
	path string, box *ledger.Box, state *core.State, id string, created uint64, out io.Writer,
) error {
	// The caller holds the same directory lock from preview through append.
	log, err := ledger.Open(path, state.NodeID, box)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	state = core.NewState(state.NodeID, state.Limits)
	if _, err := log.Replay(state); err != nil {
		return err
	}
	nonce, token := randomSessionToken(), randomSessionToken()
	op := &core.Op{
		Kind: core.OpBindBoardHuman, HumanBindingOffline: true, RecordSeatHold: true,
		AgentID:      id,
		HumanBinding: &core.HumanBinding{Row: id, Created: created},
		MintedNonce:  "human:" + nonce, NewToken: token,
	}
	if err := state.Admit(op); err != nil {
		return err
	}
	now := time.Now()
	if !slices.Contains(state.RequiredFeatures, core.FeatureSeatHold) {
		fence := &core.Op{
			Kind: core.OpRequireV24Features, AgentID: id, RequiredFeatures: []string{core.FeatureSeatHold},
		}
		if _, err := appendStoppedBindingOp(log, state, fence, now); err != nil {
			return err
		}
	}
	result, err := appendStoppedBindingOp(log, state, op, now)
	if err != nil {
		return err
	}
	result["serial"] = state.Serial
	return json.NewEncoder(out).Encode(result)
}

func appendStoppedBindingOp(log *ledger.Ledger, state *core.State, op *core.Op, now time.Time) (core.Result, error) {
	result, _, err := state.Apply(op, now)
	if err != nil {
		return nil, err
	}
	return result, log.Append(state.Serial, now, op)
}

func registerHumanBindingStatus(mux *http.ServeMux, eng *engine.Engine) {
	mux.HandleFunc("GET /api/human-binding-status", func(w http.ResponseWriter, r *http.Request) {
		health, err := eng.HumanBindingHealth(r.Context())
		if err != nil {
			http.Error(w, "operator mailbox status unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(health)
	})
}
