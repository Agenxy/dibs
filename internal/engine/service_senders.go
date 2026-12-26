// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/subtle"
	"slices"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/serviceauth"
)

type serviceRequestKey struct{}

// ServicePrincipalFrom returns only transport-authenticated service evidence.
func ServicePrincipalFrom(ctx context.Context) (core.ServicePrincipal, bool) {
	p, _ := ctx.Value(serviceRequestKey{}).(core.ServicePrincipal)
	return p, p.ID != ""
}

// AuthenticateService establishes only service authority. There is no session,
// agent token, seven-day invitation, read authority or cached mutable grant.
func (e *Engine) AuthenticateService(ctx context.Context, credential string) (context.Context, error) {
	if _, ok := ServicePrincipalFrom(ctx); ok {
		return nil, core.ServiceScopeError()
	}
	if _, ok := HostPrincipalFrom(ctx); ok {
		return nil, core.ServiceScopeError()
	}
	if _, ok := InvitationFrom(ctx); ok {
		return nil, core.ServiceScopeError()
	}
	verifier, valid := serviceauth.Verifier(credential)
	if !valid {
		return nil, core.ServiceCredentialError()
	}
	res, err := e.query(ctx, func() core.Result {
		for _, c := range e.state.ServiceSenders {
			if c.Verifier != "" && subtle.ConstantTimeCompare([]byte(c.Verifier), []byte(verifier)) == 1 {
				return core.Result{"principal": core.ServicePrincipal{ID: c.ID, Generation: c.Generation}}
			}
		}
		return core.Result{"error": core.ServiceCredentialError()}
	})
	if err != nil {
		return nil, err
	}
	p, _ := res["principal"].(core.ServicePrincipal)
	return context.WithValue(ctx, serviceRequestKey{}, p), nil
}

// ServiceNotify submits a plain notify through the single-writer service gate.
func (e *Engine) ServiceNotify(ctx context.Context, to, body, priority, opID string) (core.Result, error) {
	p, ok := ServicePrincipalFrom(ctx)
	if !ok {
		return nil, core.ServiceCredentialError()
	}
	return e.Do(ctx, &core.Op{
		Kind: core.OpServiceNotify, ServiceID: p.ID, To: to,
		MsgType: core.MsgNotify, Body: body, RequestPriority: priority, OpID: opID,
	})
}

func (e *Engine) execServiceNotify(
	op *core.Op, now time.Time, receipt chan core.Result, attempt *SendAttempt,
) (core.Result, error) {
	if err := e.state.Admit(op); err != nil {
		return nil, err
	}
	if !e.allow(op.ServiceID, now) {
		return nil, core.ErrRateLimited
	}
	op.AgentID = op.ServiceID // authenticated author for ledger/history; never ingress authority
	res, err := e.applyAndLedgerWithReceipt(op, now, receipt, attempt)
	if err == nil && op.To == e.humanIdentityLocked() {
		e.dispatchHuman(res)
	}
	return res, err
}

// ServiceSendersByHuman is only for the existing private administrative gate.
func (e *Engine) ServiceSendersByHuman(
	ctx context.Context, action, id, name string, recipients []string, mayAlertHuman bool,
) (core.Result, error) {
	return e.serviceSenders(ctx, "", action, id, name, recipients, mayAlertHuman, true)
}

// ServiceSendersByAgent rechecks management authority on the writer.
func (e *Engine) ServiceSendersByAgent(
	ctx context.Context, token, action, id, name string, recipients []string, mayAlertHuman bool,
) (core.Result, error) {
	return e.serviceSenders(ctx, token, action, id, name, recipients, mayAlertHuman, false)
}

func (e *Engine) serviceSenders(
	ctx context.Context, token, action, id, name string, recipients []string, mayAlertHuman, human bool,
) (core.Result, error) {
	if human {
		if err := e.AdmitLegacyHumanAuthority(core.HumanAuthorityAdministration); err != nil {
			return nil, err
		}
	}
	if _, ok := HostPrincipalFrom(ctx); ok {
		return nil, core.HostScopeError()
	}
	if _, ok := InvitationFrom(ctx); ok {
		return nil, core.ServiceScopeError()
	}
	op := &core.Op{Token: token, ServiceAdmin: human, ServiceID: id}
	var credential string
	if action == "add" || action == "remint" {
		var err error
		op.ServiceSender, credential, err = newServiceIssuance(name, recipients, mayAlertHuman)
		if err != nil {
			return nil, err
		}
	}
	return e.query(ctx, func() core.Result {
		res, err := e.manageServiceSendersLocked(op, action, credential)
		if err != nil {
			return core.Result{"error": err}
		}
		return res
	})
}

