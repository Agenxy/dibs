// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Attachments & blob registry (SPEC-ATTACHMENTS A3–A6). The registry holds
// metadata only: bytes live in the side blob store (internal/blobstore),
// outside the replay model. Every mutation here is a pure function of ledgered
// ops, so which blobs *should* exist replays exactly; the bytes are reconciled
// against this registry at boot.

// blobIDRe validates a content address before it is ever used to build a
// filesystem path (A3, fixes P2-3 traversal). Lowercase hex, fixed length.
var blobIDRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidBlobID reports whether id is a well-formed sha256 content address.
func ValidBlobID(id string) bool { return blobIDRe.MatchString(id) }

// mimeRe bounds attacker-influenced mime metadata that is echoed back into a
// recipient's context (A9/A10, fixes P2-6). type/subtype of RFC-6838 tokens.
var mimeRe = regexp.MustCompile(`^[a-zA-Z0-9!#$&^_.+-]{1,64}/[a-zA-Z0-9!#$&^_.+-]{1,64}$`)

// ValidMime reports whether m is an acceptable, bounded mime string.
func ValidMime(m string) bool { return len(m) <= 128 && mimeRe.MatchString(m) }

// Blob is a registry entry: metadata only, no bytes (A4).
type Blob struct {
	ID            string          `json:"id"`
	Size          int64           `json:"size"`
	Mime          string          `json:"mime,omitempty"`
	CreatedSerial uint64          `json:"created_serial"`
	CreatedAt     time.Time       `json:"created_at"`
	Owners        map[string]bool `json:"owners"`         // agents that have put this content (A6.1)
	Pins          map[string]bool `json:"pins,omitempty"` // reserved: no pin op in v1
}

// Attachment is one handle carried by a message (A2): a durable blob reference
// (Blob set) or an advisory zero-copy fileref (Path set). Never both.
type Attachment struct {
	Blob string `json:"blob,omitempty"` // "sha256:…" content address
	Path string `json:"path,omitempty"` // fileref: advisory local path (A2.1)
	Size int64  `json:"size,omitempty"` // sender-asserted (advisory for filerefs)
	Hash string `json:"hash,omitempty"` // fileref: sender-asserted, advisory
	Mime string `json:"mime,omitempty"`
}

// IsBlob distinguishes a durable blob handle from an advisory fileref.
func (a Attachment) IsBlob() bool { return a.Blob != "" }

// blobRefs is the pure refcount (A5): live (still-present, non-GC'd) messages
// attaching id, plus explicit pins. A message counts until retention GC deletes
// it from s.Messages, at which point its reference drops automatically.
func (s *State) blobRefs(id string) int {
	n := 0
	for _, m := range s.Messages {
		for _, a := range m.Attachments {
			if a.Blob == id {
				n++
			}
		}
	}
	if b := s.Blobs[id]; b != nil {
		n += len(b.Pins)
	}
	return n
}

// blobAccessible enforces A6: fetchable only by an owner agent or the recipient
// of a live message referencing it. Does not reveal existence to others.
func (s *State) blobAccessible(id, agent string) bool {
	b := s.Blobs[id]
	if b == nil {
		return false
	}
	if b.Owners[agent] {
		return true
	}
	// THE MAIL THAT IS THIS AGENT'S, by the rule Inbox uses. A message below
	// the watermark was addressed to a previous occupant of this id, the
	// replacement cannot see it, and this route still let the replacement
	// fetch its attachment by blob id: the mail fence and the ownership
	// strip closed two doors and this was the third. Adopted mail is the
	// heir's, as everywhere. Found by the pre-release review, round
	// forty-one.
	floor := s.mailFloor(agent)
	for _, m := range s.Messages {
		if m.To != agent || (m.Serial < floor && !s.adoptedFor(m, agent)) {
			continue
		}
		for _, a := range m.Attachments {
			if a.Blob == id {
				return true
			}
		}
	}
	return false
}

// BlobAccessible reports whether agent may fetch id (A6). Exported for the engine.
func (s *State) BlobAccessible(id, agent string) bool { return s.blobAccessible(id, agent) }

// BlobWasEvicted reports that agent holds a live message naming id, but the blob
// itself is gone: the store cap's last-resort pass drops referenced content
// rather than exceed the bound.
//
// This separates "you may not have it" from "it no longer exists", which are
// the same answer today and are not the same problem. Only ever consulted for a
// caller that already holds the reference, so it is not an existence oracle.
func (s *State) BlobWasEvicted(id, agent string) bool {
	if s.Blobs[id] != nil {
		return false
	}
	for _, m := range s.Messages {
		if m.To != agent && m.From != agent {
			continue
		}
		for _, a := range m.Attachments {
			if a.Blob == id {
				return true
			}
		}
	}
	return false
}

