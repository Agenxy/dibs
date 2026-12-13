// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package machineid

import (
	"context"
	"regexp"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

var platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([0-9A-Fa-f-]+)"`)

// platformID reads IOPlatformUUID, the hardware UUID System Information
// shows. ioreg needs no privilege and raises no prompt.
func platformID() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := procexec.Command(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return ""
	}
	if m := platformUUID.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return ""
}
