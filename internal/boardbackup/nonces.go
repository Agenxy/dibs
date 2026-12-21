// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

const nonceLimit = 256 << 20

// Archive only credentials that still correspond to a recoverable mailbox
// in the replayed cut. Keep its alias choice and scoped owner/use metadata.
// Dormant seats can recover too, so do not filter by recent activity.
func stageNonces(ctx context.Context, stage string, file archiveFile, state *core.State) error {
	live := make(map[string]bool, len(state.Agents))
	for _, agent := range state.Agents {
		if agent.Nonce != "" && !agent.Retired() {
			live[agent.Nonce] = true
		}
	}
	selected, err := filterNonces(contextReader{ctx, io.NewSectionReader(file.f, 0, file.size)}, live)
	if err != nil {
		return err
	}
	data, err := json.Marshal(selected)
	if err != nil {
		return err
	}
	return writeNewFile(filepath.Join(stage, file.name), data)
}

func filterNonces(src io.Reader, live map[string]bool) (map[string]string, error) {
	dec := json.NewDecoder(src)
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("invalid harness recovery cache")
	}
	selected := map[string]string{}
	metadata := map[string]string{}
	scopes := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		var value string
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		switch {
		case strings.HasPrefix(key, "owner:v1:"), strings.HasPrefix(key, "scope:v1:"):
			metadata[key] = value
		case live[value]:
			selected[key] = value
			_, scoped, _ := strings.Cut(key, "\x00")
			name, _, _ := strings.Cut(scoped, "\x00")
			if strings.HasPrefix(name, "session:v1:") {
				scopes[name] = true
			}
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, errors.New("invalid harness recovery cache end")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data in harness recovery cache")
	}
	retainNonceMetadata(selected, metadata, scopes)
	return selected, nil
}

func retainNonceMetadata(selected, metadata map[string]string, scopes map[string]bool) {
	for key, value := range metadata {
		scope, ok := strings.CutPrefix(key, "scope:v1:")
		if !ok {
			scope = value
		}
		if scopes[scope] {
			selected[key] = value
		}
	}
}
