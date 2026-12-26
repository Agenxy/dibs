// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

// Tests replace the external installation root and native reader, never the
// recognition/decision. No environment variable can redirect a privileged job.
var (
	systemLaunchDaemons  = "/Library/LaunchDaemons"
	readSystemServiceJob = systemServiceJob
)

func systemServiceJob(label string) ([]byte, error) {
	if label != systemServiceLabel && label != systemBackupLabel {
		return nil, errors.New("unknown system service label")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, "/bin/launchctl", "print", "system/"+label)
	cmd.WaitDelay = time.Second
	out, err := executeAppServiceDiagnostic(cmd)
	if err != nil && strings.Contains(string(out), `Could not find service "`+label+`" in domain for system`) {
		return nil, errAppServiceNotLoaded
	}
	if err != nil {
		return nil, fmt.Errorf("system job not checked: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func systemServiceForBoard(dir string) (*systemServicePlan, error) {
	return systemJobForBoard(dir, false)
}

func systemServiceOrBackupForBoard(dir string) (*systemServicePlan, error) {
	p, err := systemServiceForBoard(dir)
	if err != nil || p != nil {
		return p, err
	}
	return systemJobForBoard(dir, true)
}

func systemJobForBoard(dir string, backup bool) (*systemServicePlan, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	label := systemServiceLabel
	if backup {
		label = systemBackupLabel
	}
	p, err := readSystemServiceFile(filepath.Join(systemLaunchDaemons, label+".plist"), backup)
	if errors.Is(err, os.ErrNotExist) {
		_, jobErr := readSystemServiceJob(label)
		if errors.Is(jobErr, errAppServiceNotLoaded) {
			return nil, nil
		}
		return nil, fmt.Errorf("system/%s may be loaded but its file is absent; not checked (%v). "+
			"Ask the administrator to inspect the exact job; do not configure a per-user replacement", label, jobErr)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot identify system/%s safely: %w; "+
			"ask the administrator to inspect its file before changing services", label, err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if paths.Canonical(abs) != paths.Canonical(p.dir) {
		return nil, nil // an explicitly different board, not a second supervisor
	}
	return &p, nil
}

func refuseSystemServiceChange(dir, action string) error {
	p, err := systemServiceOrBackupForBoard(dir)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	return fmt.Errorf("%s refused BEFORE stopping or changing anything: this board uses system/%s under %s, "+
		"not the per-user service. An administrator must use `sudo /bin/launchctl bootout system/%s` to stop it. "+
		"For updates, verify candidate -check BEFORE stop, compare a whole stopped-folder copy by SHA256, "+
		"and preserve the old programs and serving-build.json for rollback. "+
		"Follow docs/HUB-MOVE.md; dibs upgrade is not a privileged updater", action, p.label(), p.user, p.label())
}

func refuseSelectedSystemService(action string) error {
	return refuseSystemServiceChange(paths.DataDir(), action)
}

func readSystemServiceFile(path string, backup bool) (systemServicePlan, error) {
	p := systemServicePlan{backup: backup}
	info, err := os.Lstat(path)
	if err != nil {
		return p, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return p, errors.New("system plist must be a regular file of at most 1 MiB, not a symlink")
	}
	f, err := os.Open(path) // #nosec G304 -- fixed root-controlled installation path
	if err != nil {
		return p, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return p, errors.New("cannot read bounded system plist")
	}
	node, err := readPolicyPlist(body)
	if err != nil {
		return p, err
	}
	value, err := servicePlistValue(node)
	if err != nil {
		return p, err
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return p, errors.New("system plist must contain one dictionary")
	}
	return systemServiceFromFields(fields, backup)
}

func systemServiceFromFields(f map[string]any, backup bool) (systemServicePlan, error) {
	p := systemServicePlan{backup: backup}
	if err := systemServiceKnownFields(f, backup); err != nil {
		return p, err
	}
	p.user, _ = f["UserName"].(string)
	p.group, _ = f["GroupName"].(string)
	env, _ := f["EnvironmentVariables"].(map[string]any)
	if len(env) != 4 || env["PATH"] != "/usr/bin:/bin:/usr/sbin:/sbin" || env["DIBS_SERVICE_LOG"] != "1" {
		return p, errors.New("system job must retain the reviewed explicit environment without extra entries")
	}
	p.home, _ = env["HOME"].(string)
	p.dir, _ = env["DIBS_DIR"].(string)
	args, _ := f["ProgramArguments"].([]any)
	if len(args) > 0 {
		p.program, _ = args[0].(string)
	}
	stdout, _ := f["StandardOutPath"].(string)
	stderr, _ := f["StandardErrorPath"].(string)
	p.logs = filepath.Dir(stdout)
	if err := p.validate(); err != nil {
		return p, err
	}
	if err := p.validateJobArguments(f, args, stdout, stderr); err != nil {
		return p, err
	}
	return p.readJobTrigger(f)
}

func (p systemServicePlan) validateJobArguments(f map[string]any, args []any, stdout, stderr string) error {
	if f["Label"] != p.label() || f["Umask"] != int64(63) {
		return errors.New("system service label, umask or execution fields differ from the supported plan")
	}
	want := make([]any, 0, len(p.arguments()))
	for _, a := range p.arguments() {
		want = append(want, a)
	}
	if !reflect.DeepEqual(args, want) || stdout != filepath.Join(p.logs, p.logPrefix()+".stdout.log") ||
		stderr != filepath.Join(p.logs, p.logPrefix()+".stderr.log") {
		return errors.New("system job arguments or private log paths differ from the supported plan")
	}
	return nil
}

func (p systemServicePlan) readJobTrigger(f map[string]any) (systemServicePlan, error) {
	if !p.backup {
		if f["RunAtLoad"] != true || f["KeepAlive"] != true {
			return p, errors.New("system server must use RunAtLoad and KeepAlive")
		}
		return p, nil
	}
	calendar, _ := f["StartCalendarInterval"].(map[string]any)
	hour, h := calendar["Hour"].(int64)
	minute, m := calendar["Minute"].(int64)
	if len(calendar) != 2 || !h || !m || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return p, errors.New("system backup must be one daily job without KeepAlive")
	}
	p.hour, p.minute = int(hour), int(minute)
	return p, nil
}

func systemServiceKnownFields(fields map[string]any, backup bool) error {
	known := map[string]bool{
		"Label": true, "UserName": true, "GroupName": true, "ProgramArguments": true,
		"EnvironmentVariables": true, "Umask": true, "StandardOutPath": true, "StandardErrorPath": true,
	}
	if backup {
		known["StartCalendarInterval"] = true
	} else {
		known["RunAtLoad"], known["KeepAlive"] = true, true
	}
	for key := range fields {
		if !known[key] {
			return fmt.Errorf("unsupported system service field %q; administrator must review before service changes", key)
		}
	}
	return nil
}
