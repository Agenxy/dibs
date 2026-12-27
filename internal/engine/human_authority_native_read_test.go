// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// Drive the exported engine doors, independently of the native HTTP checks.
// The ordinary sender still creates mail for the human under either policy.
func TestHumanAuthorityNativeReads(t *testing.T) {
	for _, protected := range []bool{false, true} {
		name := "off"
		if protected {
			name = "protected"
		}
		t.Run(name, func(t *testing.T) {
			e, human, _, log := boundAuthorityFixture(t, protected)
			ctx := t.Context()
			reg, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "native-reader-sender", Nonce: "native-reader-sender"})
			if err != nil || reg["token"] == nil {
				t.Fatalf("sender setup: %v %v", reg, err)
			}
			sent, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: reg["token"].(string),
				To: human, MsgType: core.MsgQuestion, Body: "private native read fixture",
			})
			if err != nil || sent["msg_serial"] == nil {
				t.Fatalf("human mail setup: %v %v", sent, err)
			}
			serial := sent["msg_serial"].(uint64)
			snapshot := func() core.Result {
				t.Helper()
				r, err := e.query(ctx, func() core.Result {
					return core.Result{
						"serial": e.state.Serial, "ledger": len(log.ops), "agents": len(e.state.Agents),
						"message_state": e.state.Messages[serial].State, "human": e.humanIdentityLocked(),
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			before := snapshot()
			for _, node := range []string{"bound-authority-board", "another-board"} {
				t.Run(node, func(t *testing.T) {
					view, readErr := e.NativeHumanMessage(ctx, node, serial)
					queue, queueErr := e.NativeHumanQueue(ctx, node, serial)
					switch {
					case protected:
						requireNativeReadAuthorityRefusal(t, readErr)
						requireNativeReadAuthorityRefusal(t, queueErr)
						if !reflect.DeepEqual(view, NativeHumanView{}) || queue != (NativeHumanQueue{}) {
							t.Errorf("protected read exposed a projection: view=%+v queue=%+v", view, queue)
						}
					case node == "bound-authority-board":
						if readErr != nil || view.Notice.Body != "private native read fixture" || !view.Pending {
							t.Errorf("OFF message changed: %+v %v", view, readErr)
						}
						if queueErr != nil || queue != (NativeHumanQueue{Position: 1, Total: 1}) {
							t.Errorf("OFF queue changed: %+v %v", queue, queueErr)
						}
					default:
						var wrongBoard *core.Error
						if !errors.As(readErr, &wrongBoard) || wrongBoard.Code != "E_WRONG_BOARD" {
							t.Errorf("OFF foreign message error changed: %v", readErr)
						}
						if queueErr != nil || queue != (NativeHumanQueue{}) {
							t.Errorf("OFF foreign queue changed: %+v %v", queue, queueErr)
						}
					}
				})
			}
			if after := snapshot(); !reflect.DeepEqual(after, before) {
				t.Errorf("read changed replayable state or identity: before=%v after=%v", before, after)
			}
		})
	}
}

// A cancelled context must not replace the admission refusal with a writer
// error. This discriminates admission-before-query from projection filtering.
func TestHumanAuthorityNativeReadsAdmitBeforeWriter(t *testing.T) {
	e := humanAuthorityInternalFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := e.NativeHumanMessage(ctx, "authority-fixture", 1)
	requireNativeReadAuthorityRefusal(t, err)
	_, err = e.NativeHumanQueue(ctx, "authority-fixture", 1)
	requireNativeReadAuthorityRefusal(t, err)
}

func requireNativeReadAuthorityRefusal(t *testing.T, err error) {
	t.Helper()
	var denied *core.Error
	if !errors.As(err, &denied) || denied.Code != "E_HUMAN_AUTHORITY" || denied.Hint == "" {
		t.Errorf("native read did not return an actionable authority refusal: %v", err)
	}
}
