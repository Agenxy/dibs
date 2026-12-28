// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/notify"
)

// HumanNotifier is the local desktop boundary. Configure before starting Run.
// A nil notifier uses this machine's notification implementation.
type HumanNotifier interface {
	Available() bool
	Ask(humanask.Message) (humanask.Answer, error)
}

type humanDelivery struct {
	notify.Presentation
	Posted     bool                    `json:"posted"`
	Route      string                  `json:"route"`
	State      string                  `json:"state"`
	Hint       string                  `json:"hint,omitempty"`
	RelayCount int                     `json:"relay_count,omitempty"`
	Error      string                  `json:"error,omitempty"`
	Receipts   map[string]humanReceipt `json:"receipts,omitempty"`
	Cleanup    *notify.Cleanup         `json:"notification_cleanup,omitempty"`
}

func unknownHumanPosting() humanDelivery {
	return humanDelivery{Route: "unknown", State: "unknown", Hint: "Notification posting is not known since restart."}
}

type humanReceipt struct {
	label                      string           // per-message label; the enrolled device key stays internal
	State                      string           `json:"state"`
	Error                      string           `json:"error,omitempty"`
	Posted                     bool             `json:"posted,omitempty"`
	Dismissed                  bool             `json:"dismissed,omitempty"`
	Cleanup                    *notify.Cleanup  `json:"notification_cleanup,omitempty"`
	Settings                   *notify.Settings `json:"settings"`
	InterruptionLevel          string           `json:"interruption_level,omitempty"`
	RequestedInterruptionLevel string           `json:"requested_interruption_level,omitempty"`
	EffectiveInterruptionLevel string           `json:"effective_interruption_level,omitempty"`
	InterruptionReason         string           `json:"interruption_reason,omitempty"`
	ReplyField                 *bool            `json:"reply_field_available,omitempty"`
	ReplyHint                  string           `json:"reply_hint,omitempty"`
	Shown                      string           `json:"shown"`
	Hint                       string           `json:"hint,omitempty"`
}

type humanDeliveries struct {
	mu            sync.Mutex
	notifier      HumanNotifier
	nativeProfile string // routing metadata, never an answer capability
	bySerial      map[uint64]humanDelivery
	posting       *humanPostingStore
	contactIssued map[uint64]bool // a contact alert actually left the settle timer
	cleanup       chan NotificationCleanup
	workers       sync.WaitGroup // writer-admitted persistence, joined before Done
}

func (e *Engine) contactWasIssued(serial uint64) bool {
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	return e.humanDelivery.contactIssued[serial]
}

func (e *Engine) setContactIssued(serial uint64, issued bool) {
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	if e.humanDelivery.contactIssued == nil {
		e.humanDelivery.contactIssued = map[uint64]bool{}
	}
	if issued {
		e.humanDelivery.contactIssued[serial] = true
	} else {
		delete(e.humanDelivery.contactIssued, serial)
	}
}

// SetHumanNotifier supplies a desktop implementation; relay dispatch is unchanged.
func (e *Engine) SetHumanNotifier(n HumanNotifier) {
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	e.humanDelivery.notifier = n
}

// SetNativeNotificationProfile names this daemon's selected board for reopens.
// Configure before Run; it is routing metadata, not a credential or authority.
func (e *Engine) SetNativeNotificationProfile(dir string) {
	e.humanDelivery.mu.Lock()
	e.humanDelivery.nativeProfile = dir
	e.humanDelivery.mu.Unlock()
}

func (e *Engine) localHumanNotifier() (func() bool, func(humanask.Message) (humanask.Answer, error)) {
	e.humanDelivery.mu.Lock()
	n := e.humanDelivery.notifier
	e.humanDelivery.mu.Unlock()
	if n != nil {
		return n.Available, n.Ask
	}
	return notify.Available, humanask.Ask
}

// Decide from current capability, not enrollment. Hold the presentation lock
// across relay enqueue and the local reservation: late relay catch-up must see
// the reservation even while the off-loop notifier has not posted yet.
func (e *Engine) routeHumanNotice(n HumanNotice) (humanDelivery, func(humanask.Message) (humanask.Answer, error)) {
	available, ask := e.localHumanNotifier()
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	count := e.enqueueHumanNotice(n)
	d := humanDelivery{Route: "relay", State: "queued", RelayCount: count}
	if count == 0 {
		d.Route, d.State = "none", "unavailable"
		if available() {
			d.Route, d.State = "desktop", "pending"
			d.Receipts = map[string]humanReceipt{"desktop": {State: "pending", label: "desktop"}}
		}
	}
	if e.humanDelivery.bySerial == nil {
		e.humanDelivery.bySerial = map[uint64]humanDelivery{}
	}
	e.humanDelivery.bySerial[n.Serial] = d
	return d, ask
}

