// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/hex"
	"reflect"
	"slices"
	"strings"
	"time"
)

// KindService identifies presentation-only service senders, never agent rows.
const KindService AgentKind = "service"

// Service sender operation kinds have their own persisted reader feature.
const (
	OpServiceAdd          = "service_add"
	OpServiceRevoke       = "service_revoke"
	OpServiceNotify       = "service_notify"
	FeatureServiceSenders = "service-senders/v1"
)

// ServiceSender is durable authority, not a session or mailbox. A revoked
// record retains provenance and its generation, but has no verifier.
type ServiceSender struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Recipients       []string          `json:"recipients"`
	RecipientCreated map[string]uint64 `json:"recipient_created"`
	MayAlertHuman    bool              `json:"may_alert_human,omitempty"`
	Verifier         string            `json:"verifier,omitempty"`
	Generation       uint64            `json:"generation"`
	LastSendAt       time.Time         `json:"last_send_at,omitzero"`
	LastSendSerial   uint64            `json:"last_send_serial,omitempty"`
}

// ServicePrincipal is transport evidence. Never reconstruct it from a body.
type ServicePrincipal struct {
	ID         string
	Generation uint64
}

// ServiceCredentialError explains missing, superseded or revoked authority.
func ServiceCredentialError() error {
	return errf("E_SERVICE_CREDENTIAL",
		"ask a board admin to revoke and re-mint this service credential; import the replacement",
		"service credential is unknown or revoked")
}

func serviceScopeError(hint string) error {
	return errf("E_SERVICE_SCOPE", hint, "service authority permits only an allow-listed plain notify")
}

// ServiceScopeError names the service's deliberately narrow authority.
func ServiceScopeError() error {
	return serviceScopeError("use this service credential only for send type notify to a minted recipient ID")
}

// ValidateServicePrincipal checks the issuance against current recorded state.
func (s *State) ValidateServicePrincipal(p ServicePrincipal) error {
	c, ok := s.ServiceSenders[p.ID]
	if !ok || c.Verifier == "" || c.Generation != p.Generation {
		return ServiceCredentialError()
	}
	return nil
}

func (s *State) admitServiceSender(op *Op) error {
	if op.ServicePrincipal != (ServicePrincipal{}) || op.Kind == OpServiceNotify {
		return s.admitServiceNotify(op)
	}
	if op.Kind != OpServiceAdd && op.Kind != OpServiceRevoke {
		return nil
	}
	if op.HostPrincipal != (HostPrincipal{}) {
		return HostScopeError()
	}
	if !op.ServiceAdmin {
		actor := s.AgentByToken(op.Token)
		if actor == nil || !actor.IsAdmin() {
			return ErrNotAdmin
		}
	}
	if op.Kind == OpServiceRevoke {
		if s.ServiceSenders[op.ServiceID].Verifier == "" {
			return ServiceCredentialError()
		}
		return nil
	}
	return s.admitServiceMint(op)
}

func (s *State) admitServiceMint(op *Op) error {
	c := op.ServiceSender
	if c == nil || !validEnrollmentID(c.ID) ||
		c.Name == "" || strings.TrimSpace(c.Name) != c.Name || len(c.Name) > s.Limits.MaxNameBytes ||
		c.Generation != 0 || !c.LastSendAt.IsZero() || c.LastSendSerial != 0 {
		return errf("E_SERVICE_ARGUMENT", "use service_senders action add with a name and recipient IDs",
			"invalid service issuance")
	}
	verifier, err := hex.DecodeString(c.Verifier)
	if err != nil || len(verifier) != 32 {
		return ServiceCredentialError()
	}
	if err := s.admitServiceRecipients(c); err != nil {
		return err
	}
	return s.admitDistinctService(c, op.ServiceID)
}

func (s *State) admitServiceRecipients(c *ServiceSender) error {
	if len(c.Recipients) == 0 || len(c.Recipients) > 32 {
		return errf("E_SERVICE_RECIPIENT", "mint with 1 to 32 distinct, existing local recipient IDs",
			"invalid service recipient list")
	}
	if len(c.RecipientCreated) != len(c.Recipients) {
		return errf("E_SERVICE_RECIPIENT", "mint through an admin to bind IDs to their current incarnations",
			"missing service recipient incarnations")
	}
	for i, id := range c.Recipients {
		created, pinned := c.RecipientCreated[id]
		if !s.Answerable(id) || i > 0 && c.Recipients[i-1] >= id || !pinned || s.Agents[id].CreatedSerial != created {
			return errf("E_SERVICE_RECIPIENT", "supply sorted distinct stable recipient IDs, not aliases or role names",
				"invalid service recipient %q", id)
		}
	}
	return nil
}

func (s *State) admitDistinctService(c *ServiceSender, remint string) error {
	prior, exists := s.ServiceSenders[c.ID]
	if remint != "" && (!exists || remint != c.ID) {
		return errf("E_SERVICE_REFERENCE", "remint must name an existing service; use action add for a new random identity",
			"unknown service to re-mint")
	}
	if exists && remint == "" {
		return errf("E_SERVICE_EXISTS", "revoke then remint the existing service by ID or name",
			"service identity already exists")
	}
	if exists && (prior.Verifier != "" || prior.Name != c.Name) || s.Agents[c.ID] != nil {
		return errf("E_SERVICE_EXISTS", "choose a fresh identity; revoke the old credential to change its allow-list",
			"service identity already exists")
	}
	for id, other := range s.ServiceSenders {
		if other.Name == c.Name && id != c.ID || constEq(other.Verifier, c.Verifier) {
			return errf("E_SERVICE_EXISTS", "revoke the active issuance before re-minting; use a fresh credential",
				"service issuance is not distinct")
		}
	}
	return nil
}

