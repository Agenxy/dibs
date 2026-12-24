// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestEveryStateSliceKeepsPublicViewsAcrossEncryptedSnapshot(t *testing.T) {
	led, path := newLedger(t)
	fields := stateSliceInventory()
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) != 29 {
		t.Fatalf("review the new State slice inventory and extend the public fixture: got %d", len(names))
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			live := collectionPublicFixture()
			found := 0
			visitStateSlice(reflect.ValueOf(live), name, func(field reflect.Value) {
				found++
				field.Set(reflect.MakeSlice(field.Type(), 0, 0))
			})
			if found == 0 {
				t.Fatal("setup: fixture never instantiated this owning field")
			}
			before, err := json.Marshal(collectionPublicViews(live))
			if err != nil {
				t.Fatal(err)
			}
			snapshot := filepath.Join(filepath.Dir(path), "matrix-"+name)
			if err := writeSnapshot(snapshot, SnapshotHeader{Serial: live.Serial, Node: live.NodeID}, live, led.box); err != nil {
				t.Fatal(err)
			}
			_, restored, exists, err := readSnapshot(snapshot, led.box)
			if err != nil || !exists {
				t.Fatal("actual encrypted snapshot read", err)
			}
			decoded := 0
			visitStateSlice(reflect.ValueOf(restored), name, func(field reflect.Value) {
				decoded++
				if !field.IsNil() {
					t.Error("setup: gob did not erase the empty slice")
				}
			})
			if decoded != found {
				t.Fatalf("setup: snapshot lost the owning objects: before=%d after=%d", found, decoded)
			}
			after, err := json.Marshal(collectionPublicViews(restored))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("public views changed only because gob erased %s: %v\nlive=%s\nrestored=%s", name, err, before, after)
			}
		})
	}
}

func visitStateSlice(value reflect.Value, target string, inspect func(reflect.Value)) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			visitStateSlice(value.Elem(), target, inspect)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			field := value.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			if value.Type().String()+"."+field.Name == target {
				inspect(value.Field(i))
			} else {
				visitStateSlice(value.Field(i), target, inspect)
			}
		}
	case reflect.Map:
		for _, key := range value.MapKeys() {
			copyValue := reflect.New(value.Type().Elem()).Elem()
			copyValue.Set(value.MapIndex(key))
			visitStateSlice(copyValue, target, inspect)
			value.SetMapIndex(key, copyValue)
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			visitStateSlice(value.Index(i), target, inspect)
		}
	default:
		// Scalar/opaque leaves contain no statically reachable slice field.
	}
}
