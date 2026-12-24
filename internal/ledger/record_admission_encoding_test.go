// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// Couple the pure conservative estimate to the REAL encoder, including private
// fields and JSON escaping. Changing sealing overhead cannot silently turn an
// admitted large operation into an Append refusal after its state transition.
func TestRecordAdmissionBudgetCoversNativeEncoding(t *testing.T) {
	for _, value := range []string{"x", "\x00", "<", "界"} {
		t.Run(value, func(t *testing.T) {
			const bodyBytes = 11 << 20
			escaping := value == "\x00" || value == "<"
			var body string
			if escaping {
				// A quarter MiB of escaped bytes adds 1.25 MiB on the wire.
				// The raw JSON fits and the conservative sealing estimate
				// exceeds the record limit. The full body stays at 11 MiB.
				const escapingBytes = 256 << 10
				body = strings.Repeat(value, escapingBytes) + strings.Repeat("x", bodyBytes-escapingBytes)
			} else {
				body = strings.Repeat(value, bodyBytes/len(value))
			}
			op := &core.Op{
				Kind: core.OpSendMessage, Body: body,
				NewToken: strings.Repeat(value, 128), Nonce: strings.Repeat(value, 128),
				MintedNonce: strings.Repeat(value, 128),
				Choices:     []string{value, value, value, value},
			}
			admitted := core.AdmitRecordSize(op)
			if escaping {
				if admitted == nil {
					t.Fatal("JSON escaping escaped the conservative admission budget")
				}
				return
			}
			if admitted != nil {
				t.Fatal("large ordinary encoding refused by admission:", admitted)
			}
			l, path := newLedger(t)
			if err := l.Append(1, t0, op); err != nil {
				t.Fatal("admission underestimated the real encoder:", err)
			}
			if _, _, err := Verify(path); err != nil {
				t.Fatal("admitted native bytes do not verify:", err)
			}
		})
	}
}
