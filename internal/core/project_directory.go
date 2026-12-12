// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

func (s *State) admitProjectPublicMembers(p *Project, op *Op) error {
	if op.Kind != OpProjectPublish || op.PublicMembers == nil {
		return nil
	}
	seen := map[string]bool{}
	if len(*op.PublicMembers) > s.Limits.MaxAgents {
		return errf("E_PROJECT_PUBLIC", "pass a bounded list of current member IDs from list_projects",
			"too many exported project members")
	}
	for _, id := range *op.PublicMembers {
		if seen[id] || !p.member(s.Agents[id]) || !s.Answerable(id) {
			return errf("E_PROJECT_PUBLIC", "list distinct current member IDs from list_projects",
				"%q is not an eligible exported member", id)
		}
		seen[id] = true
	}
	return nil
}

func (p *Project) setPublicMembers(ids *[]string) {
	if ids == nil {
		return
	}
	p.PublicMembers = make(map[string]uint64, len(*ids))
	for _, id := range *ids {
		p.PublicMembers[id] = p.Members[id].CreatedSerial
	}
}

func (p *Project) exports(a *Agent) bool {
	created, found := p.PublicMembers[a.ID]
	return found && p.member(a) && created == a.CreatedSerial
}

// HasProjectPublicDirectory reports retained public membership policy.
func (s *State) HasProjectPublicDirectory() bool {
	for _, p := range s.Projects {
		if len(p.PublicMembers) != 0 {
			return true
		}
	}
	return false
}
