// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "encoding/json"

// MaxLedgerRecordBytes bounds NEW encoded records, including their newline.
// Historical readers must not apply a bound released writers never enforced.
const MaxLedgerRecordBytes = 16 << 20

// AdmitRecordSize is ingress-only. Bound the entire op, including aggregate or
// unused metadata, not just the fields a particular tool normally supplies.
// JSON escapes are counted before allowing for base64 expansion of private
// strings, fixed sealing overhead per string, and 64 KiB for the line envelope,
// actor binding and canonical attachment metadata added by Apply. This is a
// conservative admission budget, not a second encoding of the ledger format.
// The native writer still checks the exact encoded bytes before any write.
func AdmitRecordSize(op *Op) error {
	raw, err := json.Marshal(op)
	if err != nil {
		return errf("E_BAD_ARG", "use finite numbers and JSON-encodable operation metadata",
			"operation cannot be encoded: %v", err)
	}
	// Body, NewToken, Nonce and MintedNonce plus every choice may be sealed.
	// Check raw size first so the arithmetic below stays bounded on all targets.
	tooLarge := len(raw) > MaxLedgerRecordBytes || len(op.Choices) > MaxLedgerRecordBytes/64
	if !tooLarge {
		upper := len(raw) + (len(raw)+2)/3 + 64*(4+len(op.Choices)) + (64 << 10)
		tooLarge = upper > MaxLedgerRecordBytes
	}
	if tooLarge {
		return errf("E_TOO_LARGE", "reduce the operation's combined text and metadata; "+
			"the encoded ledger record limit is 16777216 bytes (16 MiB), including encryption and the newline",
			"operation exceeds the %d-byte encoded ledger admission budget", MaxLedgerRecordBytes)
	}
	return nil
}