func newServiceIssuance(name string, recipients []string, mayAlertHuman bool) (*core.ServiceSender, string, error) {
	credential, verifier, err := serviceauth.New()
	if err != nil {
		return nil, "", err
	}
	identity, err := newSecret()
	if err != nil {
		return nil, "", err
	}
	id := "service-" + identity[:32]
	recipients = slices.Clone(recipients)
	sort.Strings(recipients)
	return &core.ServiceSender{
		ID: id, Name: name, Recipients: recipients, Verifier: verifier,
		MayAlertHuman: mayAlertHuman,
	}, credential, nil
}

func (e *Engine) manageServiceSendersLocked(op *core.Op, action, credential string) (core.Result, error) {
	if err := e.admitHumanAuthorityOpLocked(op); err != nil {
		return nil, err
	}
	op.AgentID = core.HumanActor
	if !op.ServiceAdmin {
		actor := e.state.AgentByToken(op.Token)
		if actor == nil || !actor.IsAdmin() {
			return nil, core.ErrNotAdmin
		}
		op.AgentID = actor.ID
	}
	if action == "list" {
		return core.Result{"services": e.state.ServiceSenderRows()}, nil
	}
	if err := e.prepareServiceManagement(op, action); err != nil {
		return nil, err
	}
	if err := e.state.AdmitServiceAliases(op, e.nameAliases); err != nil {
		return nil, err
	}
	if err := e.state.Admit(op); err != nil {
		return nil, err
	}
	res, err := e.applyAndLedger(op, time.Now())
	if err != nil {
		return nil, err
	}
	if action == "add" || action == "remint" {
		res["credential"] = credential
	}
	return res, nil
}

func (e *Engine) prepareServiceManagement(op *core.Op, action string) error {
	switch action {
	case "add":
		if op.ServiceID != "" {
			return serviceReferenceError()
		}
		op.Kind = core.OpServiceAdd
		e.pinServiceRecipients(op.ServiceSender)
	case "remint":
		if op.ServiceSender.Name != "" {
			return serviceReferenceError()
		}
		prior, ok := e.serviceByReference(op.ServiceID)
		if !ok {
			return serviceReferenceError()
		}
		op.ServiceID = prior.ID
		op.ServiceSender.ID, op.ServiceSender.Name = prior.ID, prior.Name
		op.Kind = core.OpServiceAdd
		e.pinServiceRecipients(op.ServiceSender)
	case "revoke":
		prior, ok := e.serviceByReference(op.ServiceID)
		if !ok {
			return serviceReferenceError()
		}
		op.ServiceID = prior.ID
		op.Kind = core.OpServiceRevoke
	default:
		return &core.Error{
			Code: "E_BAD_ARG", Msg: "unknown service action",
			Hint: "use service_senders action add, remint, list or revoke",
		}
	}
	return nil
}

func serviceReferenceError() error {
	return &core.Error{
		Code: "E_SERVICE_REFERENCE", Msg: "invalid service identity reference",
		Hint: "add takes only a name and recipients; remint/revoke must name an existing service ID or name",
	}
}

func (e *Engine) serviceByReference(ref string) (core.ServiceSender, bool) {
	if service, ok := e.state.ServiceSenders[ref]; ok {
		return service, true
	}
	var found core.ServiceSender
	for _, service := range e.state.ServiceSenders {
		if service.Name == ref {
			if found.ID != "" {
				return core.ServiceSender{}, false
			}
			found = service
		}
	}
	return found, found.ID != ""
}

func (e *Engine) pinServiceRecipients(c *core.ServiceSender) {
	c.RecipientCreated = make(map[string]uint64, len(c.Recipients))
	for _, id := range c.Recipients {
		if a := e.state.Agents[id]; a != nil {
			c.RecipientCreated[id] = a.CreatedSerial
		}
	}
}

// Service authority never enters closures, invitation handling, address
// resolution or human preparation. Revocation after HTTP auth wins here.
func (e *Engine) serveServiceRequest(req request) bool {
	if req.service == (core.ServicePrincipal{}) {
		if req.op != nil && (req.op.ServicePrincipal != (core.ServicePrincipal{}) ||
			req.op.Kind == core.OpServiceNotify || req.op.Kind == core.OpServiceAdd || req.op.Kind == core.OpServiceRevoke) {
			req.reply <- reply{nil, core.ServiceScopeError()}
			return true
		}
		return false
	}
	if req.fn != nil || req.invite != nil || req.host.principal != (core.HostPrincipal{}) || req.op == nil ||
		req.op.Kind != core.OpServiceNotify || req.op.ServicePrincipal != (core.ServicePrincipal{}) {
		req.reply <- reply{nil, core.ServiceScopeError()}
		return true
	}
	if err := e.state.ValidateServicePrincipal(req.service); err != nil {
		req.reply <- reply{nil, err}
		return true
	}
	req.op.ServicePrincipal = req.service
	res, err := e.execServiceNotify(req.op, time.Now(), req.receipt, req.attempt)
	req.reply <- reply{res, err}
	return true
}
