// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/clocktrust"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const (
	maxCiphertextBytes = maxRestoredBytes + 1<<30
	stagePrefix        = ".incoming-backup-"
	archiveTimeLayout  = "2006-01-02T150405.000000000Z"
	latestDayCopies    = 3
)

// StoredArchive is the receiver's durable ciphertext receipt. It exposes
// neither board metadata nor encryption keys.
type StoredArchive struct {
	Day    string `json:"day"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type receiverRequest struct {
	Action  string   `json:"action"`
	Storage string   `json:"storage"`
	Receipt *Receipt `json:"receipt,omitempty"`
}

type receiverReply struct {
	Stored   *StoredArchive  `json:"stored,omitempty"`
	Archives []StoredArchive `json:"archives,omitempty"`
}

// Receive serves one invocation of the SSH forced command. Keep and dir are
// receiver policy, never parameters controlled by the uploading hub.
func Receive(ctx context.Context, dir string, keep int, src io.Reader, dst io.Writer) error {
	return receiveAt(ctx, dir, keep, machineid.Fingerprint(), time.Now(), clocktrust.Trusted(), src, dst)
}

func receiveAt(
	ctx context.Context, dir string, keep int, storage string, now time.Time, trusted bool, src io.Reader, dst io.Writer,
) error {
	if keep < 1 {
		return errors.New("backup receiver retention must be positive")
	}
	if err := localtransport.CheckDir(dir, false); err != nil {
		return err
	}
	if err := CheckCustodyAbsent(dir); err != nil {
		return err
	}
	r := bufio.NewReaderSize(contextReader{ctx, src}, 4096)
	request, err := readReceiverRequest(r, storage)
	if err != nil {
		return err
	}
	unlock, err := lockBackupFile(dir, ".receiver.lock")
	if err != nil {
		return err
	}
	defer unlock()
	archives, err := listArchives(dir)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(dst)
	if request.Action == "list" {
		return enc.Encode(receiverReply{Archives: archives})
	}
	if !trusted {
		now = time.Time{}
	}
	stored, err := storeArchive(ctx, dir, r, now.UTC(), request)
	if err != nil {
		return err
	}
	if trusted && stored.Day != "" && !archivePublicationTime(now, archives).IsZero() {
		if err := trimArchives(dir, keep); err != nil {
			return err
		}
	}
	return enc.Encode(receiverReply{Stored: &stored})
}

func readReceiverRequest(r *bufio.Reader, storage string) (receiverRequest, error) {
	var request receiverRequest
	line, err := r.ReadSlice('\n')
	if err != nil {
		return request, errors.New("missing or oversized backup receiver request")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return request, errors.New("trailing data in backup receiver request")
	}
	if storage == "" || request.Storage != storage {
		return request, errors.New("backup receiver is on a different computer from its enrollment")
	}
	switch request.Action {
	case "list":
		if request.Receipt == nil {
			return request, nil
		}
	case "add":
		if request.Receipt != nil && request.Receipt.valid() {
			return request, nil
		}
	}
	return request, errors.New("backup receiver only accepts archive addition and listing")
}

func validDigest(s string) bool {
	data, err := hex.DecodeString(s)
	return err == nil && len(data) == sha256.Size && s == strings.ToLower(s)
}

func lockDaily(dir string) (func(), error) {
	return lockBackupFile(dir, ".backup-run.lock")
}

func lockBackupFile(dir, name string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- private directory
	if err != nil {
		return nil, err
	}
	if err := paths.LockExclusive(f, false); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another backup operation is active: %w", err)
	}
	return func() { _ = f.Close() }, nil
}

func parseArchiveName(name string) (time.Time, string, bool) {
	base, ok := strings.CutSuffix(name, ".age")
	if !ok || len(base) <= 65 || base[len(base)-65] != '-' {
		return time.Time{}, "", false
	}
	stamp, digest := base[:len(base)-65], base[len(base)-64:]
	if stamp == "undated" {
		return time.Time{}, digest, validDigest(digest)
	}
	layout := archiveTimeLayout
	if len(stamp) == len(time.DateOnly) {
		layout = time.DateOnly // Prior daily names are ordered at UTC midnight.
	}
	at, err := time.Parse(layout, stamp)
	return at, digest, err == nil && validDigest(digest)
}

func listArchives(dir string) ([]StoredArchive, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var archives []StoredArchive
	for _, entry := range entries {
		name := entry.Name()
		at, digest, ok := parseArchiveName(name)
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("unsafe archive entry %s", name)
		}
		archives = append(archives, StoredArchive{
			Day: archiveDay(at), Name: name, SHA256: digest, Bytes: info.Size(),
		})
	}
	// Untimed copies are available explicitly and never rank as the latest
	// dated copy. Among dated copies ReadDir already orders names by time.
	sort.SliceStable(archives, func(i, j int) bool { return archives[i].Day < archives[j].Day })
	return archives, nil
}

func archiveDay(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Format(time.DateOnly)
}

func storeArchive(
	ctx context.Context, dir string, src *bufio.Reader, now time.Time, request receiverRequest,
) (StoredArchive, error) {
	receipt := *request.Receipt
	archive := StoredArchive{Day: archiveDay(now), SHA256: receipt.SHA256, Bytes: receipt.Bytes}
	if err := pruneIncoming(dir); err != nil {
		return StoredArchive{}, err
	}
	stage, err := os.CreateTemp(dir, stagePrefix)
	if err != nil {
		return StoredArchive{}, err
	}
	defer func() { _ = stage.Close(); _ = os.Remove(stage.Name()) }()
	if _, err := io.CopyN(stage, src, receipt.Bytes); err != nil {
		return StoredArchive{}, err
	}
	if _, err := src.ReadByte(); !errors.Is(err, io.EOF) {
		return StoredArchive{}, errors.New("backup payload did not end at the declared byte count")
	}
	if err := stage.Sync(); err != nil {
		return StoredArchive{}, err
	}
	if err := verifyStoredFile(ctx, stage, archive); err != nil {
		return StoredArchive{}, err
	}
	return publishDailyArchive(ctx, dir, stage.Name(), now, archive, receipt)
}

func pruneIncoming(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		switch {
		case NumericTemp(entry.Name(), stagePrefix):
			if localtransport.PrivateFile(path, false) != nil {
				continue
			}
		case strings.HasSuffix(entry.Name(), ".age.receipt.json"):
			archive := strings.TrimSuffix(path, ".receipt.json")
			_, _, known := parseArchiveName(filepath.Base(archive))
			if _, err := os.Lstat(archive); !errors.Is(err, os.ErrNotExist) || !known {
				continue
			}
		default:
			continue
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

func verifyStoredFile(ctx context.Context, file *os.File, archive StoredArchive) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	count, err := io.Copy(h, contextReader{ctx, file})
	if err != nil {
		return err
	}
	if count != archive.Bytes || hex.EncodeToString(h.Sum(nil)) != archive.SHA256 {
		return errors.New("synced backup does not match the sender's ciphertext receipt")
	}
	return nil
}

func publishDailyArchive(
	ctx context.Context, dir, stage string, now time.Time, archive StoredArchive, receipt Receipt,
) (StoredArchive, error) {
	archives, err := listArchives(dir)
	if err != nil {
		return StoredArchive{}, err
	}
	for _, existing := range archives {
		if existing.SHA256 == archive.SHA256 {
			return existing, confirmExistingArchive(ctx, dir, existing, receipt)
		}
	}
	now = archivePublicationTime(now, archives)
	stamp := "undated"
	if !now.IsZero() {
		stamp = now.Format(archiveTimeLayout)
	}
	archive.Name = stamp + "-" + receipt.SHA256 + ".age"
	archive.Day = archiveDay(now)
	if err := writeAtomicJSON(dir, archive.Name+".receipt.json", receipt); err != nil {
		return StoredArchive{}, err
	}
	if err := os.Link(stage, filepath.Join(dir, archive.Name)); err != nil {
		return StoredArchive{}, err
	}
	return archive, SyncDir(dir)
}

func archivePublicationTime(now time.Time, archives []StoredArchive) time.Time {
	if now.IsZero() || len(archives) == 0 {
		return now
	}
	latest := archives[len(archives)-1]
	if latest.Day > archiveDay(now) {
		return time.Time{} // the receiver calendar conflicts with published dates
	}
	last, _, ok := parseArchiveName(latest.Name)
	if ok && !now.After(last) {
		return last.Add(time.Nanosecond)
	}
	return now
}

func confirmExistingArchive(ctx context.Context, dir string, archive StoredArchive, receipt Receipt) error {
	stored, err := ReadReceipt(filepath.Join(dir, archive.Name+".receipt.json"))
	if err != nil || !bytes.Equal(stored.Sig, receipt.Sig) ||
		stored.SHA256 != receipt.SHA256 || stored.Bytes != receipt.Bytes {
		return errors.New("existing backup receipt does not match the signed upload")
	}
	f, err := os.Open(filepath.Join(dir, archive.Name)) // #nosec G304 -- validated archive name
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := verifyStoredFile(ctx, f, archive); err != nil {
		return err
	}
	return SyncDir(dir)
}

func trimArchives(dir string, keep int) error {
	archives, err := listArchives(dir)
	if err != nil {
		return err
	}
	expired := expiredArchives(archives, keep)
	for _, archive := range expired {
		if err := os.Remove(filepath.Join(dir, archive.Name)); err != nil {
			return fmt.Errorf("apply backup retention of %d days: %w", keep, err)
		}
		if err := os.Remove(filepath.Join(dir, archive.Name+".receipt.json")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if len(expired) == 0 {
		return nil
	}
	return SyncDir(dir)
}

func expiredArchives(archives []StoredArchive, keep int) []StoredArchive {
	var expired []StoredArchive
	var day string
	var days, copies int
	for i := len(archives) - 1; i >= 0; i-- {
		archive := archives[i]
		if archive.Day == "" {
			continue // no proved date with which to enforce calendar retention
		}
		if archive.Day != day {
			day, copies = archive.Day, 0
			days++
		}
		copies++
		if days > keep || (copies > 1 && days > 1) || copies > latestDayCopies {
			expired = append(expired, archive)
		}
	}
	return expired
}