func (e *Engine) localHumanPresentationPending(serial uint64) bool {
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	d := e.humanDelivery.bySerial[serial]
	return d.Route == "desktop" && (d.Posted || d.State == "pending")
}

// On the writer, after confirming the ask is still answerable. Changing the
// route first also fences a late local posting receipt into banner-only cleanup.
func (e *Engine) handoverHumanToRelay(serial uint64) {
	e.humanDelivery.mu.Lock()
	if e.humanDelivery.bySerial == nil {
		e.humanDelivery.bySerial = map[uint64]humanDelivery{}
	}
	d := e.humanDelivery.bySerial[serial]
	local := d.Route == "desktop" && (d.Posted || d.State == "pending")
	d.Route, d.RelayCount = "relay", e.HumanRelays()
	d.Hint = ""
	if !d.Posted {
		d.State = "queued"
	}
	e.humanDelivery.bySerial[serial] = d
	e.humanDelivery.mu.Unlock()
	if local {
		e.requestHumanBannerCleanup(serial)
	}
}

// On the writer. Nonblocking relay enqueue IS the route decision; counting
// attachments first races detach/full queues and reports a route we did not use.
func (e *Engine) dispatchHuman(res core.Result) {
	serial, ok := res["msg_serial"].(uint64)
	if !ok {
		return
	}
	m := e.state.Messages[serial]
	if m == nil {
		return
	}
	if res["deduplicated"] == true {
		d := e.deliveryForHuman(m)
		res["human_route"], res["human_relay_count"] = d.Route, d.RelayCount
		return // a retry reads the original decision, never posts another alert
	}
	n := e.noticeOf(m)
	e.humanDelivery.mu.Lock()
	// Bounded by retained mail, and pruned on every dispatch.
	for old := range e.humanDelivery.bySerial {
		if e.state.Messages[old] == nil && e.state.Contacts[old] == nil {
			delete(e.humanDelivery.bySerial, old)
		}
	}
	e.humanDelivery.mu.Unlock()
	d, ask := e.routeHumanNotice(n)
	res["human_route"], res["human_relay_count"] = d.Route, d.RelayCount
	if d.Route == "none" {
		if humanAskType(n.Type) || m.HighPriorityNotify() {
			e.humanDelivery.workers.Add(1)
			go func() { defer e.humanDelivery.workers.Done(); e.saveHumanPosting(serial, "none") }()
		}
		res["notified"] = false
		res["notify_hint"] = "mail remains pending on the board; no usable human presenter is available. " +
			"A joined GUI host's host-bridge presents automatically when its notifier is available; " +
			"otherwise enable the hub's notifier or answer on the board. Posting never confirms the notice was seen."
		return
	}
	if d.Route == "desktop" {
		go e.askHumanDesktop(n, ask)
	}
	e.postColdClaudeContact(true)
}

func (e *Engine) askHumanDesktop(n HumanNotice, ask func(humanask.Message) (humanask.Answer, error)) {
	e.humanDelivery.mu.Lock()
	profile := e.humanDelivery.nativeProfile
	e.humanDelivery.mu.Unlock()
	a, err := ask(humanask.Message{
		Type: n.Type, Priority: n.Priority, From: n.From, FromName: n.FromName, Who: n.Who, Body: n.Body,
		Contact: n.Contact,
		Choices: n.Choices, Grant: n.Grant, Adopt: n.Adopt, AdoptName: n.AdoptName, Merge: n.Merge,
		Serial: n.Serial, Node: n.Node,
		Deadline:            n.Deadline,
		NotificationProfile: profile,
		Receipt: func(state string) {
			e.acceptDesktopPosting(n, state)
			e.recordDesktopDelivery(n.Serial, state, "")
			if state == "posted" && n.Contact != nil {
				e.noteContactPosted(n.Serial)
			}
			if state == "posted" {
				e.cleanupLateHumanPost(n.Serial)
			}
		},
		DeliveryReceipt: func(data notify.ReceiptData) {
			e.acceptDesktopPosting(n, data.State)
			e.recordHumanReceipt(n.Serial, "desktop", data, "")
			if data.State == "posted" && n.Contact != nil {
				e.noteContactPosted(n.Serial)
			}
			if data.State == "posted" {
				e.cleanupLateHumanPost(n.Serial)
			}
		},
	})
	if err != nil {
		e.recordDesktopDelivery(n.Serial, "failed", err.Error())
		e.report(err)
		return
	}
	if a.Disposition != "" {
		answer := func() error { return e.AnswerAsHuman(context.Background(), n.Serial, a.Disposition, a.Body) }
		if a.Disposition == "approve" {
			answer = func() error {
				return e.AnswerNativeHuman(context.Background(), n.Node, n.Serial, a.Disposition, a.Body, "")
			}
		}
		if err := answer(); err != nil {
			e.report(err)
		}
	}
}

