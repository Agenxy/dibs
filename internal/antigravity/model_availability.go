// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package antigravity

import (
	binenc "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The app's step protobuf stores the error at 24.3. Cloud model failures
// include structured RPC details there. Local retry and exhaustion steps
// have the same kind and status, but only exhaustion carries the final flag.
func observeModelFailure(encoded string) ConversationObservation {
	payload, err := hex.DecodeString(encoded)
	if err != nil {
		return ConversationObservation{}
	}
	row := modelFields(payload)
	if row.number(1) != 17 {
		return ConversationObservation{}
	}
	outcome := modelFields(row.bytes(24))
	failure := modelFields(outcome.bytes(3))
	at := modelFailureTime(row.bytes(5))
	if row.number(4) == 3 && failure.number(7) == 429 && outcome.number(5) == 1 {
		if reset := quotaResetTime(failure); !reset.IsZero() {
			return ConversationObservation{
				State: ConversationQuota, Stable: true, ModelErrorAt: at, QuotaResetAt: reset,
			}
		}
	}
	if row.number(4) == 5 {
		if state := modelCapacityState(string(failure.bytes(2)), outcome.number(5)); state != ConversationUnknown {
			return ConversationObservation{State: state, Stable: true, ModelErrorAt: at}
		}
	}
	return ConversationObservation{}
}

func modelCapacityState(diagnostic string, final uint64) ConversationState {
	if final == 1 && strings.HasPrefix(diagnostic, "UNAVAILABLE (code 503): No capacity available for model") {
		return ConversationUnavailable
	}
	attemptText, ok := strings.CutPrefix(diagnostic, "API error (attempt ")
	if !ok || final != 0 {
		return ConversationUnknown
	}
	attempt, rest, ok := strings.Cut(attemptText, "): transport error (Unavailable, HTTP 503): ")
	if !ok || !strings.HasPrefix(rest, "No capacity available for model") {
		return ConversationUnknown
	}
	if n, err := strconv.Atoi(attempt); err == nil && n >= 1 && n <= 8 {
		return ConversationRetry
	}
	return ConversationUnknown
}

func quotaResetTime(failure modelWireFields) time.Time {
	var reset time.Time
	var hasRetryInfo bool
	for _, field := range failure {
		if field.tag != 10<<3|2 {
			continue
		}
		var detail struct {
			Type       string            `json:"@type"`
			Reason     string            `json:"reason"`
			Domain     string            `json:"domain"`
			Metadata   map[string]string `json:"metadata"`
			RetryDelay string            `json:"retryDelay"`
		}
		if json.Unmarshal(field.data, &detail) != nil {
			continue
		}
		switch detail.Type {
		case "type.googleapis.com/google.rpc.ErrorInfo":
			if detail.Reason == "QUOTA_EXHAUSTED" && detail.Domain == "cloudcode-pa.googleapis.com" {
				reset, _ = time.Parse(time.RFC3339Nano, detail.Metadata["quotaResetTimeStamp"])
			}
		case "type.googleapis.com/google.rpc.RetryInfo":
			delay, err := time.ParseDuration(detail.RetryDelay)
			hasRetryInfo = err == nil && delay > 0
		}
	}
	if !hasRetryInfo || reset.IsZero() {
		return time.Time{}
	}
	return reset.UTC()
}

func modelFailureTime(metadata []byte) time.Time {
	stamp := modelFields(modelFields(metadata).bytes(1))
	seconds, nanos := stamp.number(1), stamp.number(2)
	if seconds == 0 || seconds > 253402300799 || nanos >= 1e9 {
		return time.Time{}
	}
	return time.Unix(int64(seconds), int64(nanos)).UTC()
}

type modelWireField struct {
	tag, value uint64
	data       []byte
}

type modelWireFields []modelWireField

func (f modelWireFields) number(n uint64) uint64 {
	for _, field := range f {
		if field.tag == n<<3 {
			return field.value
		}
	}
	return 0
}

func (f modelWireFields) bytes(n uint64) []byte {
	for _, field := range f {
		if field.tag == n<<3|2 {
			return field.data
		}
	}
	return nil
}

// Only these bounded wire values are needed to read a model error. Any
// malformed field leaves the snapshot without positive model evidence.
func modelFields(b []byte) modelWireFields {
	var fields modelWireFields
	for len(b) > 0 {
		tag, n := binenc.Uvarint(b)
		if n <= 0 || tag>>3 == 0 {
			return nil
		}
		b = b[n:]
		field := modelWireField{tag: tag}
		tail, ok := modelWireValue(b, &field)
		if !ok {
			return nil
		}
		fields, b = append(fields, field), tail
	}
	return fields
}

func modelWireValue(b []byte, field *modelWireField) ([]byte, bool) {
	switch field.tag & 7 {
	case 0:
		value, n := binenc.Uvarint(b)
		if n <= 0 {
			return nil, false
		}
		field.value = value
		return b[n:], true
	case 2:
		size, n := binenc.Uvarint(b)
		if n <= 0 || size > 4096 {
			return nil, false
		}
		end := n + int(size)
		if end > len(b) {
			return nil, false
		}
		field.data = b[n:end]
		return b[end:], true
	case 1:
		if len(b) >= 8 {
			return b[8:], true
		}
	case 5:
		if len(b) >= 4 {
			return b[4:], true
		}
	}
	return nil, false
}
