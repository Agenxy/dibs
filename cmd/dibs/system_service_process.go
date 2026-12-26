// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

type systemServiceIdentity struct {
	uid, gid string
	groups   []string
}

func (s systemServiceIdentity) privileged() bool {
	return s.uid == "0" || s.gid == "0" || s.gid == "80" ||
		slices.Contains(s.groups, "80") || slices.Contains(s.groups, "0")
}

var systemProcessIdentity = readSystemProcessIdentity

func readSystemProcessIdentity(pid int) (systemServiceIdentity, error) {
	var result systemServiceIdentity
	if pid <= 0 {
		return result, errors.New("no running pid")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := procexec.Command(ctx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "uid=,gid=").Output()
	fields := strings.Fields(string(out))
	if err != nil {
		return result, fmt.Errorf("actual process account not checked: ps failed: %w", err)
	}
	if len(fields) != 2 {
		return result, errors.New("actual process account not checked: ps changed format")
	}
	for _, field := range fields {
		if _, err := strconv.ParseUint(field, 10, 32); err != nil {
			return result, errors.New("actual process uid/gid not checked: nonnumeric ps output")
		}
	}
	result.uid, result.gid = fields[0], fields[1]
	account, err := user.LookupId(result.uid)
	if err != nil {
		return result, fmt.Errorf("running account membership not checked: %w", err)
	}
	result.groups, err = account.GroupIds()
	return result, err
}

type systemLoadedJob struct {
	fields map[string]string
	args   []string
	env    map[string]string
}

// Only the exact job's fields count. Nested repeated pid/program keys must not
// masquerade as the owner. Unknown/duplicate output is never a positive proof.
func parseSystemLoadedJob(body []byte, label string) (systemLoadedJob, error) {
	r := systemLoadedJob{fields: map[string]string{}, env: map[string]string{}}
	if !strings.HasPrefix(string(body), "system/"+label+" = {\n") {
		return r, errors.New("loaded system job not checked: unexpected launchctl header")
	}
	block := ""
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "\t\t") {
			if err := r.readBlock(block, strings.TrimPrefix(line, "\t\t")); err != nil {
				return r, err
			}
			continue
		}
		block = ""
		line, oneTab := strings.CutPrefix(line, "\t")
		key, value, field := strings.Cut(line, " = ")
		if !oneTab || !field {
			continue
		}
		if _, exists := r.fields[key]; exists {
			return r, errors.New("loaded system job not checked: duplicate field " + key)
		}
		r.fields[key] = value
		if value == "{" {
			block = key
		}
	}
	return r, nil
}

func (r *systemLoadedJob) readBlock(block, line string) error {
	switch block {
	case "arguments":
		r.args = append(r.args, line)
	case "environment":
		key, value, ok := strings.Cut(line, " => ")
		if !ok {
			return errors.New("loaded system environment not checked: unrecognized field")
		}
		if _, exists := r.env[key]; exists {
			return errors.New("loaded system environment not checked: duplicate field")
		}
		r.env[key] = value
	}
	return nil
}
