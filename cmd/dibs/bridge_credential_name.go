// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"log/slog"

	"github.com/agenxy/dibs/internal/core"
)

type credentialName struct {
	name   string
	serial uint64
}

type credentialNameReply struct {
	OK          bool                   `json:"ok"`
	ID          string                 `json:"id"`
	AgentID     string                 `json:"agent_id"`
	Name        string                 `json:"name"`
	Serial      uint64                 `json:"serial"`
	ResumeMerge *core.ResumeMergeProof `json:"resume_merge,omitempty"`
	Board       struct {
		Serial uint64 `json:"serial"`
		Agents []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"agents"`
	} `json:"board"`
}

func readCredentialNameReply(reply []byte) credentialNameReply {
	var envelope struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	var result credentialNameReply
	if json.Unmarshal(reply, &envelope) != nil || envelope.Result.IsError || len(envelope.Result.Content) == 0 ||
		json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result) != nil {
		return credentialNameReply{}
	}
	return result
}

func (r credentialNameReply) nameFor(tool, id string) credentialName {
	if id == "" {
		return credentialName{}
	}
	if tool == "update" {
		if r.OK && r.ID == id {
			return credentialName{r.Name, r.Serial}
		}
		return credentialName{}
	}
	for _, row := range r.Board.Agents {
		if row.ID == id {
			// Compact rosters elide the name when it is equal to the id.
			name := row.Name
			if name == "" {
				name = id
			}
			return credentialName{name, r.Board.Serial}
		}
	}
	if (tool == "register" || tool == "resume") && r.AgentID == id {
		return credentialName{r.Name, r.Serial}
	}
	return credentialName{}
}

func (n credentialName) save(record *bridgeCredential, priorName string) bool {
	if n.name == "" || (n.serial != 0 && n.serial <= record.NameSerial) {
		return false
	}
	// Older daemons can confirm an update without a serial. Accept the
	// evidence only while the name observed when sending still holds.
	if n.serial == 0 && (record.Name != priorName || record.Name == n.name) {
		return false
	}
	record.Name = n.name
	if n.serial != 0 {
		record.NameSerial = n.serial
	}
	return true
}

func (c *bridgeCredentialCall) rememberBoardName(tool string, reply []byte) {
	switch tool {
	case "update", "check_in":
	default:
		return
	}
	receipt := readCredentialNameReply(reply)
	if receipt.Name == "" && len(receipt.Board.Agents) == 0 {
		return
	}
	_, err := c.store.change(func(record *bridgeCredential) (bool, error) {
		if !sameBridgeCredential(record.Token, c.token) || record.Transport != c.route.activation() {
			return false, nil
		}
		return receipt.nameFor(tool, record.Agent).save(record, c.priorName), nil
	})
	if err != nil {
		// The board already performed the call. A later checkpoint can repair
		// the local cache without asking the model to retry a mutation.
		slog.Warn("could not remember the managed mailbox name")
	}
}