func (e *Engine) acceptDesktopPosting(n HumanNotice, state string) {
	if state != "posted" {
		return
	}
	if humanAskType(n.Type) || n.Priority == "high" || n.Priority == "urgent" {
		e.saveHumanPosting(n.Serial, "desktop")
	}
	e.setHumanPresentation(n.Serial, e.humanPresentation(), true)
}

func (e *Engine) recordDesktopDelivery(serial uint64, state, failure string) {
	e.recordHumanReceipt(serial, "desktop", notify.ReceiptData{State: state}, failure)
	if state == "failed" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = e.query(ctx, func() core.Result { e.contactDeliveryFailed(serial, failure); return nil })
	}
}

func (e *Engine) recordHumanReceipt(serial uint64, source string, data notify.ReceiptData, failure string) bool {
	data = data.Normalized()
	state := data.State
	e.humanDelivery.mu.Lock()
	defer e.humanDelivery.mu.Unlock()
	if e.humanDelivery.bySerial == nil {
		e.humanDelivery.bySerial = map[uint64]humanDelivery{}
	}
	d, ok := e.humanDelivery.bySerial[serial]
	if !ok {
		d = humanDelivery{Route: "relay", State: "queued"}
	}
	if d.Receipts == nil {
		d.Receipts = map[string]humanReceipt{}
	}
	r, known := d.Receipts[source]
	if !known {
		if len(d.Receipts) >= relayQueue {
			return false
		}
		r.label = receiptLabel(source, d.Receipts)
	}
	if strings.HasPrefix(state, "cleanup_") {
		r.Cleanup = &notify.Cleanup{State: strings.TrimPrefix(state, "cleanup_"), BestEffort: true, Error: failure}
		d.Receipts[source] = r
		if source == "desktop" {
			d.Cleanup = r.Cleanup
		}
		e.humanDelivery.bySerial[serial] = d
		return true
	}
	r.State, r.Error = state, failure
	if data.ReplyField != nil {
		r.ReplyField, r.ReplyHint = data.ReplyField, data.ReplyHint
	}
	if data.Settings != nil {
		r.Settings = data.Settings
	}
	if data.InterruptionLevel == "active" || data.InterruptionLevel == "timeSensitive" {
		r.InterruptionLevel = data.InterruptionLevel
		r.RequestedInterruptionLevel = data.RequestedInterruptionLevel
		r.EffectiveInterruptionLevel = data.EffectiveInterruptionLevel
		r.InterruptionReason = data.InterruptionReason
	}
	r.Shown = "unconfirmed"
	r.Hint = r.Settings.Hints(false) // action buttons are determined from the message at projection
	r.Posted = r.Posted || state == "posted"
	d.Posted = d.Posted || r.Posted
	r.Dismissed = r.Dismissed || state == "dismissed"
	d.Receipts[source] = r
	recomputeHumanDelivery(&d)
	e.humanDelivery.bySerial[serial] = d
	return true
}

// Each source's last receipt is retained. A failure on one attached Mac
// must not erase affirmative posting evidence from another.
func recomputeHumanDelivery(d *humanDelivery) {
	d.State, d.Error = "queued", ""
	for _, r := range d.Receipts {
		confirmed := confirmedReceiptState(r)
		if deliveryRank(confirmed) > deliveryRank(d.State) ||
			(confirmed == d.State && r.Error < d.Error) {
			d.State, d.Error = confirmed, r.Error
		}
	}
}

func receiptLabel(source string, receipts map[string]humanReceipt) string {
	if source == "desktop" {
		return "desktop"
	}
	count := len(receipts)
	if _, desktop := receipts["desktop"]; desktop {
		count--
	}
	return "relay-" + strconv.Itoa(count+1)
}

func confirmedReceiptState(r humanReceipt) string {
	if r.Dismissed {
		return "dismissed"
	}
	if r.Posted && deliveryRank(r.State) < deliveryRank("posted") {
		return "posted"
	}
	return r.State
}

func deliveryRank(state string) int {
	switch state {
	case "dismissed":
		return 3
	case "posted":
		return 2
	case "failed":
		return 1
	default:
		return 0
	}
}

// ReportHumanDelivery records a relay's receipt, outside the fold. The HTTP
// caller authenticates the relay session; this boundary validates its subject.
func (e *Engine) ReportHumanDelivery(ctx context.Context, serial uint64, source, state, failure string) error {
	return e.ReportHumanReceipt(ctx, serial, source, notify.ReceiptData{State: state}, failure)
}

