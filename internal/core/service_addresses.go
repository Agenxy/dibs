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
		return s.admitServiceMintAddresses(op.ServiceSender)
	case OpRegister:
		refs = append(refs, op.RecoverFrom)
		if prior := s.ReattachTarget(op); prior != nil {
			refs = append(refs, prior.ID, prior.Name)
		}
		if op.Name != "" {
			refs = append(refs, op.Name, agentID(s, op.Name))
		}
	case OpUpdate:
		refs = append(refs, op.Name)
	case OpResume, OpBindSession:
		refs = s.serviceResumeAddresses(op)
	case OpAdoptAgent, OpMergeAgents:
		refs = append(refs, op.To, op.Adopt, op.MergeInto, op.RecoverFrom, op.Space)
	case OpSendMessage:
		refs = append(refs, op.Adopt)
		if op.Merge != nil {
			refs = append(refs, op.Merge.From, op.Merge.Into)
		}
		if op.Recovery != nil {
			refs = append(refs, op.Recovery.From, op.Recovery.Into)
		}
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

func (s *State) serviceResumeAddresses(op *Op) []string {
	refs := []string{op.Name, op.AgentID}
	if actor := s.AgentByToken(op.Token); actor != nil {
		refs = append(refs, actor.ID, actor.Name)
	}
	if actor := s.Agents[s.Nonces[op.Nonce]]; actor != nil {
		refs = append(refs, actor.ID, actor.Name)
	}
	return refs
}

// AdmitServiceAliases checks former names, a disposable view rather than State. The writer
// supplies that view for the same reason it does for AdmitNameChange.
func (s *State) AdmitServiceAliases(op *Op, aliases *AgentNameAliases) error {
	if op.Kind != OpServiceAdd || op.ServiceSender == nil || aliases == nil {
		return nil
	}
	for _, ref := range []string{op.ServiceSender.ID, op.ServiceSender.Name} {
		if len(aliases.Candidates(s, ref, false)) > 0 {
			return serviceAddressError()
		}
	}
	return nil
}

func (s *State) admitServiceMintAddresses(c *ServiceSender) error {
	if c == nil {
		return nil
	}
	for id, other := range s.ServiceSenders {
		if id != c.ID && (c.ID == other.Name || c.Name == other.ID || c.Name == other.Name) {
			return serviceAddressError()
		}
	}
	for _, agent := range s.Agents {
		if c.ID == agent.ID || c.ID == agent.Name || c.Name == agent.ID || c.Name == agent.Name {
			return serviceAddressError()
		}
	}
	return nil
}
