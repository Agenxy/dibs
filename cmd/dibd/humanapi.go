// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humankey"
	"github.com/agenxy/dibs/internal/notify"
)

// The human relay's door: the person's own Mac, on a board that runs
// somewhere else. docs/NETWORK.md §8 is the argument; this is the wire.
//
//	POST /api/human/host-enroll Host credential, {public_key}         → {key, node}
//	POST /api/human/enroll     X-Dibs-Admin, {public_key, label}        → {key}
//	POST /api/human/challenge  {key}                                    → {nonce, node}
//	POST /api/human/session    {key, nonce, signature}                  → {session, expires}
//	GET  /api/human/stream     Bearer session                           → SSE of notices
//	POST /api/human/answer     Bearer session, {serial, disposition, body, nonce?, signature?}
//
// Joined hosts automatically enroll separate machine keys through host-enroll
// under their verified HTTPS host issuance. All subsequent host requests still
// require that issuance, and nonces/sessions bind its generation. This proves
// the enrolled machine, NOT biometric presence. No coordination secret alone
// admits it. Legacy manual enrollment and its biometric keys stay separate.
//
// The gate lets /api/human/ through to these handlers (humanPath), which do
// their own authentication: the only routes besides /livez that it does.

// humanPrefix is the path every relay route lives under.
const humanPrefix = "/api/human/"

// humanPath reports whether a request is for the relay's routes, cleaned
// first like every other path the gate decides on.
func humanPath(p string) bool {
	return strings.HasPrefix(path.Clean("/"+p)+"/", humanPrefix)
}

type humanAPI struct {
	eng      *engine.Engine
	gate     *authGate
	keys     *humankey.Store
	hostKeys *humankey.Store
	ledger   *humankey.Ledger
	now      func() time.Time
}

// One route table supplies both listeners and the joined-host admission gate.
// Local enrollment is deliberately outside it.
var joinedHumanRoutes = map[string]func(*humanAPI, http.ResponseWriter, *http.Request){
	"POST /api/human/host-enroll": (*humanAPI).enrollHost,
	"POST /api/human/challenge":   (*humanAPI).challenge,
	"POST /api/human/session":     (*humanAPI).session,
	"GET /api/human/stream":       (*humanAPI).stream,
	"POST /api/human/answer":      (*humanAPI).answer,
	"POST /api/human/delivery":    (*humanAPI).delivery,
}

func registerHumanAPI(mux *http.ServeMux, eng *engine.Engine, gate *authGate, dir string) *humanAPI {
	h := &humanAPI{
		eng: eng, gate: gate, keys: humankey.NewStore(dir),
		hostKeys: humankey.NewHostStore(dir),
		ledger:   humankey.NewLedger(), now: time.Now,
	}
	mux.HandleFunc("POST /api/human/enroll", h.enroll)
	h.registerJoinedRoutes(mux)
	return h
}

func (h *humanAPI) registerJoinedRoutes(mux *http.ServeMux) {
	for pattern, serve := range joinedHumanRoutes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serve(h, w, r) })
	}
}

