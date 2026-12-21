// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/paths"
)

func (p *appServicePlan) needsExistingCutover() (bool, error) {
	if !p.needsRegistration {
		return true, nil
	}
	job := observeAppServiceLaunch()
	if !job.known {
		return false, errors.New("cannot inspect the loaded Dibs job before registration; " +
			"run dibs doctor, then retry dibs configure --service; nothing was started")
	}
	p.staleJob = !job.absent && job.pid == 0 && (job.state == "spawn failed" || job.state == "not running")
	return !job.absent, nil
}

// Called only by explicit configure/upgrade cutover, never a diagnostic. BTM
// can forget the record while launchd retains its failed job (#869). Recreate
// and unregister lets smd remove that job before resorting to exact bootout.
func (p *appServicePlan) removeStaleJob() error {
	if err := p.unregisterStaleRecord(); err != nil {
		return err
	}
	if job := observeAppServiceLaunch(); job.known && job.absent {
		return nil
	}
	return p.recreateThenRemoveStaleJob()
}

func (p *appServicePlan) unregisterStaleRecord() error {
	status, err := appServiceCall(p.app, "unregister")
	if err != nil {
		return err
	}
	if status.Status != "not-registered" && status.Status != "not-found" {
		return fmt.Errorf("service removal returned %s; run dibs doctor; no replacement was started", status.Status)
	}
	return nil
}

func (p *appServicePlan) recreateThenRemoveStaleJob() error {
	if err := p.requireStaleJob(); err != nil {
		return err
	}
	if status, err := appServiceCall(p.app, "register"); err != nil {
		return err
	} else if status.Status != "enabled" {
		return fmt.Errorf("recreating the stale service record returned %s; run dibs doctor", status.Status)
	}
	if err := p.unregisterStaleRecord(); err != nil {
		return err
	}
	if job := observeAppServiceLaunch(); job.known && job.absent {
		return nil
	}
	return p.bootoutStaleJob()
}

func (p *appServicePlan) bootoutStaleJob() error {
	// Hold the directory lock across the fresh observation and bootout, so a
	// daemon cannot take the board between the safety check and the mutation.
	release, err := paths.LockBoardDirectory(p.dir)
	if err != nil {
		return fmt.Errorf("cannot prove this board has no daemon before stale-job bootout: %w; "+
			"run dibs doctor; nothing was booted out", err)
	}
	defer release()
	if err := p.requireStaleJob(); err != nil {
		return err
	}
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), appServiceLabel)
	if out, err := runAppLaunchctl("bootout", target); err != nil {
		return fmt.Errorf("stale Dibs job bootout failed: %w: %s; run dibs doctor", err, out)
	}
	if job := observeAppServiceLaunch(); !job.known || !job.absent {
		return errors.New("stale Dibs job removal is unconfirmed; run dibs doctor; no replacement was started")
	}
	return nil
}

func (p *appServicePlan) requireStaleJob() error {
	job := observeAppServiceLaunch()
	if !job.known || job.absent || job.pid != 0 || (job.state != "spawn failed" && job.state != "not running") {
		return errors.New("loaded Dibs job is running or its failed state cannot be confirmed; " +
			"run dibs doctor; no stale-job repair was attempted")
	}
	return nil
}

func (p *appServicePlan) confirmRepairedProgram() error {
	job := observeAppServiceLaunch()
	pid := runningDaemon(p.dir).pid
	if !job.owns(pid) {
		return errors.New("board answered but the repaired installed service does not own its daemon; " +
			"run dibs doctor; service repair is not confirmed")
	}
	program, err := loadedProcessExecutable(pid)
	resolved, resolveErr := filepath.EvalSymlinks(program)
	want := filepath.Join(p.app, "Contents", "MacOS", "dibd")
	if err := errors.Join(err, resolveErr); err != nil {
		return fmt.Errorf("cannot confirm repaired service executable: %w; run dibs doctor", err)
	}
	if resolved != want {
		return fmt.Errorf("repaired service program %q is not installed bundle program %q; run dibs doctor", program, want)
	}
	return nil
}