func (s *State) admitServiceNotify(op *Op) error {
	p := op.ServicePrincipal
	if err := s.ValidateServicePrincipal(p); err != nil {
		return err
	}
	if op.Kind != OpServiceNotify || op.ServiceID != p.ID || op.MsgType != MsgNotify {
		return serviceScopeError("send type notify using this service's own credential; no delegated token or sender")
	}
	grant := s.ServiceSenders[p.ID]
	if !grant.MayAlertHuman && (op.RequestPriority == "high" || op.RequestPriority == "urgent") {
		return serviceScopeError("use low/normal priority; ask an admin to revoke and re-mint " +
			"with may_alert_human to permit paging")
	}
	created, pinned := grant.RecipientCreated[op.To]
	if !slices.Contains(grant.Recipients, op.To) {
		return serviceScopeError("send to a minted stable ID; ask an admin to revoke and re-mint to change recipients")
	}
	if !s.Answerable(op.To) || !pinned || s.Agents[op.To].CreatedSerial != created {
		return errf("E_SERVICE_RECIPIENT_CHANGED",
			"the recipient's incarnation changed or is no longer available; "+
				"ask an admin to revoke and re-mint this service",
			"service recipient grant is stale")
	}
	if err := admitPlainServiceNotify(op, s.Limits); err != nil {
		return err
	}
	capacity := *op
	capacity.MailboxCapacity, capacity.MailboxUnreadOnly = true, true
	if !s.HasIdentifiedSend(p.ID, op.OpID) {
		if _, refused := s.capacityDisplacement(&capacity); refused {
			return ErrMailboxFull
		}
	}
	return nil
}

func admitPlainServiceNotify(op *Op, lim Limits) error {
	// Explicitly allow only plain-notify inputs. New Op fields fail closed
	// for services until intentionally added to this permitted shape.
	plain := Op{
		Kind: op.Kind, ServiceID: op.ServiceID, ServicePrincipal: op.ServicePrincipal,
		To: op.To, MsgType: op.MsgType, Body: op.Body, OpID: op.OpID,
		RequestPriority: op.RequestPriority,
	}
	if !reflect.DeepEqual(*op, plain) {
		return serviceScopeError("send a plain notify with recipient, body and optional priority/op_id only")
	}
	if strings.TrimSpace(op.Body) == "" || len(op.Body) > lim.MaxBodyBytes || len(op.OpID) > lim.MaxIDBytes {
		return errf("E_SERVICE_ARGUMENT", "supply a nonempty body and keep body/op_id within the published limits",
			"invalid service notification")
	}
	switch op.RequestPriority {
	case "", "low", "normal", "high", "urgent":
	default:
		return errf("E_SERVICE_ARGUMENT", "use low, normal, high or urgent for notify priority",
			"invalid service notification priority")
	}
	return nil
}

// These folds deliberately do not authenticate or re-run admission. New
// operation kinds make unsupported readers stop before misinterpreting them.
func (s *State) applyServiceSender(op *Op, now time.Time) (Result, []Event, error) {
	if s.ServiceSenders == nil {
		s.ServiceSenders = make(map[string]ServiceSender)
	}
	if op.Kind == OpServiceRevoke {
		c := s.ServiceSenders[op.ServiceID]
		c.Verifier = ""
		s.ServiceSenders[op.ServiceID] = c
		events := []Event{{Type: "service.revoked", Agent: op.ServiceID}}
		s.finish(&events, now)
		return Result{"ok": true, "revoked": true, "service_id": op.ServiceID}, events, nil
	}
	c := *op.ServiceSender
	prior := s.ServiceSenders[c.ID]
	c.LastSendAt, c.LastSendSerial = prior.LastSendAt, prior.LastSendSerial
	c.Recipients = slices.Clone(c.Recipients)
	if c.RecipientCreated != nil {
		c.RecipientCreated = make(map[string]uint64, len(op.ServiceSender.RecipientCreated))
		for id, serial := range op.ServiceSender.RecipientCreated {
			c.RecipientCreated[id] = serial
		}
	}
	c.Generation = s.Serial + 1
	s.ServiceSenders[c.ID] = c
	events := []Event{{Type: "service.added", Agent: c.ID}}
	s.finish(&events, now)
	return Result{"ok": true, "service_id": c.ID, "lifetime": "until_revoked"}, events, nil
}

func (s *State) applyServiceNotify(op *Op, now time.Time) (Result, []Event, error) {
	c := s.ServiceSenders[op.ServiceID]
	// Reuse normal notify storage and exact-request retry receipts, without
	// creating an agent row that could accrue sessions, mail or idle alerts.
	sender := &Agent{ID: c.ID, Name: c.Name, Kind: KindService}
	plain := *op
	plain.MailboxCapacity, plain.MailboxUnreadOnly = true, true
	result, events, err := s.applySend(sender, &plain, now)
	if err != nil || len(events) == 0 {
		return result, events, err
	}
	s.finish(&events, now)
	c.LastSendAt, c.LastSendSerial = now, s.Serial
	s.ServiceSenders[c.ID] = c
	return result, events, nil
}