// A receipt proves only what the relay reports about its own OS. It grants
// nothing, answers no mail and shares the existing authenticated relay session.
func (h *humanAPI) delivery(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthoritySession) {
		return
	}
	key, ok := h.sessionKey(r)
	if !ok {
		humanRefuse(w, http.StatusUnauthorized, "no relay session",
			"reattach the joined host bridge, or open the legacy relay's signed session")
		return
	}
	var req struct {
		Serial                     uint64          `json:"serial"`
		State                      string          `json:"state"`
		Error                      string          `json:"error"`
		Settings                   json.RawMessage `json:"settings"`
		InterruptionLevel          json.RawMessage `json:"interruption_level"`
		RequestedInterruptionLevel string          `json:"requested_interruption_level"`
		EffectiveInterruptionLevel string          `json:"effective_interruption_level"`
		InterruptionReason         string          `json:"interruption_reason"`
		ReplyField                 *bool           `json:"reply_field_available"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	var legacyLevel string
	_ = json.Unmarshal(req.InterruptionLevel, &legacyLevel)
	data := notify.ReceiptData{
		State: req.State, Settings: notify.DecodeSettings(req.Settings),
		InterruptionLevel: legacyLevel, RequestedInterruptionLevel: req.RequestedInterruptionLevel,
		EffectiveInterruptionLevel: req.EffectiveInterruptionLevel, InterruptionReason: req.InterruptionReason,
		ReplyField: req.ReplyField,
	}
	if err := h.eng.ReportHumanReceipt(r.Context(), req.Serial, key, data, req.Error); err != nil {
		humanRefuse(w, http.StatusBadRequest, err.Error(), "report posted, dismissed or failed for retained human mail")
		return
	}
	humanJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func humanJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func humanRefuse(w http.ResponseWriter, status int, why, hint string) {
	humanJSON(w, status, map[string]string{"error": why, "hint": hint})
}

// Existing relay credentials and host enrollment are legacy evidence, never
// independent helper/seat proof. Admit in the HTTP goroutine before decoding,
// password/key-file I/O or nonce/session changes. Production remains OFF.
func (h *humanAPI) admitAuthority(w http.ResponseWriter, action core.HumanAuthorityAction) bool {
	return admitLegacyHumanAuthority(w, h.eng, action)
}

// Share the adapter's refusal encoding without moving credential, kernel or
// code-identity verification onto the writer. Existing doors still present
// legacy evidence; none enrolls an independent helper/seat by reaching here.
func admitLegacyHumanAuthority(w http.ResponseWriter, eng *engine.Engine, action core.HumanAuthorityAction) bool {
	return humanAuthorityResult(w, eng.AdmitLegacyHumanAuthority(action))
}

func humanAuthorityResult(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	var domain *core.Error
	if errors.As(err, &domain) {
		publicError(w, http.StatusForbidden, domain.Code, domain.Msg, domain.Hint)
	} else {
		publicError(w, http.StatusInternalServerError, "E_HUMAN_AUTHORITY", "human authority admission failed",
			"report this admission failure to the board administrator; no relay action was admitted")
	}
	return false
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBodyLimit(w, r, v, 1<<16)
}

func decodeBodyLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v); err != nil {
		humanRefuse(w, http.StatusBadRequest, "the body did not parse: "+err.Error(),
			"send JSON, as `dibs human-relay` does")
		return false
	}
	return true
}

func (h *humanAPI) enroll(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthorityOldPasswordEnrollment) {
		return
	}
	if status, why, wait := h.gate.checkAdmin(r.Header.Get("X-Dibs-Admin")); status != 0 {
		if wait > 0 {
			w.Header().Set("Retry-After", strconvItoa(int(wait.Seconds())+1))
		}
		humanRefuse(w, status, why, "enrolling a relay takes this board's admin password")
		return
	}
	var req struct {
		PublicKey string `json:"public_key"`
		Label     string `json:"label"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	k, err := h.keys.Add(req.PublicKey, strings.TrimSpace(req.Label), h.now())
	if err != nil {
		humanRefuse(w, http.StatusBadRequest, err.Error(),
			"the key must come from `dibs human-relay enroll`, which makes it in this Mac's Secure Enclave")
		return
	}
	slog.Info("a human relay was enrolled", "key", k.ID, "label", k.Label)
	humanJSON(w, http.StatusOK, map[string]any{"key": k.ID, "node": h.eng.NodeID()})
}

