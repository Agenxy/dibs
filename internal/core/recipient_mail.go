// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// recipientMailIndex is only membership, not delivery/capacity policy. Pointers
// observe all message-state changes directly. Unlike the sorted idle mail index,
// this unsorted view survives operations; only add/remove/readdress changes it.
// Unexported and never encoded. Losing it (including a snapshot reload) merely
// rebuilds it from Messages. Tests exclude it from recorded-state equality and
// compare every trusted recipient bucket against a fresh rebuild.
type recipientMailIndex struct {
	to map[string]map[uint64]*Message
}

var checkCapacityCandidates func(*State, string, map[uint64]*Message)

func (s *State) capacityCandidates(agent string) map[uint64]*Message {
	if s.recipientIdx == nil {
		x := &recipientMailIndex{to: map[string]map[uint64]*Message{}}
		for serial, m := range s.Messages {
			x.add(serial, m)
		}
		s.recipientIdx = x
	}
	candidates := s.recipientIdx.to[agent]
	if checkCapacityCandidates != nil {
		checkCapacityCandidates(s, agent, candidates)
	}
	return candidates
}

func (x *recipientMailIndex) add(serial uint64, m *Message) {
	if x.to[m.To] == nil {
		x.to[m.To] = map[uint64]*Message{}
	}
	x.to[m.To][serial] = m
}

func (x *recipientMailIndex) remove(serial uint64, to string) {
	delete(x.to[to], serial)
	if len(x.to[to]) == 0 {
		delete(x.to, to)
	}
}

func (s *State) putMessage(m *Message) {
	if s.recipientIdx != nil {
		if old := s.Messages[m.Serial]; old != nil {
			s.recipientIdx.remove(m.Serial, old.To)
		}
		s.recipientIdx.add(m.Serial, m)
	}
	s.Messages[m.Serial] = m
	s.mailChanged()
}

func (s *State) removeMessage(serial uint64) {
	if old := s.Messages[serial]; old != nil && s.recipientIdx != nil {
		s.recipientIdx.remove(serial, old.To)
	}
	delete(s.Messages, serial)
	s.mailChanged()
}

func (s *State) readdressMessage(m *Message, to string) {
	if s.recipientIdx != nil {
		s.recipientIdx.remove(m.Serial, m.To)
	}
	m.To = to
	if s.recipientIdx != nil {
		s.recipientIdx.add(m.Serial, m)
	}
	s.mailChanged()
}
