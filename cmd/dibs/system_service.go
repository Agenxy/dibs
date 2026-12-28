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
	"slices"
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

const (
	systemDiagnosticProbeLimit = 3 * time.Second
	systemChangeProbeLimit     = 15 * time.Second
)

func systemServiceJob(label string, limit time.Duration) ([]byte, error) {
	if label != systemServiceLabel && label != systemBackupLabel {
		return nil, errors.New("unknown system service label")
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := procexec.Command(ctx, "/bin/launchctl", "print", "system/"+label)
	cmd.WaitDelay = time.Second
	out, err := executeAppServiceDiagnostic(cmd)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("system job not checked: %w", ctx.Err())
	}
	if err != nil && strings.Contains(string(out), `Could not find service "`+label+`" in domain for system`) {
		return nil, errAppServiceNotLoaded
	}
	if err != nil {
		return nil, fmt.Errorf("system job not checked: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func systemServiceOrBackupForBoard(dir string) (*systemServicePlan, error) {
	return systemServiceOrBackupWithin(dir, systemChangeProbeLimit)
}

func systemServiceOrBackupWithin(dir string, limit time.Duration) (*systemServicePlan, error) {
	p, err := systemJobForBoardWithin(dir, false, limit)
	if p != nil || (err != nil && !isSystemProbeUncertain(err)) {
		return p, err
	}
	backup, backupErr := systemJobForBoardWithin(dir, true, limit)
	if backup != nil || (backupErr != nil && !isSystemProbeUncertain(backupErr)) {
		return backup, backupErr
	}
	return nil, errors.Join(err, backupErr)
}

func systemJobForBoardWithin(dir string, backup bool, limit time.Duration) (*systemServicePlan, error) {
	if runtime.GOOS == "linux" {
		return linuxSystemJobForBoard(dir, backup, limit)
	}
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	label := systemServiceLabel
	if backup {
		label = systemBackupLabel
	}
	p, err := readSystemServiceFile(filepath.Join(systemLaunchDaemons, label+".plist"), backup)
	if errors.Is(err, os.ErrNotExist) {
		return nil, checkSystemJobWithoutPlist(label, limit)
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
		// The installed file is not the loaded job. A partial administrator
		// update can name A here while launchd still serves selected board B.
		return nil, verifyOtherBoardSystemJob(p, limit)
	}
	return &p, nil
}

func verifyOtherBoardSystemJob(p systemServicePlan, limit time.Duration) error {
	body, err := readSystemServiceJob(p.label(), limit)
	if errors.Is(err, errAppServiceNotLoaded) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("loaded system/%s not checked before selecting another board (probe limit %s): %w; "+
			"run `/bin/launchctl print system/%s` before changing anything", p.label(), limit, err, p.label())
	}
	job, err := parseSystemLoadedJob(body, p.label())
	if err != nil {
		return fmt.Errorf("loaded system/%s cannot be compared with its file: %w; "+
			"run `/bin/launchctl print system/%s` before changing anything", p.label(), err, p.label())
	}
	if !loadedSystemJobMatchesFileBoard(p, job) {
		return fmt.Errorf("loaded system/%s does not establish a matching file/board invocation "+
			"(mismatched or unavailable evidence); refusing to treat another board as safe. "+
			"Run `/bin/launchctl print system/%s` and reconcile the reviewed file and loaded job before changing anything",
			p.label(), p.label())
	}
	return nil
}

func loadedSystemJobMatchesFileBoard(p systemServicePlan, job systemLoadedJob) bool {
	if job.fields["program"] != p.program {
		return false
	}
	want := p.arguments()
	actual := slices.Clone(job.args)
	if len(actual) != len(want) {
		return false
	}
	if !p.backup {
		if !filepath.IsAbs(actual[2]) {
			return false
		}
		actual[2], want[2] = paths.Canonical(actual[2]), paths.Canonical(want[2])
	}
	board := job.env["DIBS_DIR"]
	return slices.Equal(actual, want) && filepath.IsAbs(board) && paths.Canonical(board) == paths.Canonical(p.dir)
}

// Missing file plus a failed probe is NOT evidence of an installation. Keep it
// distinct from a positively loaded job so doctor can warn and continue, while
// commands which change supervision still refuse with a bounded corrective call.
type systemProbeUncertain struct {
	label string
	limit time.Duration
	cause error
}

func (e *systemProbeUncertain) Error() string {
	if runtime.GOOS == "linux" {
		return fmt.Sprintf("system unit %s.service not checked (no reviewed file; probe limit %s): %v; "+
			"inspect `systemctl --system show %s.service` before changing supervision; "+
			"unknown is not proof of absence", e.label, e.limit, e.cause, e.label)
	}
	return fmt.Sprintf("system/%s not checked (no plist; probe limit %s): %v. "+
		"Run `/bin/launchctl print system/%s` to inspect this exact job. "+
		"The probe changed nothing; an unknown result is not proof that the job is absent",
		e.label, e.limit, e.cause, e.label)
}

func (e *systemProbeUncertain) Unwrap() error { return e.cause }

func isSystemProbeUncertain(err error) bool {
	var uncertain *systemProbeUncertain
	return errors.As(err, &uncertain)
}

func checkSystemJobWithoutPlist(label string, limit time.Duration) error {
	body, err := readSystemServiceJob(label, limit)
	if errors.Is(err, errAppServiceNotLoaded) {
		return nil
	}
	if err == nil {
		_, err = parseSystemLoadedJob(body, label)
		if err == nil {
			return fmt.Errorf("system/%s is loaded but its plist is absent. "+
				"Run `/bin/launchctl print system/%s` and ask the administrator to reconcile "+
				"that exact loaded job before changing services; do not configure a per-user replacement", label, label)
		}
	}
	return &systemProbeUncertain{label: label, limit: limit, cause: err}
}

func refuseSystemServiceChange(dir, action string) error {
	p, err := systemServiceOrBackupForBoard(dir)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	if runtime.GOOS == "linux" {
		return fmt.Errorf("%s refused: this board has a dedicated Linux system service %s.service; "+
			"administrator: stop the system backup timer/job and daemon with systemctl --system, "+
			"verify MainPID=0 and no board lock owner, then follow docs/HUB-MOVE.md; "+
			"never install a per-user supervisor or mutate this root-controlled service", action, p.label())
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
	// Recognize only the canonical daemon-only suffix that the renderer emits.
	// Full argument equality below still rejects duplicates and unknown flags.
	p.requireIncidentFloor = !backup && len(args) == 4 && args[3] == "-require-incident-floor"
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
