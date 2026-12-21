// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
)

// Unpack extracts regular files into an empty, private staging directory.
// The caller owns staging and removes it on any failure.
func Unpack(ctx context.Context, src io.Reader, dir string, maxBytes int64) (Manifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(contextReader{ctx, src})
	for {
		entry, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Manifest{}, err
		}
		if err := unpackMember(root, tr, entry, maxBytes); err != nil {
			return Manifest{}, err
		}
		maxBytes -= entry.Size
	}
	// tar stops at its end marker. Drain to EOF so an encrypted reader
	// authenticates the final chunk and exposes trailing-data errors.
	if n, err := io.Copy(io.Discard, contextReader{ctx, src}); err != nil || n != 0 {
		return Manifest{}, errors.Join(errors.New("archive ended with invalid trailing data"), err)
	}
	return ReadManifest(dir)
}

func unpackMember(root *os.Root, src io.Reader, entry *tar.Header, left int64) error {
	if entry.Typeflag != tar.TypeReg || !fs.ValidPath(entry.Name) ||
		entry.Name == "." || strings.Contains(entry.Name, "\\") || strings.Contains(entry.Name, ":") ||
		entry.Size < 0 || entry.Size > left {
		return fmt.Errorf("invalid or oversized backup archive member %q", entry.Name)
	}
	name := filepath.FromSlash(entry.Name)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(out, src, entry.Size)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// ReadManifest loads the manifest from a private staged backup.
func ReadManifest(dir string) (Manifest, error) {
	var manifest Manifest
	got, err := localtransport.ReadPrivateFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return manifest, err
	}
	err = json.Unmarshal(got, &manifest)
	return manifest, err
}
