// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"maps"
	"time"
)

// BlobAdmission records a future put's accepted capacity decision. Absence is
// intentional: old ledger entries retain their original, configuration-dependent
// fold. A nonnil empty decision means accepted without evicting anything.
type BlobAdmission struct {
	Evictions []BlobEviction `json:"evictions,omitempty"`
}

// BlobEviction preserves both deterministic ordering and the public reason.
type BlobEviction struct {
	ID    string `json:"id"`
	Cause string `json:"cause"`
}

// PlanBlobAdmission is a pure ingress decision. It uses the existing eviction
// policy on a private registry, so refusal cannot evict unledgered state.
// The writer records its result, never its current limits, on the accepted op.
func (s *State) PlanBlobAdmission(op *Op, now time.Time) (*BlobAdmission, error) {
	if op.Kind != OpPutBlob {
		return nil, errf("E_BAD_ARG", "plan only a put_blob operation", "invalid blob admission operation")
	}
	if err := s.admitBlobLimits(op); err != nil {
		return nil, err
	}
	l := s.AgentByToken(op.Token)
	if l == nil || l.Gone() {
		return nil, ErrBadToken
	}
	decision := &BlobAdmission{}
	if s.Blobs[op.Blob] != nil {
		return decision, nil // ownership grant or caller-scoped dedup
	}
	if s.storeBytes()+op.Size <= int64(s.Limits.BlobStoreBytes) {
		return decision, nil
	}
	preview := *s
	preview.Blobs = maps.Clone(s.Blobs)
	for _, ev := range preview.gcBlobs(now, op.Size, 0) {
		decision.Evictions = append(decision.Evictions, BlobEviction{
			ID: ev.Data["id"].(string), Cause: ev.Data["cause"].(string),
		})
	}
	if preview.storeBytes()+op.Size > int64(s.Limits.BlobStoreBytes) {
		return nil, ErrStoreFull
	}
	return decision, nil
}

func (s *State) admitBlobLimits(op *Op) error {
	if op.Kind != OpPutBlob {
		if op.BlobAdmission != nil {
			return errf("E_BAD_ARG", "only put_blob carries blob_admission", "invalid blob admission carrier")
		}
		return nil
	}
	if op.Blob == "" {
		return ErrNoID
	}
	if !ValidBlobID(op.Blob) {
		return ErrBadID
	}
	if op.Size < 0 || op.Size > int64(s.Limits.MaxBlobSize) {
		return errTooLarge("blob", s.Limits.MaxBlobSize)
	}
	if op.Mime != "" && !ValidMime(op.Mime) {
		return ErrBadMime
	}
	l := s.AgentByToken(op.Token)
	if l == nil || l.Gone() {
		return nil // fold owns authentication diagnostics
	}
	b := s.Blobs[op.Blob]
	if b != nil && b.Owners[l.ID] {
		return nil
	}
	addl := op.Size
	if b != nil {
		addl = b.Size
	}
	if s.agentBlobBytes(l.ID)+addl > int64(s.Limits.PerAgentBlobBytes) {
		return ErrQuota
	}
	return nil
}

func (s *State) recordedBlobEvictions(decision *BlobAdmission) []Event {
	var events []Event
	for _, victim := range decision.Evictions {
		delete(s.Blobs, victim.ID)
		events = append(events, Event{Type: "blob.evicted", Data: map[string]any{
			"id": victim.ID, "cause": victim.Cause,
		}})
	}
	return events
}
