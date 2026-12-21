// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// An explicit installation step, never part of building a preview. Keep this
// external boundary separate so an installer fixture cannot register a scratch
// production-id bundle with LaunchServices while testing copy/sign/stamp logic.
func registerInstalledBundle(app string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const registrar = "/System/Library/Frameworks/CoreServices.framework/Frameworks/" +
		"LaunchServices.framework/Support/lsregister"
	// #nosec G204 -- fixed system registrar; app is the installer's output flag.
	cmd := procexec.Command(ctx, registrar, "-f", app)
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("register installed app with LaunchServices: %w: %s", err, out)
	}
	return nil
}
