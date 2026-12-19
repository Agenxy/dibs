// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

func serviceAddressError() error {
	return errf("E_SERVICE_ADDRESS", "choose an unreserved name or ID; revoked service identities remain reserved",
		"this address belongs to a different identity kind")
}

func (s *State) serviceAddressReserved(ref string) bool {
	if ref == "" {
		return false
	}
	for _, service := range s.ServiceSenders {
		if ref == service.ID || ref == service.Name {
			return true
		}
	}
	return false
}

// Admission only. In particular, agentID's historical allocation algorithm
// and old folds remain unchanged even for a ledger containing a collision.
func (s *State) admitServiceAddresses(op *Op) error {
	var refs []string
	switch op.Kind {
	case OpServiceAdd:
		if c := op.ServiceSender; c != nil {
			for _, agent := range s.Agents {
				if c.ID == agent.ID || c.ID == agent.Name || c.Name == agent.ID || c.Name == agent.Name {
					return serviceAddressError()
				}
			}
		}
		return nil
	case OpRegister:
		if prior := s.ReattachTarget(op); prior != nil {
			refs = append(refs, prior.ID, prior.Name)
		}
		if op.Name != "" {
			refs = append(refs, op.Name, agentID(s, op.Name))
		}
	case OpUpdate:
		refs = append(refs, op.Name)
	case OpResume, OpBindSession:
		refs = append(refs, op.Name, op.AgentID)
		if actor := s.AgentByToken(op.Token); actor != nil {
			refs = append(refs, actor.ID, actor.Name)
		}
	case OpAdoptAgent, OpMergeAgents:
		refs = append(refs, op.To, op.Adopt, op.MergeInto, op.RecoverFrom)
	default:
		return nil
	}
	for _, ref := range refs {
		if s.serviceAddressReserved(ref) {
			return serviceAddressError()
		}
	}
	return nil
}