// ReportHumanReceipt carries the posting source's versioned native observation.
// Unknown metadata never erases OS acceptance or answers/grants human mail.
func (e *Engine) ReportHumanReceipt(
	ctx context.Context, serial uint64, source string, data notify.ReceiptData, failure string,
) error {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthoritySession); err != nil {
		return err
	}
	state := data.State
	if err := validateHumanReceipt(source, state, failure); err != nil {
		return err
	}
	var invalid error
	var askPosted, grouped bool
	_, err := e.query(ctx, func() core.Result {
		if c := e.state.ColdClaudeContact; c.IncludesNotice(serial) {
			if state == "failed" {
				slog.Warn("could not post grouped Claude Desktop contact", "contact", c.Serial, "err", failure)
			}
			grouped = true
			return core.Result{"ok": true}
		}
		if e.state.Contacts[serial] != nil {
			invalid = e.recordContactReceipt(serial, source, data, failure)
			return core.Result{"ok": true}
		}
		m := e.state.Messages[serial]
		if m == nil || m.To != e.humanIdentityLocked() {
			invalid = ErrNotTheHumans
			return nil
		}
		askPosted, invalid = e.recordRelayMailReceipt(m, source, data, failure)
		return core.Result{"ok": true}
	})
	if err != nil {
		return err
	}
	if askPosted {
		e.saveHumanPosting(serial, "relay")
	}
	if invalid == nil && !grouped && state == "failed" {
		go e.report(fmt.Errorf("human relay notification failed: %s", failure))
	}
	return invalid
}

func (e *Engine) recordRelayMailReceipt(
	m *core.Message, source string, data notify.ReceiptData, failure string,
) (bool, error) {
	if !e.recordHumanReceipt(m.Serial, source, data, failure) {
		return false, fmt.Errorf("notification receipt source limit reached (64)")
	}
	posted := data.State == "posted"
	if posted && humanDecision(m) {
		e.requestHumanCleanup([]uint64{m.Serial})
	}
	return posted && (humanAskType(m.Type) || m.HighPriorityNotify()), nil
}

// On the writer. A contact is not posted merely because a relay accepted it.
func (e *Engine) recordContactReceipt(serial uint64, source string, data notify.ReceiptData, failure string) error {
	if !e.recordHumanReceipt(serial, source, data, failure) {
		return fmt.Errorf("notification receipt source limit reached (64)")
	}
	if data.State != "posted" {
		if data.State == "failed" {
			e.contactDeliveryFailed(serial, failure)
		}
		return nil
	}
	e.contactPostedDecision(serial, time.Now())
	if !e.state.Contacts[serial].ResolvedAt.IsZero() {
		e.requestHumanCleanup([]uint64{serial})
	}
	return nil
}

func validateHumanReceipt(source, state, failure string) error {
	if source == "" || source == "desktop" || len(source) > 128 {
		return fmt.Errorf("invalid relay receipt source")
	}
	if state != "posted" && state != "dismissed" && state != "failed" &&
		state != "cleanup_requested" && state != "cleanup_failed" && state != "cleanup_unsupported" {
		return fmt.Errorf("unsupported notification receipt %q", state)
	}
	if len(failure) > 4096 {
		return fmt.Errorf("notification error exceeds 4096 bytes")
	}
	failureState := state == "failed" || state == "cleanup_failed" || state == "cleanup_unsupported"
	if failureState && strings.TrimSpace(failure) == "" {
		return fmt.Errorf("a failed receipt needs its error")
	}
	return nil
}

// On the writer, after read_mail's ordinary authentication and visibility gate.
func (e *Engine) deliveryForHuman(m *core.Message) humanDelivery {
	e.humanDelivery.mu.Lock()
	d, ok := e.humanDelivery.bySerial[m.Serial]
	if d.Receipts != nil {
		copyReceipts := make(map[string]humanReceipt, len(d.Receipts))
		for _, receipt := range d.Receipts {
			receipt.Settings = receipt.Settings.Normalized()
			receipt.Shown = "unconfirmed"
			receipt.Hint = receipt.Settings.Hints(m.Type == core.MsgRequest || m.Type == core.MsgQuestion)
			copyReceipts[receipt.label] = receipt
		}
		d.Receipts = copyReceipts
	}
	e.humanDelivery.mu.Unlock()
	if !ok {
		d = unknownHumanPosting()
	}
	// The answer is replayable evidence, unlike notification receipts.
	if m.RespondedAt != 0 {
		d.State = m.State
		d.Error = ""
		d.Hint = ""
	}
	return d
}
