// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/agenxy/dibs/internal/localtransport"
)

// bridgeCredentialReads keeps the few managed records of the shared cache.
// The cache can hold hundreds of thousands of recovery entries, and a bridge
// reads its own record several times for each call. Every read opens and
// checks the file again; only an unchanged file reuses the decoded records.
var bridgeCredentialReads credentialReadCache

type credentialReadCache struct {
	mu      sync.Mutex
	path    string
	info    os.FileInfo
	records map[string]string
}

// values returns the managed records. The caller must not change the map.
func (c *credentialReadCache) values(path string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, info, err := localtransport.OpenPrivateSingleFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c.info = nil
		return nil, nil
	}
	if err != nil {
		c.info = nil
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if c.path == path && sameCacheFile(c.info, info) {
		return c.records, nil
	}
	c.info = nil
	records, err := decodeManagedRecords(f)
	if err != nil {
		return nil, err
	}
	c.path, c.info, c.records = path, info, records
	return records, nil
}

func sameCacheFile(before, now os.FileInfo) bool {
	return before != nil && os.SameFile(before, now) &&
		before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
}

// decodeManagedRecords checks the whole document as the map decoder does, and
// keeps the managed records only.
func decodeManagedRecords(r io.Reader) (map[string]string, error) {
	damaged := errors.New("unreadable scoped credential cache")
	dec := json.NewDecoder(r)
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, damaged
	}
	records := map[string]string{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, damaged
		}
		value, err := dec.Token()
		if err != nil {
			return nil, damaged
		}
		name, named := key.(string)
		text, ok := value.(string)
		if !named || !ok && value != nil { // null reads as an empty string
			return nil, damaged
		}
		if strings.HasPrefix(name, managedCredentialPrefix) || strings.HasPrefix(name, managedOwnerPrefix) {
			records[name] = text
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, damaged
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, damaged
	}
	return records, nil
}
