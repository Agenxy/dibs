// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "strings"

// FeatureCanonicalPreviewCollections fences the additive merge-v3 and
// recovery-v4 recorded formats, including their erased-collection semantics.
const FeatureCanonicalPreviewCollections = "canonical-preview-collections/v1"

func canonicalMergeRequest(r *MergeRequest) bool {
	return r != nil && strings.HasPrefix(r.Fence, mergePreviewV3Prefix)
}

// UsesCanonicalPreview is format knowledge, not admission or authority.
func (op *Op) UsesCanonicalPreview() bool {
	return op != nil && (canonicalMergeRequest(op.Merge) || op.Recovery.UsesCanonicalFence())
}

func canonicalPreviewMessage(m *Message) bool {
	return m != nil && (canonicalMergeRequest(m.Merge) || m.Recovery.UsesCanonicalFence())
}

// HasCanonicalPreviewData is a boot/snapshot census, not a per-operation scan.
func (s *State) HasCanonicalPreviewData() bool {
	for _, m := range s.Messages {
		if canonicalPreviewMessage(m) {
			return true
		}
	}
	return false
}

// HasCanonicalPreviewAt checks only an operation and the records it affects.
func (s *State) HasCanonicalPreviewAt(op *Op, serial uint64) bool {
	if op.UsesCanonicalPreview() || canonicalPreviewMessage(s.Messages[serial]) ||
		canonicalPreviewMessage(s.Messages[op.MsgSerial]) {
		return true
	}
	for _, serial := range op.MsgSerials {
		if canonicalPreviewMessage(s.Messages[serial]) {
			return true
		}
	}
	if op.MailboxSerials != nil {
		for _, serial := range *op.MailboxSerials {
			if canonicalPreviewMessage(s.Messages[serial]) {
				return true
			}
		}
	}
	return false
}
