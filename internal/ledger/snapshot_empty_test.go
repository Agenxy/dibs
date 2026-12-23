// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestSnapshotKeepsObservableEmptySessionAliases(t *testing.T) {
	led, path := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	apply(t, st, led, &core.Op{Kind: core.OpRegister, Name: "worker", NewToken: "worker"}, t0)
	st.Agents["worker"].SessionAliases = []string{}
	st.Agents["worker"].GuessedSessions = []string{}
	before, err := json.Marshal(st.Board())
	if err != nil {
		t.Fatal(err)
	}
	if err := led.Close(); err != nil {
		t.Fatal("close actual committed ledger:", err)
	}
	rawReplay := reopen(t, path)
	if rawReplay.Agents["worker"].SessionAliases != nil || rawReplay.Agents["worker"].GuessedSessions != nil {
		t.Fatal("setup: raw replay must have the omitted session arrays")
	}
	raw, err := json.Marshal(rawReplay.Board())
	if err != nil || !bytes.Equal(before, raw) {
		t.Errorf("raw replay changed observable board JSON: %v\nlive %s\nraw %s", err, before, raw)
	}
	snapshot := filepath.Join(filepath.Dir(path), SnapshotName)
	if err := writeSnapshot(snapshot, SnapshotHeader{Serial: st.Serial, Node: "test"}, st, led.box); err != nil {
		t.Fatal(err)
	}
	_, restored, exists, err := readSnapshot(snapshot, led.box)
	if err != nil || !exists {
		t.Fatal("actual snapshot read:", err)
	}
	if restored.Agents["worker"].SessionAliases != nil || restored.Agents["worker"].GuessedSessions != nil {
		t.Fatal("setup: real gob snapshot must erase the empty session slices")
	}
	after, err := json.Marshal(restored.Board())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("snapshot changed observable board JSON: %v\nbefore %s\nafter %s", err, before, after)
	}
}

// Enumerate every exported slice field reachable from State, including nested
// pointer/map values. The log distinguishes gob shape loss from JSON omission;
// the actual board test above decides whether the loss is observable.
type stateSliceField struct {
	owner reflect.Type
	index int
}

func stateSliceInventory() map[string]stateSliceField {
	fields := map[string]stateSliceField{}
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type)
	visit = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			visit(typ.Elem())
		case reflect.Map:
			visit(typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				if !f.IsExported() {
					continue
				}
				if f.Type.Kind() == reflect.Slice {
					fields[typ.String()+"."+f.Name] = stateSliceField{typ, i}
				}
				visit(f.Type)
			}
		case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func,
			reflect.Interface, reflect.String, reflect.UnsafePointer:
			// Scalar/opaque leaves contain no statically reachable slice field.
		}
	}
	visit(reflect.TypeFor[core.State]())
	return fields
}

func TestGobEmptyStateSliceInventory(t *testing.T) {
	fields := stateSliceInventory()
	if len(fields) == 0 {
		t.Fatal("inventory did not reach any State slice")
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		f := fields[name]
		before, after := reflect.New(f.owner), reflect.New(f.owner)
		before.Elem().Field(f.index).Set(reflect.MakeSlice(f.owner.Field(f.index).Type, 0, 0))
		var raw bytes.Buffer
		if err := gob.NewEncoder(&raw).Encode(before.Interface()); err != nil {
			t.Fatal(name, err)
		}
		if err := gob.NewDecoder(&raw).Decode(after.Interface()); err != nil {
			t.Fatal(name, err)
		}
		a, err := json.Marshal(before.Interface())
		if err != nil {
			t.Fatal(name, err)
		}
		b, err := json.Marshal(after.Interface())
		if err != nil {
			t.Fatal(name, err)
		}
		t.Logf("%s gob_lost_empty=%t owner_json_changed=%t", name, after.Elem().Field(f.index).IsNil(), !bytes.Equal(a, b))
	}
	t.Logf("State slice fields inventoried: %d", len(fields))
}
