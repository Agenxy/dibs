// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/paths"
)

func (d *diagnosis) runLinks(_ bool) error {
	err := adminOnly("doctor --links", func() error {
		selected, err := paths.SelectDir(false)
		if err != nil {
			return err
		}
		d.dataDir = selected.Dir
		raw, err := adminPost("/api/admin/links", map[string]string{"action": "doctor"})
		if err != nil {
			return err
		}
		var report boardlink.Diagnostics
		if err := json.Unmarshal(raw, &report); err != nil {
			return err
		}
		if report.Links == nil {
			return errors.New("the daemon did not return link diagnostics")
		}
		if !report.ListenerEnabled {
			d.note("the local [link] listener is disabled")
		}
		if len(report.Links) == 0 {
			d.note("there are no active board links")
		}
		for _, link := range report.Links {
			d.reportLink(link.Alias, link.Remote, link.State)
		}
		return nil
	})
	if err != nil {
		d.bad("could not check board links", err.Error())
	}
	return earlyDoctorResult(d.probs, d.warns)
}

func (d *diagnosis) reportLink(alias, remote, state string) {
	label := "board link " + alias + " at " + remote
	const forward = "check supgang forward here and supgang expose on the peer, if this route uses Supgang"
	switch state {
	case boardlink.PinnedTLS:
		d.ok(label + " reached the pinned TLS key")
	case boardlink.WrongKey:
		d.bad(label+" served a different TLS key",
			"check the selected route and peer's link fingerprint before creating a fresh enrollment")
	case boardlink.DialFailed:
		d.bad(label+" could not open a TCP connection", forward)
	case boardlink.TLSFailed:
		d.bad(label+" opened TCP but pinned TLS did not complete", forward)
	default:
		d.bad(label+" returned an unknown reachability state", "update dibs and dibd together")
	}
}
