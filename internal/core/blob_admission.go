// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// BlobAdmission records a future put's accepted capacity decision. Absence is
// intentional: old ledger entries retain their original, configuration-dependent
// fold. The fixed-size effective policy and replay state fully determine GC.
type BlobAdmission struct {
	StoreBytes    int           `json:"store_bytes"`
	MaxBlobSize   int           `json:"max_blob_size"`
	PerAgentBytes int           `json:"per_agent_bytes"`
	TTL           time.Duration `json:"ttl_ns"`
	Grace         time.Duration `json:"grace_ns"`
	EvaluatedAt   time.Time     `json:"evaluated_at"`
}

// replay-limit-boundary: only nil historical blob carriers read today's policy.
func (d *BlobAdmission) policy(s *State, now time.Time) (Limits, time.Time) {
	if d == nil {
		return s.Limits, now
	}
	return Limits{
		BlobStoreBytes: d.StoreBytes, MaxBlobSize: d.MaxBlobSize, PerAgentBlobBytes: d.PerAgentBytes,
		BlobTTL: d.TTL, BlobGraceWindow: d.Grace,
	}, d.EvaluatedAt
}

// PlanBlobAdmission validates ingress without changing the registry, then
// records the effective inputs in O(1) metadata. GC's last resort may remove
// even referenced blobs, so a novel item fits iff its own size fits the cap.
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
	lim := s.Limits
	return &BlobAdmission{
		StoreBytes: lim.BlobStoreBytes, MaxBlobSize: lim.MaxBlobSize, PerAgentBytes: lim.PerAgentBlobBytes,
		TTL: lim.BlobTTL, Grace: lim.BlobGraceWindow, EvaluatedAt: now.Round(0),
	}, nil
}

func (s *State) admitBlobLimits(op *Op) error {
	if op.Kind != OpPutBlob {
		if op.BlobAdmission != nil {
			return errf("E_BAD_ARG", "only put_blob carries blob_admission", "invalid blob admission carrier")
		}
		return nil
	}
	if err := admitBlobShape(op, s.Limits); err != nil {
		return err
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
	if b == nil && op.Size > int64(s.Limits.BlobStoreBytes) {
		return ErrStoreFull
	}
	return nil
}

func admitBlobShape(op *Op, limits Limits) error {
	if op.Blob == "" {
		return ErrNoID
	}
	if !ValidBlobID(op.Blob) {
		return ErrBadID
	}
	if op.Size < 0 || op.Size > int64(limits.MaxBlobSize) {
		return errTooLarge("blob", limits.MaxBlobSize)
	}
	if op.Mime != "" && !ValidMime(op.Mime) {
		return ErrBadMime
	}
	return nil
}
