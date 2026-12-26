// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/subtle"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
)

type hostIssuance struct {
	lifetime context.Context
	cancel   context.CancelFunc
}

type hostRequest struct {
	principal core.HostPrincipal
	token     string
}

type hostRequestKey struct{}

func hostRequestFrom(ctx context.Context) hostRequest {
	req, _ := ctx.Value(hostRequestKey{}).(hostRequest)
	return req
}

// HostPrincipalFrom returns the transport-authenticated joined host, if any.
func HostPrincipalFrom(ctx context.Context) (core.HostPrincipal, bool) {
	p := hostRequestFrom(ctx).principal
	return p, p.HostID != ""
}

// WithHostAgentToken binds both writer queries and ops to the actual agent
// token parsed by the surface. The transport principal cannot replace it.
func WithHostAgentToken(ctx context.Context, token string) context.Context {
	req := hostRequestFrom(ctx)
	if req.principal.HostID == "" {
		return ctx
	}
	req.token = token
	return context.WithValue(ctx, hostRequestKey{}, req)
}

// ReportJoinedHostWakeResult serializes acceptance with revocation and also
// requires the pending wake's existing host check.
func (e *Engine) ReportJoinedHostWakeResult(ctx context.Context, wake WakeResult) bool {
	p, scoped := HostPrincipalFrom(ctx)
	if !scoped || p.HostID != wake.Host {
		return false
	}
	res, err := e.query(ctx, func() core.Result {
		defer e.drainJoinedAntigravity(p.HostID)
		if wake.QueueOpenResult != "" {
			return core.Result{"accepted": e.completeJoinedQueueOpen(wake, time.Now())}
		}
		if wake.ClaudeObservation != "" {
			return core.Result{"accepted": e.completeClaudeHostProbe(p, wake)}
		}
		if wake.Attestation != "" {
			return core.Result{"accepted": e.completeJoinedAntigravityCheck(p, wake)}
		}
		return core.Result{"accepted": e.reportHostWakeResult(wake, true)}
	})
	return err == nil && res["accepted"] == true
}

// AuthenticateHost opens an HTTP request scoped to the proved issuance.
// Revocation cancels all open contexts from that issuance, including streams.
func (e *Engine) AuthenticateHost(ctx context.Context, credential string) (context.Context, func(), error) {
	verifier, ok := hostauth.Verifier(credential)
	if !ok {
		return nil, nil, core.HostCredentialError()
	}
	result, err := e.query(ctx, func() core.Result {
		for _, c := range e.state.HostCredentials {
			if subtle.ConstantTimeCompare([]byte(c.Verifier), []byte(verifier)) != 1 || e.canonicalHost(c.HostID) == e.HostID() {
				continue
			}
			p := core.HostPrincipal{HostID: c.HostID, Generation: c.Generation}
			issuance, ok := e.hostIssuances[p]
			if !ok {
				if e.hostIssuances == nil {
					e.hostIssuances = make(map[core.HostPrincipal]hostIssuance)
				}
				lifetime, cancel := context.WithCancel(context.Background())
				issuance = hostIssuance{lifetime: lifetime, cancel: cancel}
				e.hostIssuances[p] = issuance
			}
			return core.Result{"principal": p, "lifetime": issuance.lifetime}
		}
		return core.Result{"error": core.HostCredentialError()}
	})
	if err != nil {
		return nil, nil, err
	}
	request, cancel := context.WithCancel(ctx)
	lifetime, _ := result["lifetime"].(context.Context)
	p, _ := result["principal"].(core.HostPrincipal)
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		stop()
		cancel()
		return nil, nil, core.HostCredentialError()
	}
	return context.WithValue(request, hostRequestKey{}, hostRequest{principal: p}), func() {
		stop()
		cancel()
	}, nil
}

// HostCredentialByHuman is used only behind the private admin gate. Minting
// happens off the writer; the raw credential never becomes an op or event.
func (e *Engine) HostCredentialByHuman(ctx context.Context, action, host, label string) (core.Result, error) {
	return e.hostCredential(ctx, action, host, label, "", true)
}

