// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
)

// deviceKey proves possession of a joined machine's private profile, not
// human presence. It is deliberately separate from legacy biometric keys.
type deviceKey struct{ file string }

func (k deviceKey) read() (*ecdsa.PrivateKey, error) {
	b, err := localtransport.ReadPrivateFile(k.file)
	if err != nil {
		return nil, err
	}
	value, err := x509.ParsePKCS8PrivateKey(b)
	if err != nil {
		return nil, err
	}
	key, ok := value.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("host human device key is not P-256")
	}
	return key, nil
}

func (k deviceKey) Create() (string, error) {
	key, err := k.read()
	if errors.Is(err, os.ErrNotExist) {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		der, merr := x509.MarshalPKCS8PrivateKey(key)
		if merr != nil {
			return "", merr
		}
		// Publish a complete private file atomically. Concurrent attachments
		// converge on the first key, never overwrite one another's authority.
		f, ferr := os.CreateTemp(filepath.Dir(k.file), ".host-human-key-*")
		if ferr != nil {
			return "", ferr
		}
		defer func() { _ = os.Remove(f.Name()) }()
		_, werr := f.Write(der)
		cerr := f.Close()
		if werr != nil {
			return "", werr
		}
		if cerr != nil {
			return "", cerr
		}
		if lerr := os.Link(f.Name(), k.file); lerr != nil && !errors.Is(lerr, os.ErrExist) {
			return "", lerr
		}
		key, err = k.read()
	}
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	return base64.StdEncoding.EncodeToString(der), err
}

func (k deviceKey) Sign(msg []byte, _ string) (string, error) {
	key, err := k.read()
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	return base64.StdEncoding.EncodeToString(sig), err
}