// agentBlobBytes sums the sizes of blobs an agent owns: the per-agent quota metric
// (A9, fixes P1-3). A blob shared by N owners counts against each; content the
// agent put is content it is accountable for.
func (s *State) agentBlobBytes(agent string) int64 {
	var total int64
	for _, b := range s.Blobs {
		if b.Owners[agent] {
			total += b.Size
		}
	}
	return total
}

// AgentBlobBytes is the canonical per-owner quota metric for future ownership admission.
func (s *State) AgentBlobBytes(agent string) int64 { return s.agentBlobBytes(agent) }

// storeBytes is the total registry size: the global-cap metric (A9).
func (s *State) storeBytes() int64 {
	var total int64
	for _, b := range s.Blobs {
		total += b.Size
	}
	return total
}

// applyPutBlob registers newly-staged content, or grants the caller ownership
// of already-present content, with caller-scoped dedup (A6.1, fixes P1-1). The
// engine has already made the bytes durable off-thread (A4.1) before this op,
// so registration is bytes-free and pure.
func (s *State) applyPutBlob(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	limits, evaluatedAt := op.BlobAdmission.policy(s.Limits, now)
	if op.Blob == "" {
		return nil, nil, ErrNoID
	}
	if !ValidBlobID(op.Blob) {
		return nil, nil, ErrBadID
	}
	if op.Size < 0 || op.Size > int64(limits.MaxBlobSize) {
		return nil, nil, errTooLarge("blob", limits.MaxBlobSize)
	}
	if op.Mime != "" && !ValidMime(op.Mime) {
		return nil, nil, ErrBadMime
	}
	b := s.Blobs[op.Blob]

	// Caller already owns it → true dedup, no state change, no oracle leak.
	if b != nil && b.Owners[l.ID] {
		return Result{"blob": b.ID, "size": b.Size, "mime": b.Mime, "deduped": true}, nil, nil
	}

	// Per-agent quota: adding this content must not exceed the agent's budget.
	addl := op.Size
	if b != nil {
		addl = b.Size // canonical size wins over caller-claimed
	}
	if s.agentBlobBytes(l.ID)+addl > int64(limits.PerAgentBlobBytes) {
		return nil, nil, ErrQuota
	}

	if b == nil {
		// Brand-new content. Reclaim space deterministically first (A5); the
		// eviction events ride this op's serial, so replay reproduces them.
		var evs []Event
		if s.storeBytes()+op.Size > int64(limits.BlobStoreBytes) {
			evs = append(evs, s.gcBlobsWithLimits(evaluatedAt, op.Size, 0, limits)...)
		}
		if s.storeBytes()+op.Size > int64(limits.BlobStoreBytes) {
			return nil, nil, ErrStoreFull // legacy fold, including its refusal
		}
		b = &Blob{
			ID: op.Blob, Size: op.Size, Mime: op.Mime, CreatedAt: now,
			Owners: map[string]bool{l.ID: true}, Pins: map[string]bool{},
		}
		if op.BlobAdmission != nil {
			// Replay stores instants, not Go's process-local monotonic clock.
			b.CreatedAt = now.Round(0)
		}
		s.Blobs[op.Blob] = b
		evs = append(evs, Event{Type: "blob.registered", Agent: l.ID, Data: map[string]any{
			"id": op.Blob, "size": op.Size, "mime": op.Mime,
		}})
		serial := s.finish(&evs, now)
		b.CreatedSerial = serial
		return Result{"blob": op.Blob, "size": op.Size, "mime": op.Mime, "deduped": false}, evs, nil
	}

	// Content exists for someone else; grant this caller ownership (they
	// supplied the plaintext, so this discloses nothing. A6.1).
	b.Owners[l.ID] = true
	return Result{"blob": b.ID, "size": b.Size, "mime": b.Mime, "deduped": false},
		[]Event{{Type: "blob.owner_added", Agent: l.ID, Data: map[string]any{"id": b.ID}}}, nil
}