// HostCredentialByAgent checks current authority on the writer, never at mint time.
func (e *Engine) HostCredentialByAgent(ctx context.Context, token, action, host, label string) (core.Result, error) {
	if _, scoped := HostPrincipalFrom(ctx); scoped {
		return nil, core.HostScopeError()
	}
	return e.hostCredential(ctx, action, host, label, token, false)
}

func (e *Engine) hostCredential(
	ctx context.Context, action, host, label, token string, human bool,
) (core.Result, error) {
	if human {
		if err := e.AdmitLegacyHumanAuthority(core.HumanAuthorityHostCredential); err != nil {
			return nil, err
		}
	}
	var credential string
	var op *core.Op
	switch action {
	case "add":
		var verifier string
		var err error
		credential, verifier, err = hostauth.New()
		if err != nil {
			return nil, err
		}
		op = &core.Op{
			Kind: core.OpHostCredentialAdd, HostAdmin: human, Token: token,
			HostCredential: &core.HostCredential{HostID: host, Label: label, Verifier: verifier},
		}
	case "revoke":
		op = &core.Op{
			Kind: core.OpHostCredentialRevoke, HostAdmin: human, Token: token,
			HostCredential: &core.HostCredential{HostID: host},
		}
	case "list":
		return e.listHostCredentials(ctx, token, human)
	default:
		return nil, &core.Error{
			Code: "E_BAD_ARG", Msg: "unknown host credential action",
			Hint: "run dibs host add, list or revoke",
		}
	}
	return e.commitHostCredential(ctx, op, credential)
}

func (e *Engine) listHostCredentials(ctx context.Context, token string, human bool) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if !human {
			actor := e.state.AgentByToken(token)
			if err := e.admitHumanAuthorityActorLocked(actor, core.HumanAuthorityHostCredential); err != nil {
				return core.Result{"error": err}
			}
			if _, err := e.state.HostCredentialAdmin(token); err != nil {
				return core.Result{"error": err}
			}
		}
		ids := make([]string, 0, len(e.state.HostCredentials))
		for id := range e.state.HostCredentials {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		hosts := make([]core.Result, 0, len(ids))
		for _, id := range ids {
			c := e.state.HostCredentials[id]
			hosts = append(hosts, core.Result{"host_id": id, "label": c.Label, "revoked": c.Verifier == ""})
		}
		return core.Result{"hosts": hosts}
	})
}

func (e *Engine) commitHostCredential(ctx context.Context, op *core.Op, credential string) (core.Result, error) {
	host := op.HostCredential.HostID
	return e.query(ctx, func() core.Result {
		if err := e.admitHostCredentialMutationLocked(ctx, op); err != nil {
			return core.Result{"error": err}
		}
		active := e.state.HostCredentials[host]
		res, err := e.applyAndLedger(op, time.Now())
		if err != nil {
			return core.Result{"error": err}
		}
		if op.Kind == core.OpHostCredentialRevoke {
			p := core.HostPrincipal{HostID: host, Generation: active.Generation}
			if issuance, ok := e.hostIssuances[p]; ok {
				issuance.cancel()
				delete(e.hostIssuances, p)
			}
		} else {
			res["credential"] = credential
		}
		return res
	})
}

// Keep authentication, request binding and admission together, before the
// commit and issuance cancellation. All inputs here are already in memory.
func (e *Engine) admitHostCredentialMutationLocked(ctx context.Context, op *core.Op) error {
	if err := e.admitHumanAuthorityOpLocked(op); err != nil {
		return err
	}
	if !op.HostAdmin {
		actor, err := e.state.HostCredentialAdmin(op.Token)
		if err != nil {
			return err
		}
		op.AgentID = actor.ID
	}
	if p, ok := HostPrincipalFrom(ctx); ok {
		op.HostPrincipal = p
	}
	if op.Kind == core.OpHostCredentialAdd && e.canonicalHost(op.HostCredential.HostID) == e.HostID() {
		return &core.Error{
			Code: "E_HOST_ID", Msg: "the hub cannot be enrolled as a joined host",
			Hint: "use the HostID printed by the joining machine",
		}
	}
	return e.state.Admit(op)
}
