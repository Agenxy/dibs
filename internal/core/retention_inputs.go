// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// RetentionInputs records the effective drop policy of one accepted operation.
// Nil is deliberately the historical, configuration-dependent fold. Values are
// fixed-size inputs, not victim lists; replay determines victims from its state.
type RetentionInputs struct {
	PostCap    *int            `json:"post_cap,omitempty"`
	MailboxCap *int            `json:"mailbox_cap,omitempty"`
	Sweep      *SweepRetention `json:"sweep,omitempty"`
}

// SweepRetention covers every configurable drop decision made by a sweep.
// BlobMaxAge already has its own recorded input on Op and is not duplicated.
type SweepRetention struct {
	StaleGrace     time.Duration `json:"stale_grace_ns"`
	DormancyMax    time.Duration `json:"dormancy_max_ns"`
	ClaimLease     time.Duration `json:"claim_lease_ns"`
	ClaimMaxLife   time.Duration `json:"claim_max_life_ns"`
	Consumed       time.Duration `json:"consumed_ns"`
	Terminal       int           `json:"terminal"`
	Announcements  int           `json:"announcements"`
	Archive        time.Duration `json:"archive_ns"`
	DedupWindow    time.Duration `json:"dedup_window_ns"`
	DedupPerAgent  int           `json:"dedup_per_agent"`
	BlobTTL        time.Duration `json:"blob_ttl_ns"`
	BlobGrace      time.Duration `json:"blob_grace_ns"`
	BlobStoreBytes int           `json:"blob_store_bytes"`
}

// PlanRetentionInputs is pure. The writer replaces any caller-supplied carrier
// immediately before fencing and applying, never trusting policy from ingress.
func PlanRetentionInputs(op *Op, limits Limits) *RetentionInputs {
	var inputs RetentionInputs
	if op.Kind == OpSpacePost || op.Kind == OpSpaceMerge {
		inputs.PostCap = new(int)
		*inputs.PostCap = limits.PostRetention
	}
	if SendsMessage(op.Kind) {
		inputs.MailboxCap = new(int)
		*inputs.MailboxCap = limits.MaxMailboxDepth
	}
	if op.Kind == OpSweep {
		inputs.Sweep = &SweepRetention{
			StaleGrace: limits.StaleGrace, DormancyMax: limits.DormancyMax,
			ClaimLease: limits.ClaimLease, ClaimMaxLife: limits.ClaimMaxLife,
			Consumed: limits.ConsumedRetention, Terminal: limits.TerminalRetention,
			Announcements: limits.AnnouncementRetention, Archive: limits.ArchiveRetention,
			DedupWindow: limits.DedupWindow, DedupPerAgent: limits.DedupPerAgent,
			BlobTTL: limits.BlobTTL, BlobGrace: limits.BlobGraceWindow, BlobStoreBytes: limits.BlobStoreBytes,
		}
	}
	if inputs.PostCap == nil && inputs.MailboxCap == nil && inputs.Sweep == nil {
		return nil
	}
	return &inputs
}

func (op *Op) postRetention(current int) int {
	if op.Retention != nil && op.Retention.PostCap != nil {
		return *op.Retention.PostCap
	}
	return current
}

func (op *Op) mailboxRetention(current int) int {
	if op.Retention != nil && op.Retention.MailboxCap != nil {
		return *op.Retention.MailboxCap
	}
	return current
}

func (op *Op) sweepRetention(current Limits) Limits {
	if op.Retention == nil || op.Retention.Sweep == nil {
		return current
	}
	r := op.Retention.Sweep
	current.StaleGrace, current.DormancyMax = r.StaleGrace, r.DormancyMax
	current.ClaimLease, current.ClaimMaxLife = r.ClaimLease, r.ClaimMaxLife
	current.ConsumedRetention, current.TerminalRetention = r.Consumed, r.Terminal
	current.AnnouncementRetention, current.ArchiveRetention = r.Announcements, r.Archive
	current.DedupWindow, current.DedupPerAgent = r.DedupWindow, r.DedupPerAgent
	current.BlobTTL, current.BlobGraceWindow, current.BlobStoreBytes = r.BlobTTL, r.BlobGrace, r.BlobStoreBytes
	return current
}
