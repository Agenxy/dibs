// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
)

func publishBridgeUnit(target, body, dir string) (bool, error) {
	info, err := os.Lstat(target)
	if runtimeGOOS() != "darwin" || errors.Is(err, os.ErrNotExist) {
		return false, writeUnit(target, body)
	}
	if err != nil {
		return false, err
	}
	if !localtransport.OwnedRegularFile(info) || info.Mode().Perm()&0o022 != 0 || info.Size() > 1<<20 {
		return false, fmt.Errorf("bridge unit %s is not a protected owned regular file; "+
			"inspect its owner, links and modes", target)
	}
	if err := localtransport.AuthorityFile(target); err != nil {
		return false, err
	}
	// #nosec G304,G703 -- fixed generated-unit path selected by this profile.
	before, err := os.ReadFile(target)
	if err != nil {
		return false, err
	}
	next, err := canonicalBridgeRefresh(target, dir, before)
	if err != nil {
		return false, err
	}
	if bytes.Equal(before, []byte(next)) && info.Mode().Perm() == 0o600 {
		return true, nil
	}
	return false, replaceGeneratedBridgeUnit(target, info, before, next)
}

func replaceGeneratedBridgeUnit(target string, info os.FileInfo, before []byte, next string) error {
	if _, err := os.Lstat(target + ".replaced"); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("bridge backup %s.replaced already exists; "+
			"preserve it at another private path before refreshing", target)
	}
	if err := atomicUnitFile(target+".replaced", before); err != nil {
		return err
	}
	// Refuse a concurrent edit, including replacement of the inode.
	current, err := os.Lstat(target)
	if err != nil || !os.SameFile(info, current) {
		return errors.New("bridge unit changed during refresh; inspect it and retry")
	}
	latest, err := os.ReadFile(target) // #nosec G304,G703 -- same verified unit.
	if err != nil || !bytes.Equal(before, latest) {
		return errors.New("bridge unit edited during refresh; preserve edits before retrying")
	}
	return atomicUnitFile(target, []byte(next))
}

func canonicalBridgeRefresh(target, dir string, before []byte) (string, error) {
	fields, err := appServiceDictionary(target)
	if err != nil {
		return "", err
	}
	args, ok := fields["ProgramArguments"].([]any)
	if !ok || len(args) != 2 || args[1] != "host-bridge" {
		return "", errors.New("bridge ProgramArguments differs; preserve hand edits before reconfiguring")
	}
	bin, ok := args[0].(string)
	if !ok || !filepath.IsAbs(bin) {
		return "", errors.New("bridge binary path differs; inspect it before reconfiguring")
	}
	env, err := recordedBridgeEnvironment(fields, dir)
	if err != nil {
		return "", err
	}
	_, current, _, err := bridgeUnit("darwin", bin, dir, env)
	if err != nil {
		return "", err
	}
	legacy := strings.ReplaceAll(current, "  <key>Umask</key><integer>63</integer>\n", "")
	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		legacy = strings.Replace(legacy, "<key>"+key+"</key><string>/dev/null</string>",
			"<key>"+key+"</key><string>"+xmlText(filepath.Join(dir, "host-bridge.log"))+"</string>", 1)
	}
	if !bytes.Equal(before, []byte(current)) && !bytes.Equal(before, []byte(legacy)) {
		expected := current
		if env["DIBS_SERVICE_LOG"] == "" {
			expected = legacy
		}
		return "", fmt.Errorf("bridge unit differs from generated template at line %d; "+
			"preserve hand edits before reconfiguring",
			firstUnitDifference(before, []byte(expected)))
	}
	env["DIBS_SERVICE_LOG"] = "1"
	_, next, _, err := bridgeUnit("darwin", bin, dir, env)
	return next, err
}

func firstUnitDifference(a, b []byte) int {
	left, right := bytes.Split(a, []byte("\n")), bytes.Split(b, []byte("\n"))
	for i := 0; i < len(left) && i < len(right); i++ {
		if !bytes.Equal(left[i], right[i]) {
			return i + 1
		}
	}
	return min(len(left), len(right)) + 1
}

func recordedBridgeEnvironment(fields map[string]any, dir string) (map[string]string, error) {
	values, ok := fields["EnvironmentVariables"].(map[string]any)
	if !ok {
		return nil, errors.New("bridge EnvironmentVariables differs; preserve edits before reconfiguring")
	}
	allowed := map[string]bool{
		"DIBS_ADDR": true, "DIBS_DIR": true, "DIBS_BOARD_PEER": true,
		"DIBS_HOST_ID": true, "DIBS_TRANSPORT": true, "PATH": true, "DIBS_SERVICE_LOG": true,
	}
	env := map[string]string{}
	for key, value := range values {
		text, ok := value.(string)
		if !allowed[key] || !ok {
			return nil, fmt.Errorf("bridge environment %s differs; preserve the hand-edited unit", key)
		}
		env[key] = text
	}
	if env["DIBS_DIR"] != dir || env["DIBS_ADDR"] == "" {
		return nil, errors.New("bridge recorded board/profile differs; refusing to retarget it")
	}
	return env, nil
}

// Unit files are per-user private configuration. Publish a complete 0600 image
// without following a destination link or preserving an old 0644 mode.
func atomicUnitFile(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dibs-unit-*")
	if err != nil {
		return err
	}
	// #nosec G703 -- exact private temporary file created above, not a glob or supplied deletion target.
	defer func() { _ = os.Remove(f.Name()) }()
	_, werr := f.Write(body)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if localtransport.Supported() {
		if err := localtransport.PrivateFile(f.Name(), false); err != nil {
			return err
		}
	}
	// #nosec G703 -- generated unit/backup path under this user's service directory, published atomically.
	return os.Rename(f.Name(), path)
}
