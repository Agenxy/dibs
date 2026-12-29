// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Socket text can also appear in a typed prompt. An exact local match proves
// presentation of these bytes, independently of socket acceptance or who
// submitted the prompt. This evidence is private, ephemeral and single use.
type socketPromptEvidence struct {
	identity, digest string
	participants     int
	credited         bool
}

type socketPromptMail struct {
	serial, adopted uint64
	full            bool
}

func newSocketPromptEvidence(text string, participants int) *socketPromptEvidence {
	digest := sha256.Sum256([]byte(text))
	return &socketPromptEvidence{identity: rand.Text(), digest: hex.EncodeToString(digest[:]), participants: participants}
}

type nativeSocketPrompt struct {
	evidence *socketPromptEvidence
	offers   map[string]socketOffer
}

// NativeSocketPromptLookup must be entered through verified native hook
// ingress. It reads only the private offer identity and expected text hash.
func (e *Engine) NativeSocketPromptLookup(ctx context.Context, session, host string, saved NativeHookCustody) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if ctx.Err() != nil {
			return nil
		}
		match := e.currentNativeSocketPrompt(e.nativeHookRows(session, host, saved), session, "", time.Now())
		if match.evidence == nil {
			return nil
		}
		return core.Result{"offer_identity": match.evidence.identity, "offer_digest": match.evidence.digest}
	})
}

func (e *Engine) currentNativeSocketPrompt(rows []*core.Agent, session, identity string, now time.Time) nativeSocketPrompt {
	var match nativeSocketPrompt
	for _, row := range rows {
		offer := e.socketOffers[row.ID]
		if !e.nativeSocketOfferCurrent(row, offer, session, now) || (identity != "" && identity != offer.prompt.identity) {
			continue
		}
		if match.evidence == nil {
			match = nativeSocketPrompt{evidence: offer.prompt, offers: map[string]socketOffer{}}
		}
		if offer.prompt == match.evidence {
			match.offers[row.ID] = offer
		}
	}
	if match.evidence == nil || len(match.offers) != match.evidence.participants {
		return nativeSocketPrompt{}
	}
	return match
}

func (e *Engine) nativeSocketOfferCurrent(row *core.Agent, offer socketOffer, session string, now time.Time) bool {
	return offer.prompt != nil && !offer.prompt.credited && !offer.pastTurnBoundary &&
		offer.session == session && now.Sub(offer.at) < socketBusyCeiling &&
		e.socketEpochs[e.socketSessionKey(row)].id == offer.id && e.socketSessionHeld(row, session) &&
		row.CreatedSerial == offer.created && row.CredentialGeneration == offer.generation &&
		row.CurrentSession == offer.current && row.SessionID == offer.primary && e.nativeSocketSelectionCurrent(row, offer)
}

func (e *Engine) nativeSocketSelectionCurrent(row *core.Agent, offer socketOffer) bool {
	for _, item := range offer.promptMail {
		m := e.state.Messages[item.serial]
		if m == nil || m.To != row.ID || m.AdoptedAt != item.adopted || m.Consumed || m.Terminal() {
			return false
		}
	}
	if len(offer.announcements) > 0 {
		_, unacked := e.dueAnnouncements(row.ID)
		for _, key := range offer.announcements {
			if !slices.Contains(unacked, key) {
				return false
			}
		}
	}
	if len(offer.promptNotices) == 0 {
		return true
	}
	notices := e.unseenNotices(row.ID)
	for _, key := range offer.promptNotices {
		if !slices.ContainsFunc(notices, func(n notice) bool { return restartNoticeKey(row.ID, n) == key }) {
			return false
		}
	}
	return true
}

func (e *Engine) completeSocketNoticeKeys(agent string, wanted map[string]bool, complete map[uint64]uint64) []string {
	var keys []string
	for _, n := range e.unseenNotices(agent) {
		key := noticeKey(agent, n.Serial)
		// An outcome summary can point at a parent without including any of
		// the individual updates. Credit only fully quoted outcome units.
		if wanted[key] && (!n.ReadParent || n.Serial <= complete[n.Msg]) {
			keys = append(keys, restartNoticeKey(agent, n))
		}
	}
	return keys
}

func (e *Engine) creditNativeSocketPrompt(match nativeSocketPrompt) {
	if match.evidence == nil {
		return
	}
	match.evidence.credited = true
	for id, offer := range match.offers {
		row := e.state.Agents[id]
		var complete []string
		for _, item := range offer.promptMail {
			if item.full {
				complete = append(complete, noticeKey(id, item.serial))
			}
		}
		// Only credit presentation. Explicit read/ack owns body consumption,
		// handoff delivery and outcome read watermarks.
		e.markPresentation(row, "mail:", complete)
		e.markPresentation(row, "announcement:", offer.announcements)
		e.markPresentation(row, "", offer.promptNotices)
	}
}
