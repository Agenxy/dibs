// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// ResumeMergeProof identifies the source of a successfully resumed merge alias.
// It is receipt evidence for the bridge, not another credential or a stored op.
type ResumeMergeProof struct {
	Board      string `json:"board"`
	From       string `json:"from"`
	Into       string `json:"into"`
	Generation uint64 `json:"generation"`
}

// ResumeMerge only projects a positive proof for the nonce that was accepted.
// The original row retained the nonce after the merge, while the live nonce
// index names the survivor. A survivor's own nonce cannot prove a different row.
func (s *State) ResumeMerge(nonce, into string) *ResumeMergeProof {
	agent := s.Agents[into]
	if nonce == "" || agent == nil || nonce == agent.Nonce || s.Nonces[nonce] != into {
		return nil
	}
	var from string
	for _, source := range s.Agents {
		if source.Nonce != nonce || source.ID == into || !s.credentialMergeLeadsTo(source, into) {
			continue
		}
		if from != "" {
			return nil
		}
		from = source.ID
	}
	if from == "" {
		return nil
	}
	return &ResumeMergeProof{Board: s.NodeID, From: from, Into: into, Generation: agent.CredentialGeneration}
}

func (s *State) credentialMergeLeadsTo(source *Agent, into string) bool {
	for hops := 0; hops < len(s.Agents) && source != nil; hops++ {
		if source.MergedBy == nil || (source.MergedBy.Authority != "human" && source.MergedBy.Authority != "admin") {
			return false
		}
		if source.MergedInto == into {
			return true
		}
		source = s.Agents[source.MergedInto]
	}
	return false
}

// MergedNonce is durable negative authority, retained beyond source-row GC.
// The map is private replayable state, encrypted with the rest of the ledger.
// Dropping it would let the same credential mint a new fork after retention.
type MergedNonce struct {
	Rotated   bool   `json:"rotated,omitempty"`
	Displaced bool   `json:"displaced,omitempty"`
	From      string `json:"from"`
	Into      string `json:"into"`
	By        string `json:"by"`
	Serial    uint64 `json:"serial"`
}

// MergedNonceError is ingress policy, never a condition in the replay fold.
// A credential which already resolves to a survivor takes precedence. Group
// recovery selects its valid canonical mapping before asking about tombstones.
func (s *State) MergedNonceError(nonce string) error {
	if nonce == "" || s.Agents[s.Nonces[nonce]] != nil {
		return nil
	}
	t, ok := s.MergedNonces[nonce]
	if !ok {
		return nil
	}
	if t.Rotated {
		return errf("E_NONCE_RETIRED",
			"register under a new name with a new nonce, then ask the coordinator for mailbox adoption",
			"this recovery nonce was retired when its mailbox credentials changed")
	}
	if t.Displaced {
		return errf("E_AGENT_DISPLACED", "this dormant seat was displaced under limits.full_board. "+
			"Register again with a new nonce to create a new identity; ask the human to inspect the old mail with all_mail",
			"agent %s was displaced to admit %s", t.From, t.Into)
	}
	return errf("E_SEAT_MERGED", "this seat was merged into "+t.Into+" by "+t.By+
		"; reattach with "+t.Into+"'s own nonce", "seat %s was merged into %s by %s", t.From, t.Into, t.By)
}

func (s *State) moveMergeCredentials(from, into string, actor *MergeActor) {
	for nonce, id := range s.Nonces {
		if id != from {
			continue
		}
		if actor.Authority == "human" || actor.Authority == "admin" {
			s.Nonces[nonce] = into
			continue
		}
		if s.MergedNonces == nil { // pre-feature state/snapshot
			s.MergedNonces = map[string]MergedNonce{}
		}
		s.MergedNonces[nonce] = MergedNonce{From: from, Into: into, By: actor.ID, Serial: s.Serial + 1}
		delete(s.Nonces, nonce)
	}
}
