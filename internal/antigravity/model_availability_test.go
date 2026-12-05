// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package antigravity

import (
	binenc "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestConversationObservesModelFailureEvidence(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	const conversation = "8f0dc69d-0978-467d-b3ff-dd64af462234"
	dec8 := time.Date(2026, time.December, 8, 6, 17, 35, 0, time.UTC)
	// Only the measured error fields are retained. The conversation's
	// metadata, text, model name and vendor diagnostic prose are omitted.
	for _, tc := range []struct {
		name   string
		status int
		row    []byte
		want   string
	}{
		{"design 9152", 3, quotaStep(t, dec8, "267559.413119262s"), "model_quota_exhausted"},
		{"design 9154", 3, quotaStep(t, dec8, "267261.642850694s"), "model_quota_exhausted"},
		{"design 9156", 3, quotaStep(t, dec8, "267246.457082421s"), "model_quota_exhausted"},
		{
			"wireworks 1370 retry", 5, modelErrorStep(5, false,
				fieldText(2, "API error (attempt 7): transport error (Unavailable, HTTP 503): No capacity available for model")),
			"model_retrying",
		},
		{"wireworks 1372 final", 5, modelErrorStep(5, true,
			fieldText(2, "UNAVAILABLE (code 503): No capacity available for model")), "model_unavailable"},
		{"unclassified error", 3, modelErrorStep(3, false, fieldText(2, "ordinary error")), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dir := filepath.Join(home, ".gemini", "antigravity", "conversations")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(dir, conversation+".db")
			status := strconv.Itoa(tc.status)
			sql := "CREATE TABLE steps(idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB); " +
				"INSERT INTO steps VALUES (1,17," + status + ",X'" + hex.EncodeToString(tc.row) + "');"
			cmd := procexec.Command(t.Context(), "/usr/bin/sqlite3", "-init", os.DevNull, db, sql)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("create the measured SQLite shape: %v: %s", err, out)
			}
			got := ObserveConversation(t.Context(), conversation)
			if string(got.State) != tc.want {
				t.Fatalf("model evidence = %q, want %q", got.State, tc.want)
			}
		})
	}
}

func quotaStep(t *testing.T, reset time.Time, retryDelay string) []byte {
	t.Helper()
	info, err := json.Marshal(map[string]any{
		"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "QUOTA_EXHAUSTED",
		"domain": "cloudcode-pa.googleapis.com", "metadata": map[string]string{"quotaResetTimeStamp": reset.Format(time.RFC3339)},
	})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := json.Marshal(map[string]string{
		"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": retryDelay,
	})
	if err != nil {
		t.Fatal(err)
	}
	cause := append(fieldVarint(7, 429), fieldText(10, string(info))...)
	return modelErrorStep(3, true, append(cause, fieldText(10, string(retry))...))
}

func modelErrorStep(status int, terminal bool, cause []byte) []byte {
	row := append(fieldVarint(1, 17), fieldVarint(4, uint64(status))...)
	outcome := fieldText(3, string(cause))
	if terminal {
		outcome = append(outcome, fieldVarint(5, 1)...)
	}
	return append(row, fieldText(24, string(outcome))...)
}

func fieldVarint(field, value uint64) []byte {
	return binenc.AppendUvarint(binenc.AppendUvarint(nil, field<<3), value)
}

func fieldText(field uint64, value string) []byte {
	tag := binenc.AppendUvarint(nil, field<<3|2)
	return append(binenc.AppendUvarint(tag, uint64(len(value))), value...)
}
