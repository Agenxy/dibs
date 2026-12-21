// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/humankey"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/paths"
)

// `dibs human-relay`: the person's own Mac, attached to a board that runs
// somewhere else. Mail to the person shows up HERE, as the same banners,
// alerts and questions a board raises on its own screen, and the answers go
// back signed by a key in this Mac's Secure Enclave. docs/NETWORK.md §8.
//
// It never holds the board's secret and never needs it: every agent holds
// that, so it proves nothing about a person.

const (
	relayKeyFile   = "human-relay.key"
	relayStateFile = "human-relay.json"
	keyHelperName  = "dibs-presence" // its --key commands hold the Secure Enclave key
)

// relayState is what enrolment leaves behind for the relay to run with.
type relayState struct {
	Key   string `json:"key"`
	Node  string `json:"node"`
	Board string `json:"board"`
}

// signer is the Secure Enclave key, behind an interface so a test can use a
// software key and no finger.
type signer interface {
	Create() (publicKey string, err error)
	Sign(msg []byte, reason string) (signature string, err error)
}

// enclaveKey drives `dibs-presence --key`, which sits beside this binary.
type enclaveKey struct{ helper, file string }

func newEnclaveKey(dir string) (*enclaveKey, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, rerr := filepath.EvalSymlinks(self); rerr == nil {
		self = resolved
	}
	helper := filepath.Join(filepath.Dir(self), keyHelperName)
	if _, err := os.Stat(helper); err != nil {
		return nil, fmt.Errorf("%s is not installed beside %s: the human relay needs it, and it "+
			"is built on macOS only, because the Secure Enclave is", keyHelperName, self)
	}
	return &enclaveKey{helper: helper, file: filepath.Join(dir, relayKeyFile)}, nil
}

