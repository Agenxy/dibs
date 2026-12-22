// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultPayloadBoundsFitLedgerAdmissionWithHeadroom(t *testing.T) {
	lim := DefaultLimits()
	// Deliberately combine the maxima of DIFFERENT tools into one op: this
	// overestimates any ordinary caller's payload. '<' costs six JSON bytes.
	// These safety bounds are not config knobs. If that changes, config must
	// validate against the record budget too, not just rely on this default.
	op := &Op{
		Kind: OpSendMessage, MsgType: MsgQuestion,
		Body: strings.Repeat("<", lim.MaxBodyBytes), Text: strings.Repeat("<", lim.MaxBodyBytes),
		Name: strings.Repeat("x", lim.MaxNameBytes), Description: strings.Repeat("<", lim.MaxDescBytes),
		Note: strings.Repeat("<", lim.MaxNoteBytes), Path: strings.Repeat("<", lim.MaxPathBytes),
		Nonce: strings.Repeat("x", lim.MaxIDBytes), MintedNonce: strings.Repeat("x", lim.MaxIDBytes),
		NewToken: strings.Repeat("x", lim.MaxIDBytes), OpID: strings.Repeat("x", lim.MaxIDBytes),
		Agent: &AgentInfo{},
	}
	// Include future AgentInfo strings conservatively as paths, not just names.
	agent := reflect.ValueOf(op.Agent).Elem()
	for n := 0; n < agent.NumField(); n++ {
		if f := agent.Field(n); f.Kind() == reflect.String {
			f.SetString(strings.Repeat("<", max(lim.MaxNameBytes, lim.MaxPathBytes)))
		}
	}
	for range lim.MaxDirs {
		op.Dirs = append(op.Dirs, op.Path)
		op.Refs = append(op.Refs, op.Path)
		op.Holds = append(op.Holds, op.Path)
	}
	for range MaxChoices {
		op.Choices = append(op.Choices, op.Name)
	}
	for range MaxMilestones {
		op.Milestones = append(op.Milestones, op.Name)
	}
	for range lim.MaxAttachments {
		op.Attachments = append(op.Attachments, Attachment{Path: op.Path, Hash: strings.Repeat("<", lim.MaxFilerefHash), Mime: strings.Repeat("x", 128), Size: math.MaxInt64})
	}
	if err := AdmitRecordSize(op); err != nil {
		t.Fatal("default payload maxima do not fit the ledger:", err)
	}
	op.Description += strings.Repeat("x", MaxLedgerRecordBytes/4)
	if err := AdmitRecordSize(op); err != nil {
		t.Fatal("default payload maxima lack 4 MiB of admission headroom:", err)
	}
}

func TestRecordAdmissionRefusesAggregateAndUnencodableMetadata(t *testing.T) {
	for _, op := range []*Op{
		{Kind: OpAckBoard, Description: strings.Repeat("x", MaxLedgerRecordBytes)},
		{Kind: OpAckBoard, Choices: make([]string, MaxLedgerRecordBytes/64+1)},
		{Kind: OpAckBoard, Predicted: []PredFile{{Weight: math.NaN()}}},
	} {
		if err := AdmitRecordSize(op); err == nil {
			t.Fatal("unsafe aggregate metadata was admitted")
		}
	}
}
