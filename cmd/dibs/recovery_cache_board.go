// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

type recoveryBoardStatus struct {
	Node         string `json:"node"`
	Name         string `json:"name"`
	OpenSeats    *int   `json:"open_seats"`
	ClosedSeats  *int   `json:"closed_seats"`
	OlderBridges *int   `json:"older_bridges"`
}

type recoveryBoardIdentityError struct{ cause string }

func (e *recoveryBoardIdentityError) Error() string { return e.cause }

func readRecoveryBoardStatus(dir, name string) (recoveryBoardStatus, error) {
	var status recoveryBoardStatus
	req, err := http.NewRequest(http.MethodGet, origin()+"/api/recovery-cache-status?name="+url.QueryEscape(name), nil)
	if err != nil {
		return status, err
	}
	secret, err := localSecretIn(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return status, err
		}
		return status, &recoveryBoardIdentityError{
			cause: "the private board credential is unsafe; repair its permissions before retirement",
		}
	}
	req.Header.Set("X-Dibs-Local", secret)
	response, err := daemonClientIn(dir, 2*time.Second).Do(req)
	if err != nil {
		return status, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusUnauthorized {
		return status, &recoveryBoardIdentityError{
			cause: "the local board refused authenticated access; repair that refusal before retirement",
		}
	}
	if response.StatusCode != http.StatusOK {
		return status, fmt.Errorf("board status unavailable (HTTP%d); start or upgrade this local board", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		return status, errors.New("the local board returned an incomplete retirement-status reply")
	}
	if err := validateRecoveryBoardStatus(status, name); err != nil {
		return status, err
	}
	node, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "node_id"))
	if err != nil {
		return status, &recoveryBoardIdentityError{
			cause: "the local profile has no safe board identity; select the intended local DIBS_DIR",
		}
	}
	if status.Node == "" || status.Node != strings.TrimSpace(string(node)) {
		return status, &recoveryBoardIdentityError{
			cause: "the replying board does not match this local profile; nothing was retired",
		}
	}
	return status, nil
}

func validateRecoveryBoardStatus(status recoveryBoardStatus, name string) error {
	if status.Name != name || status.OpenSeats == nil || status.ClosedSeats == nil {
		return errors.New("the local board did not supply complete seat counts for this exact name")
	}
	if *status.OpenSeats < 0 || *status.ClosedSeats < 0 {
		return errors.New("the local board supplied invalid seat counts")
	}
	return nil
}

func authorizeRecoveryRetirement(dir string, o recoveryCacheOptions, r *recoveryCacheReceipt) error {
	status, err := readRecoveryBoardStatus(dir, o.retire)
	if err != nil {
		var identity *recoveryBoardIdentityError
		if !o.offline || errors.As(err, &identity) {
			return fmt.Errorf("cannot ask this local board about open seats: %w; "+
				"--allow-board-unavailable overrides only unavailability, "+
				"never a known open seat or an identity refusal", err)
		}
		r.BoardUnavailable = true
		return nil
	}
	r.OlderBridges = status.OlderBridges
	if *status.OpenSeats > 0 {
		return errors.New("retirement refused: this name still has an open seat on the board (archived seats count as open)")
	}
	return nil
}
