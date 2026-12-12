// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package supgang

import "time"

// LinkServiceName advertises the board's pairwise link key. ServiceName
// advertises the board CA used by joined hosts.
const LinkServiceName = "dibs-link"

// LinkService finds one valid, unexpired link advert from the verified peer
// projection. The local row is verified by the running Supgang control service.
func (p Peer) LinkService(now time.Time) (Service, bool) {
	if p.ExpiresAt <= now.Unix() || (p.Status != "fresh" && p.Status != "running") {
		return Service{}, false
	}
	var advert Service
	for _, s := range p.Services {
		if s.Name != LinkServiceName {
			continue
		}
		if advert.Name != "" || s.Valid() != nil {
			return Service{}, false
		}
		advert = s
	}
	return advert, advert.Name != ""
}