// gcBlobs is the deterministic, pure blob eviction pass (A5). It runs inside
// the sweep (for TTL) and inside put_blob (to reclaim under cap pressure before
// registering legacy puts). Decisions also depend on configured limits, so
// future puts and sweeps pass recorded effective inputs to gcBlobsWithLimits.
// This wrapper retains the historical policy for legacy puts; the sweep selects
// legacy or recorded retention inputs before calling gcBlobsWithLimits.
// Bytes are deleted from disk afterward by the engine's reconcile pass,
// which diffs files vs registry.
//
// Policy (deterministic; created-order, not access-order: true LRU would
// require ledgering reads, which we refuse to do for a read path):
//  1. unreferenced blobs older than the hard TTL → evicted (cause "ttl"),
//     and any blob older than the maximum age, referenced or not (cause
//     "age"): the message keeps its handle and get_blob says it expired;
//  2. under cap pressure, unreferenced blobs past the grace window, oldest
//     first, until under cap (cause "cap"): grace protects freshly-put,
//     not-yet-attached blobs so put→send works;
//  3. still over cap → last-resort: referenced blobs oldest first (cause
//     "cap"), so a store full of referenced blobs degrades honestly instead of
//     dead-locking (fixes P1-3).
//
// maxAge comes from the sweep op (Op.BlobMaxAge), never from s.Limits.
func (s *State) gcBlobs(now time.Time, reserve int64, maxAge time.Duration) []Event {
	return s.gcBlobsWithLimits(now, reserve, maxAge, s.Limits)
}

func (s *State) gcBlobsWithLimits(now time.Time, reserve int64, maxAge time.Duration, limits Limits) []Event {
	if len(s.Blobs) == 0 {
		return nil
	}
	referenced := make(map[string]bool)
	for _, message := range s.Messages {
		for _, attachment := range message.Attachments {
			if _, present := s.Blobs[attachment.Blob]; present {
				referenced[attachment.Blob] = true
			}
		}
	}
	var evs []Event
	var total int64
	drop := func(id, cause string) {
		delete(s.Blobs, id)
		evs = append(evs, Event{Type: "blob.evicted", Data: map[string]any{"id": id, "cause": cause}})
	}
	// Sorted: this loop emits blob.evicted, and the sweep's event stream is the
	// audit history. Map order differs per process, so an unsorted traversal
	// reordered those events on replay.
	for _, id := range sortedKeys(s.Blobs) {
		blob := s.Blobs[id]
		age := now.Sub(blob.CreatedAt)
		switch {
		case !referenced[id] && len(blob.Pins) == 0 && age > limits.BlobTTL:
			drop(id, "ttl")
		case maxAge > 0 && age > maxAge:
			drop(id, "age")
		default:
			total += blob.Size
		}
	}
	limit := int64(limits.BlobStoreBytes) - reserve
	if total <= limit {
		return evs
	}
	type candidate struct {
		id      string
		created time.Time
		size    int64
		pass    int
	}
	candidates := make([]candidate, 0, len(s.Blobs))
	for id, blob := range s.Blobs {
		pass := 1
		if !referenced[id] && len(blob.Pins) == 0 && now.Sub(blob.CreatedAt) > limits.BlobGraceWindow {
			pass = 0
		}
		candidates = append(candidates, candidate{id: id, created: blob.CreatedAt, size: blob.Size, pass: pass})
	}
	// Preserve the old two-pass order with one sort. Newly created,
	// referenced, and pinned entries are still ordered together as fallback.
	slices.SortFunc(candidates, func(a, b candidate) int {
		if order := cmp.Compare(a.pass, b.pass); order != 0 {
			return order
		}
		if order := a.created.Compare(b.created); order != 0 {
			return order
		}
		return strings.Compare(a.id, b.id)
	})
	for _, victim := range candidates {
		if total <= limit {
			break
		}
		total -= victim.size
		drop(victim.id, "cap")
	}
	return evs
}

// validateAttachments checks a send's attachment list against A6/A9 and returns
// the normalized handles to store on the message. Blob handles are id-validated
// and access-checked; fileref bounds are ingress-only, never opened (A2.1).
func (s *State) validateAttachments(l *Agent, atts []Attachment) ([]Attachment, error) {
	out := make([]Attachment, 0, len(atts))
	for _, a := range atts {
		switch {
		case a.IsBlob():
			if !ValidBlobID(a.Blob) {
				return nil, ErrBadID
			}
			if !s.blobAccessible(a.Blob, l.ID) {
				return nil, ErrNoBlob // does not reveal existence (A6)
			}
			b := s.Blobs[a.Blob]
			out = append(out, Attachment{Blob: a.Blob, Size: b.Size, Mime: b.Mime})
		case a.Path != "":
			if a.Mime != "" && !ValidMime(a.Mime) {
				return nil, ErrBadMime
			}
			// Recorded verbatim as sender-asserted advisory metadata; the
			// daemon never stats or hashes path (A2.1, fixes P0-2).
			out = append(out, Attachment{Path: a.Path, Size: a.Size, Hash: a.Hash, Mime: a.Mime})
		default:
			return nil, errf(
				"E_BAD_ATTACHMENT", "each attachment needs a blob id or a fileref path",
				"attachment has neither blob nor path",
			)
		}
	}
	return out, nil
}