// enrollHost trusts only the already-enrolled HTTPS host, never the local
// coordination secret, an agent token, or a host name supplied in JSON.
func (h *humanAPI) enrollHost(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthorityOldHostEnrollment) {
		return
	}
	p, ok := engine.HostPrincipalFrom(r.Context())
	if !ok || r.Context().Err() != nil {
		humanRefuse(w, http.StatusUnauthorized, "no joined host issuance",
			"connect through the joined HTTPS host-bridge profile")
		return
	}
	var req struct {
		PublicKey string `json:"public_key"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	k, err := h.hostKeys.AddHost(req.PublicKey, p.HostID, p.Generation, h.now())
	if err != nil {
		humanRefuse(w, http.StatusBadRequest, err.Error(), "let host-bridge create its separate device key")
		return
	}
	humanJSON(w, http.StatusOK, map[string]any{"key": k.ID, "node": h.eng.NodeID()})
}

// relayKey prevents a host-bound key from being used without that exact
// authenticated issuance, and prevents a joined host from borrowing a legacy
// relay's authority. Revocation cancels these HTTP contexts at the gate.
func (h *humanAPI) relayKey(r *http.Request, id string) (humankey.Key, error) {
	p, joined := engine.HostPrincipalFrom(r.Context())
	store := h.keys
	if joined {
		store = h.hostKeys
	}
	k, err := store.Find(id)
	if err != nil {
		return k, err
	}
	if r.Context().Err() != nil || (k.Kind == humankey.KindHost &&
		(!joined || p.HostID != k.HostID || p.Generation != k.HostGeneration)) ||
		(joined && k.Kind != humankey.KindHost) {
		return humankey.Key{}, errors.New("relay key does not belong to this host issuance")
	}
	return k, nil
}

func (h *humanAPI) challenge(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthoritySession) {
		return
	}
	var req struct {
		Key string `json:"key"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	// Only for an enrolled key, so a stranger cannot fill the nonce table.
	k, err := h.relayKey(r, req.Key)
	if err != nil {
		humanRefuse(w, http.StatusUnauthorized, "this board has no enrolled key "+req.Key,
			"reattach the joined host bridge; legacy clients may run dibs human-relay enroll against this board")
		return
	}
	n, err := h.ledger.Challenge(k.Authority(), h.now())
	if err != nil {
		humanRefuse(w, http.StatusServiceUnavailable, err.Error(), "try again shortly")
		return
	}
	humanJSON(w, http.StatusOK, map[string]any{"nonce": n, "node": h.eng.NodeID()})
}

// signed checks one signature from an enrolled key over msg, spending the
// nonce it covers. The nonce is spent whether or not the signature verifies,
// so a wrong guess cannot be retried against it.
func (h *humanAPI) signed(r *http.Request, keyID, nonce, sig string, msg []byte) error {
	k, err := h.relayKey(r, keyID)
	if err != nil {
		return err
	}
	if !h.ledger.Redeem(k.Authority(), nonce, h.now()) {
		return errors.New("that challenge was not issued to this key, was already used, or expired")
	}
	return humankey.Verify(k, msg, sig)
}