func (k *enclaveKey) run(stdin []byte, args ...string) (string, error) {
	// #nosec G204 -- no shell; the helper path is beside this binary and the
	// arguments are this program's own.
	cmd := exec.Command(k.helper, append([]string{"--key"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		why := strings.TrimSpace(errb.String())
		if ee.ExitCode() == 1 {
			return "", fmt.Errorf("%w: %s", errNotSigned, why)
		}
		return "", fmt.Errorf("%s --key %s: %s", keyHelperName, args[0], why)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// The legacy enclave uses errNotSigned when the person declines or is absent:
// that relay never retries without them. Silent host keys are bridge-owned.
var errNotSigned = errors.New("not signed")

func (k *enclaveKey) Create() (string, error) { return k.run(nil, "create", k.file) }

func (k *enclaveKey) Sign(msg []byte, reason string) (string, error) {
	return k.run(msg, "sign", k.file, reason)
}

func humanRelay(args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Println("usage: dibs human-relay [enroll [--label NAME]]")
		fmt.Println()
		fmt.Println("  Legacy compatibility only. Joined hosts receive human mail automatically")
		fmt.Println("  through host-bridge; no separate relay, password or Touch ID is needed.")
		fmt.Println()
		fmt.Println("  Shows mail addressed to you on THIS Mac, from a board that runs")
		fmt.Println("  somewhere else, and sends your answers back signed by a key in this")
		fmt.Println("  Mac's Secure Enclave. Set DIBS_ADDR (and DIBS_DIR for its trust) as")
		fmt.Println("  `dibs mcp-config --board` printed.")
		fmt.Println()
		fmt.Println("  enroll   makes the key and registers it with the board, which asks for")
		fmt.Println("           the board's admin password once. Run it before the relay.")
		return nil
	}
	dir := paths.DataDir()
	key, err := newEnclaveKey(dir)
	if err != nil {
		return err
	}
	origin := boardOrigin()
	if len(args) > 0 && args[0] == "enroll" {
		label := hostID()
		if len(args) > 2 && args[1] == "--label" {
			label = args[2]
		}
		pw, err := readPassword("Admin password for the board at " + origin + ": ")
		if err != nil {
			return err
		}
		st, err := enrollRelay(daemonClient(30*time.Second), origin, key, pw, label)
		if err != nil {
			return err
		}
		if err := writeRelayState(dir, st); err != nil {
			return err
		}
		fmt.Printf("enrolled key %s with %s. Now run: dibs human-relay\n", st.Key, origin)
		return nil
	}
	if len(args) > 0 {
		return fmt.Errorf("`dibs human-relay` takes enroll or nothing, and %q is not either", args[0])
	}
	st, err := readRelayState(dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	r := newRelay(origin, st, key, humanask.Ask)
	slog.Info("human relay starting", "board", origin, "key", st.Key)
	return r.follow(ctx)
}

func writeRelayState(dir string, st relayState) error {
	b, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(filepath.Join(dir, relayStateFile), b, 0o600)
}

func readRelayState(dir string) (relayState, error) {
	var st relayState
	b, err := os.ReadFile(filepath.Join(dir, relayStateFile)) // #nosec G304 -- this data directory's own file
	if err != nil {
		return st, fmt.Errorf("this Mac is not enrolled with a board: run `dibs human-relay enroll` first (%w)", err)
	}
	if err := json.Unmarshal(b, &st); err != nil || st.Key == "" {
		return st, fmt.Errorf("%s does not parse: run `dibs human-relay enroll` again", relayStateFile)
	}
	return st, nil
}

// postJSON sends v and decodes the answer into out, turning a refusal into an
// error that carries the board's own sentence and hint.
func postJSON(c *http.Client, url string, hdr map[string]string, v, out any) (int, error) {
	return postJSONContext(context.Background(), c, url, hdr, v, out)
}

type relayHTTPError struct {
	status int
	why    string
	hint   string
}

func (e *relayHTTPError) Error() string {
	if e.hint != "" {
		return fmt.Sprintf("the board answered HTTP %d: %s (%s)", e.status, e.why, e.hint)
	}
	return fmt.Sprintf("the board answered HTTP %d: %s", e.status, e.why)
}

var errRelayReplyIncomplete = errors.New("the relay response did not arrive intact")

func postJSONContext(ctx context.Context, c *http.Client, url string, hdr map[string]string, v, out any) (int, error) {
	body, _ := json.Marshal(v)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, val := range hdr {
		req.Header.Set(k, val)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		var refusal struct{ Error, Hint string }
		_ = json.Unmarshal(raw, &refusal)
		msg := refusal.Error
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return resp.StatusCode, &relayHTTPError{status: resp.StatusCode, why: msg, hint: refusal.Hint}
	}
	if readErr != nil {
		return resp.StatusCode, fmt.Errorf("%w: %w", errRelayReplyIncomplete, readErr)
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

func enrollRelay(c *http.Client, origin string, key signer, password, label string) (relayState, error) {
	pub, err := key.Create()
	if err != nil {
		return relayState{}, err
	}
	var out struct{ Key, Node string }
	if _, err := postJSON(c, origin+"/api/human/enroll", map[string]string{"X-Dibs-Admin": password},
		map[string]string{"public_key": pub, "label": label}, &out); err != nil {
		return relayState{}, err
	}
	return relayState{Key: out.Key, Node: out.Node, Board: origin}, nil
}

type relay struct {
	ctx          context.Context
	coordination string // marker; guardedTransport rereads the current host credential on each call
	origin       string
	st           relayState
	key          signer
	ask          func(humanask.Message) (humanask.Answer, error)
	client       *http.Client
	stream       *http.Client

	mu      sync.Mutex
	session string
	opening chan struct{}
	busy    map[uint64]bool // being shown or waiting for the board to take its answer
	settled []uint64        // recent terminal answers can still be in a stream snapshot
	retry   time.Duration
}

func newRelay(origin string, st relayState, key signer, ask func(humanask.Message) (humanask.Answer, error)) *relay {
	return &relay{
		ctx:    context.Background(),
		origin: origin, st: st, key: key, ask: ask,
		client: daemonClient(30 * time.Second), stream: daemonClient(0),
		busy: map[uint64]bool{}, opening: make(chan struct{}, 1), retry: 5 * time.Second,
	}
}

// challenge verifies the enrolled board and, when requested, signs its nonce.
func (r *relay) challenge(
	ctx context.Context, msgFor func(node, nonce string) []byte, reason string,
) (nonce, sig string, err error) {
	var ch struct{ Nonce, Node string }
	if status, err := postJSONContext(ctx, r.client, r.origin+"/api/human/challenge", r.bearer(),
		map[string]string{"key": r.st.Key}, &ch); err != nil {
		return "", "", r.openingError(status, err)
	}
	// The node the board names must be the one this Mac enrolled with: a
	// different board behind the same address is not the one this key trusts.
	if r.st.Node != "" && ch.Node != r.st.Node {
		return "", "", fmt.Errorf("the board at %s is node %s, but this Mac enrolled with node %s",
			r.origin, ch.Node, r.st.Node)
	}
	if msgFor == nil {
		return ch.Nonce, "", nil // only confirm the enrolled board before resending an unsigned answer
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	sig, err = r.key.Sign(msgFor(ch.Node, ch.Nonce), reason)
	return ch.Nonce, sig, err
}

// open starts a signed session. Only the legacy enclave signer asks for Touch ID.
func (r *relay) ensureSession(ctx context.Context) error {
	select {
	case r.opening <- struct{}{}:
		defer func() { <-r.opening }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if r.bearer()["Authorization"] != "Bearer " {
		return nil
	}
	nonce, sig, err := r.challenge(ctx, humankey.SessionMessage, "receive your Dibs messages on this Mac")
	if err != nil {
		return err
	}
	var out struct{ Session string }
	if status, err := postJSONContext(ctx, r.client, r.origin+"/api/human/session", r.bearer(), map[string]string{
		"key": r.st.Key, "nonce": nonce, "signature": sig,
	}, &out); err != nil {
		return r.openingError(status, err)
	}
	if out.Session == "" {
		return errRelayReplyIncomplete
	}
	r.mu.Lock()
	r.session = out.Session
	r.mu.Unlock()
	return nil
}

func (r *relay) expireBearer(authorization string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if authorization == "Bearer "+r.session {
		r.session = ""
	}
}

func (r *relay) bearer() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := map[string]string{"Authorization": "Bearer " + r.session}
	if r.coordination != "" {
		h["X-Dibs-Local"] = r.coordination
	}
	return h
}

// errSessionGone is the board no longer honouring this session: expired,
// revoked, or the board restarted.
var errSessionGone = errors.New("the relay session ended")

// A current host issuance may no longer own this enrollment, even though its
// credential is valid. The bridge must re-enroll its SAME device key rather
// than retrying this dead id forever. Legacy keys cannot enroll automatically.
var errHostEnrollmentLost = errors.New("the joined host human enrollment was refused")

func (r *relay) openingError(status int, err error) error {
	if r.coordination != "" && status == http.StatusUnauthorized {
		return fmt.Errorf("%w: %w", errHostEnrollmentLost, err)
	}
	return err
}

// follow keeps the relay attached until ctx ends. A dropped stream reuses the
// session; a refused session requires a fresh signature (silent for host keys).
func (r *relay) follow(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.ctx = ctx
	for ctx.Err() == nil {
		if r.bearer()["Authorization"] == "Bearer " {
			if err := r.ensureSession(ctx); err != nil {
				if r.coordination != "" && (errors.Is(err, errHostEnrollmentLost) || errors.Is(err, errNotSigned)) {
					return err // host bridge owns bounded re-enrollment/recovery
				}
				if errors.Is(err, errNotSigned) {
					return fmt.Errorf("no session: %w. Run `dibs human-relay` again when you are at this Mac", err)
				}
				slog.Warn("could not open a relay session; trying again", "err", err)
				sleepCtx(ctx, r.retry)
				continue
			}
			slog.Info("attached: mail to you on this board will show on this Mac", "board", r.origin)
		}
		err := r.attach(ctx)
		if errors.Is(err, errSessionGone) {
			continue
		}
		if ctx.Err() == nil {
			slog.Warn("the relay stream dropped; reattaching", "err", err)
			sleepCtx(ctx, r.retry)
		}
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (r *relay) attach(ctx context.Context) error {
	cleanupJobs, stopCleanup := r.startCleanupWorker(ctx)
	defer stopCleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.origin+"/api/human/stream", nil)
	if err != nil {
		return err
	}
	credentials := r.bearer()
	for k, v := range credentials {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := r.stream.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		r.expireBearer(credentials["Authorization"])
		return errSessionGone
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("the board answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if ok {
			r.receiveNotice(data, cleanupJobs)
		}
	}
	return sc.Err()
}

func (r *relay) startCleanupWorker(ctx context.Context) (chan<- *engine.NotificationCleanup, context.CancelFunc) {
	cleanupCtx, stopCleanup := context.WithCancel(ctx)
	cleanupJobs := make(chan *engine.NotificationCleanup, notify.CleanupBatch)
	go func() {
		for {
			select {
			case <-cleanupCtx.Done():
				return
			case batch := <-cleanupJobs:
				r.cleanupNotifications(batch)
			}
		}
	}()
	return cleanupJobs, stopCleanup
}

func (r *relay) receiveNotice(data string, cleanupJobs chan<- *engine.NotificationCleanup) {
	var n engine.HumanNotice
	if json.Unmarshal([]byte(data), &n) != nil {
		return
	}
	if n.Cleanup != nil {
		select {
		case cleanupJobs <- n.Cleanup:
		default:
			slog.Warn("notification cleanup queue full; removal is best effort")
		}
		return
	}
	if n.Serial == 0 {
		return
	}
	r.mu.Lock()
	showing := r.busy[n.Serial] || slices.Contains(r.settled, n.Serial)
	if !showing {
		r.busy[n.Serial] = true
	}
	r.mu.Unlock()
	if !showing {
		go r.handle(n)
	}
}

// handle shows one notice and sends back whatever the person said.
func (r *relay) handle(n engine.HumanNotice) {
	var settled bool
	defer func() {
		r.mu.Lock()
		delete(r.busy, n.Serial)
		if settled {
			const replayWindow = 64
			if len(r.settled) == replayWindow {
				r.settled = r.settled[1:]
			}
			r.settled = append(r.settled, n.Serial)
		}
		r.mu.Unlock()
	}()
	// A link for the daemon's own Mac is not authority to open a thread on
	// another Mac. The relay compares machine identity before showing Open.
	if n.Contact != nil && n.Contact.OpenHost != hostID() {
		n.Contact.OpenURL = ""
	}
	a, err := r.ask(humanask.Message{
		Deadline: n.Deadline,
		Type:     n.Type, Priority: n.Priority, From: n.From, FromName: n.FromName, Who: n.Who, Body: n.Body,
		Contact: n.Contact,
		Choices: n.Choices, Grant: n.Grant, Adopt: n.Adopt, AdoptName: n.AdoptName, Merge: n.Merge,
		Serial: n.Serial, Node: r.st.Node,
		Receipt: func(state string) {
			r.delivery(n.Serial, state, "")
		},
		DeliveryReceipt: func(data notify.ReceiptData) {
			r.deliveryReceipt(n.Serial, data, "")
		},
	})
	if err != nil {
		r.delivery(n.Serial, "failed", err.Error())
		slog.Warn("could not show a message on this Mac; it is still on the board", "msg", n.Serial, "err", err)
		return
	}
	if a.Disposition == "" {
		return
	}
	settled = r.sendAnswer(n, a)
}

func (r *relay) delivery(serial uint64, state, failure string) {
	r.deliveryReceipt(serial, notify.ReceiptData{State: state}, failure)
}

func (r *relay) deliveryReceipt(serial uint64, data notify.ReceiptData, failure string) {
	data = data.Normalized()
	state := data.State
	client := *r.client
	client.Timeout = 3 * time.Second
	if len(failure) > 4096 {
		failure = failure[:4096]
	}
	_, err := postJSONContext(r.ctx, &client, r.origin+"/api/human/delivery", r.bearer(),
		map[string]any{
			"serial": serial, "state": state, "error": failure,
			"settings": data.Settings, "interruption_level": data.InterruptionLevel,
			"requested_interruption_level": data.RequestedInterruptionLevel,
			"effective_interruption_level": data.EffectiveInterruptionLevel,
			"interruption_reason":          data.InterruptionReason,
			"reply_field_available":        data.ReplyField, "reply_hint": data.ReplyHint,
		}, nil)
	if err != nil {
		slog.Warn("notification receipt did not reach the board", "msg", serial, "state", state, "err", err)
	}
}

func (r *relay) cleanupNotifications(batch *engine.NotificationCleanup) {
	// The authenticated board may request cleanup only in the enrolled node's
	// namespace. RemoveMessages validates all IDs and caps the batch again.
	if batch.Node == "" || batch.Node != r.st.Node {
		return
	}
	result := notify.RemoveMessages(batch.Node, batch.Serials)
	for _, serial := range batch.Serials {
		r.delivery(serial, "cleanup_"+result.State, result.Error)
	}
}

func (r *relay) sendAnswer(n engine.HumanNotice, a humanask.Answer) bool {
	ctx := r.ctx
	if !n.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, n.Deadline)
		defer cancel()
	}
	// A comment does not close a request. Only resend one after the board
	// confirms that its expired session prevented the submission.
	var terminal bool
	switch a.Disposition {
	case "approve", "deny", "answer", "decline":
		terminal = true
	}
	delay := r.retry
	for attempt := 0; ctx.Err() == nil; attempt++ {
		err := r.answer(ctx, n, a, attempt > 0)
		if err == nil || relayRefused(err, http.StatusConflict, "already answered") {
			return terminal
		}
		retry := errors.Is(err, errSessionGone) || terminal && retryRelayAnswer(err)
		if !retry || r.st.Node == "" || n.Deadline.IsZero() {
			var reply *relayHTTPError
			if errors.As(err, &reply) {
				slog.Warn("the board refused your answer", "msg", n.Serial, "status", reply.status)
			} else if ctx.Err() == nil {
				slog.Warn("your answer was not sent to the board", "msg", n.Serial)
			}
			return false
		}
		if attempt == 0 {
			slog.Info("your answer is waiting to be sent to the board", "msg", n.Serial)
		}
		sleepCtx(ctx, delay)
		delay = min(2*delay, 30*time.Second)
	}
	return false
}

func relayRefused(err error, status int, why string) bool {
	var reply *relayHTTPError
	return errors.As(err, &reply) && reply.status == status && reply.why == why
}

func retryRelayAnswer(err error) bool {
	var transport *url.Error
	var reply *relayHTTPError
	return errors.Is(err, errRelayReplyIncomplete) || errors.As(err, &transport) ||
		(errors.As(err, &reply) && reply.status >= 500 && reply.status < 600)
}

func (r *relay) answer(ctx context.Context, n engine.HumanNotice, a humanask.Answer, retry bool) error {
	if retry {
		if err := r.ensureSession(ctx); err != nil {
			return err
		}
	}
	body := map[string]any{"serial": n.Serial, "disposition": a.Disposition, "body": a.Body}
	// A grant needs a fresh signature on THIS answer, even with a session.
	if n.Privileged() && a.Disposition == "approve" {
		from := n.From
		if n.FromName != "" {
			from = humanask.OneLine(n.FromName)
		}
		adopt := n.Adopt
		if n.AdoptName != "" && n.AdoptName != n.Adopt {
			adopt = humanask.OneLine(n.AdoptName) + " (formerly " + n.Adopt + ")"
		}
		reason := "Approve: " + strings.TrimPrefix(humanask.RequestTitle(from, n.Grant, adopt, n.Merge), "Dibs · ")
		nonce, sig, err := r.challenge(ctx, func(node, nonce string) []byte {
			return humankey.AnswerMessage(node, n.Serial, a.Disposition, nonce)
		}, reason)
		if err != nil {
			return err
		}
		body["nonce"], body["signature"] = nonce, sig
	} else if retry {
		if _, _, err := r.challenge(ctx, nil, ""); err != nil {
			return err
		}
	}
	credentials := r.bearer()
	_, err := postJSONContext(ctx, r.client, r.origin+"/api/human/answer", credentials, body, nil)
	if relayRefused(err, http.StatusUnauthorized, "no relay session") {
		r.expireBearer(credentials["Authorization"])
		return errSessionGone
	}
	return err
}
