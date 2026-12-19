// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "sort"

// UnanswerableSenders names the senders of this mail that can no longer be
// replied to, with the SAME hint the send path would have given.
//
// Computed at read time and never stored: liveness is a fact about now, and
// core.Message is a ledgered struct whose json tags are frozen, so a
// `from_status` field on it would freeze a wire name for something that is
// stale the moment it is written.
//
// Empty, and therefore absent from the result, on the overwhelmingly common
// path where every sender is still there. This matters most for adopted mail:
// inherited mail is old by definition, so its senders are the likeliest rows on
// the board to have evaporated, and the feature that recovers stranded mail is
// the one that most reliably hands you mail you cannot answer. Reported from a
// live board, where the only correct reply was telling the sender the desk had
// changed hands, and that was the one reply the board could not deliver.
func (s *State) UnanswerableSenders(mail []*Message) []Result {
	seen := map[string]bool{}
	var out []Result
	for _, m := range mail {
		if m.From == "" || seen[m.From] || s.Answerable(m.From) {
			continue
		}
		seen[m.From] = true
		if service, ok := s.ServiceSenders[m.From]; ok {
			out = append(out, Result{
				"from": service.ID, "kind": KindService,
				"hint": "this is a notify-only service with no mailbox; contact its operator instead of replying",
			})
			continue
		}
		out = append(out, Result{"from": m.From, "hint": nearestAgentsHint(s, m.From)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["from"].(string) < out[j]["from"].(string) })
	return out
}