func (h *humanAPI) session(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthoritySession) {
		return
	}
	var req struct {
		Key       string `json:"key"`
		Nonce     string `json:"nonce"`
		Signature string `json:"signature"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.signed(r, req.Key, req.Nonce, req.Signature,
		humankey.SessionMessage(h.eng.NodeID(), req.Nonce)); err != nil {
		humanRefuse(w, http.StatusUnauthorized, err.Error(), "ask for a fresh challenge and sign it")
		return
	}
	k, err := h.relayKey(r, req.Key)
	if err != nil {
		humanRefuse(w, http.StatusUnauthorized, err.Error(), "reattach the host bridge")
		return
	}
	t, err := h.ledger.Open(k.Authority(), h.now())
	if err != nil {
		humanRefuse(w, http.StatusServiceUnavailable, err.Error(), "try again shortly")
		return
	}
	humanJSON(w, http.StatusOK, map[string]any{
		"session": t, "expires": h.now().Add(humankey.SessionTTL).UTC(),
	})
}

// sessionKey is the enrolled key behind a request's session, if it still
// stands: valid, and its key not revoked since.
func (h *humanAPI) sessionKey(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	authority, ok := h.ledger.Session(token, h.now())
	if !ok {
		return "", false
	}
	key, _, _ := strings.Cut(authority, "/")
	k, err := h.relayKey(r, key)
	if err != nil || k.Authority() != authority {
		h.revokeMissingLegacySession(r, authority, err)
		return "", false
	}
	return key, true
}

func (h *humanAPI) revokeMissingLegacySession(r *http.Request, authority string, err error) {
	_, joined := engine.HostPrincipalFrom(r.Context())
	if !joined && !strings.Contains(authority, "/") && errors.Is(err, humankey.ErrUnknownKey) {
		h.ledger.Revoke(authority)
	}
}

// heartbeat keeps a quiet stream from being closed by whatever sits between
// the relay and the board, and is when a revoked key is noticed.
var heartbeat = 25 * time.Second

func (h *humanAPI) stream(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthoritySession) {
		return
	}
	if _, ok := h.sessionKey(r); !ok {
		humanRefuse(w, http.StatusUnauthorized, "no relay session",
			"open one: POST /api/human/challenge, sign it, POST /api/human/session")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		humanRefuse(w, http.StatusInternalServerError, "this connection cannot stream", "")
		return
	}
	// Attach BEFORE reading what is pending, so nothing that arrives between
	// the two is lost. A notice can then arrive twice, which a relay drops.
	feed, detach, err := h.eng.AttachHumanRelay()
	if !humanAuthorityResult(w, err) {
		return
	}
	defer detach()
	pending, err := h.initialHumanNotices(r.Context())
	if err != nil {
		humanRefuse(w, http.StatusServiceUnavailable, err.Error(), "try again shortly")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	send := func(n engine.HumanNotice) bool {
		b, _ := json.Marshal(n)
		_, err := fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
		return err == nil
	}
	for _, n := range pending {
		if !send(n) {
			return
		}
	}
	_, _ = fmt.Fprint(w, ": attached\n\n")
	flusher.Flush()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case n, open := <-feed:
			if !open || !send(n) {
				return
			}
		case <-tick.C:
			if !humanRelayHeartbeat(h, w, r) {
				return
			}
			flusher.Flush()
		}
	}
}

// A heartbeat retains the existing legacy-session revocation check. It does
// not re-admit protection: activation must end streams attached beforehand.
func humanRelayHeartbeat(h *humanAPI, w http.ResponseWriter, r *http.Request) bool {
	if _, ok := h.sessionKey(r); !ok {
		return false // revoked or expired: the relay re-authenticates
	}
	_, err := fmt.Fprint(w, ": heartbeat\n\n")
	return err == nil
}

func (h *humanAPI) initialHumanNotices(ctx context.Context) ([]engine.HumanNotice, error) {
	pending, err := h.eng.PendingForHuman(ctx)
	if err != nil {
		return nil, err
	}
	cleanup, err := h.eng.HumanCleanupForRelay(ctx)
	if cleanup != nil {
		pending = append(pending, engine.HumanNotice{Cleanup: cleanup})
	}
	return pending, err
}

func (h *humanAPI) answer(w http.ResponseWriter, r *http.Request) {
	if !h.admitAuthority(w, core.HumanAuthorityAnswer) {
		return
	}
	key, ok := h.sessionKey(r)
	if !ok {
		humanRefuse(w, http.StatusUnauthorized, "no relay session",
			"open one: POST /api/human/challenge, sign it, POST /api/human/session")
		return
	}
	var req struct {
		Serial      uint64 `json:"serial"`
		Disposition string `json:"disposition"`
		Body        string `json:"body"`
		Nonce       string `json:"nonce"`
		Signature   string `json:"signature"`
	}
	// A 32 KiB reply may expand sixfold under JSON escaping; the core
	// still enforces its decoded body limit. Other endpoints keep 64 KiB.
	if !decodeBodyLimit(w, r, &req, 1<<18) {
		return
	}
	n, open, err := h.eng.HumanNoticeFor(r.Context(), req.Serial)
	if err != nil {
		humanRefuse(w, http.StatusNotFound, err.Error(), "a relay answers only mail addressed to the human")
		return
	}
	if !open {
		humanRefuse(w, http.StatusConflict, "already answered",
			"somebody answered it first, on the board or on another relay")
		return
	}
	// A grant needs a fresh device signature on THIS answer, not merely the
	// session. The automatic host signer is not biometric presence; its private
	// profile plus host issuance is the explicitly trusted device boundary.
	if n.Privileged() && req.Disposition == "approve" {
		if req.Nonce == "" || req.Signature == "" {
			humanRefuse(w, http.StatusUnauthorized, "approving this grants something and needs a fresh signature",
				"ask for a challenge and sign dibs-human-answer/v1 for this serial and disposition")
			return
		}
		if err := h.signed(r, key, req.Nonce, req.Signature,
			humankey.AnswerMessage(h.eng.NodeID(), req.Serial, req.Disposition, req.Nonce)); err != nil {
			humanRefuse(w, http.StatusUnauthorized, err.Error(), "ask for a fresh challenge and sign it")
			return
		}
	}
	if err := h.eng.AnswerAsHuman(r.Context(), req.Serial, req.Disposition, req.Body); err != nil {
		humanRefuse(w, http.StatusBadRequest, err.Error(), "")
		return
	}
	slog.Info("the human answered from a relay", "msg", req.Serial, "disposition", req.Disposition, "key", key)
	humanJSON(w, http.StatusOK, map[string]any{"ok": true})
}
