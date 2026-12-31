// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/clocktrust"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
)

// ConfigFile and StatusFile are local configuration and health evidence.
const (
	ConfigFile = "backup-config.json"
	StatusFile = "backup-status.json"
)

// DefaultKeep is the receiver's target number of successful UTC dates to retain.
const DefaultKeep = 30

// TransferConfig is public enrollment plus the SSH transport configuration.
// The SSH key is a scoped transport credential, not an archive recovery key.
type TransferConfig struct {
	Enrollment Enrollment `json:"enrollment"`
	Host       string     `json:"host"`
	Port       int        `json:"port"`
	SSHKey     string     `json:"ssh_key"`
	KnownHosts string     `json:"known_hosts"`
}

var sshHost = regexp.MustCompile(`^[a-zA-Z0-9._@:\[\]-]+$`)

// Validate checks placement, pin and dedicated key before any capture.
func (c TransferConfig) Validate(dir string) error {
	if c.Enrollment.Version != 1 {
		return errors.New("unsupported backup recipient file")
	}
	if _, err := c.Enrollment.ageRecipient(); err != nil {
		return err
	}
	key, err := readEnrolledSigner(dir, c.Enrollment.Signer)
	if err != nil {
		return err
	}
	clear(key)
	if err := c.Enrollment.CheckHub(); err != nil {
		return err
	}
	if err := CheckCustodyAbsent(dir); err != nil {
		return err
	}
	return c.checkSSH()
}

func (c TransferConfig) checkSSH() error {
	if !sshHost.MatchString(c.Host) || strings.HasPrefix(c.Host, "-") || c.Port < 1 || c.Port > 65535 {
		return errors.New("backup requires an SSH host, optional user, and a valid port")
	}
	if !filepath.IsAbs(c.SSHKey) || !filepath.IsAbs(c.KnownHosts) {
		return errors.New("backup requires absolute paths to the SSH transport key and pinned known_hosts")
	}
	if err := localtransport.PrivateFile(c.SSHKey, false); err != nil {
		return fmt.Errorf("backup SSH key: %w", err)
	}
	info, err := os.Lstat(c.KnownHosts)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("backup requires a nonempty known_hosts pin file")
	}
	return nil
}

// CheckCustodyAbsent catches the standard recovery identity file copied onto
// the hub. Enrollment also rejects declaring the hub as the key custodian.
func CheckCustodyAbsent(dir string) error {
	_, err := os.Lstat(filepath.Join(dir, RecoveryIdentityFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("backup recovery private key is on the hub; move it to the separate recovery computer and reenroll")
}

// Configure writes local public settings after checking custody and SSH pins.
func Configure(dir string, c TransferConfig) error {
	if err := c.Validate(dir); err != nil {
		return err
	}
	return writeAtomicJSON(dir, ConfigFile, c)
}

// ReadConfig reads the configured daily backup for this machine.
func ReadConfig(dir string) (TransferConfig, error) {
	var c TransferConfig
	if err := readSmallJSON(filepath.Join(dir, ConfigFile), 64<<10, &c); err != nil {
		return c, err
	}
	return c, c.Validate(dir)
}

// LoadStatus reads local backup health evidence without contacting the peer.
func LoadStatus(dir string) (Status, error) {
	var status Status
	err := readSmallJSON(filepath.Join(dir, StatusFile), 64<<10, &status)
	return status, err
}

// Status keeps the most recent successful transfer through later failures.
type Status struct {
	Attempt    time.Time      `json:"attempt"`
	LastGood   time.Time      `json:"last_good"`
	Error      string         `json:"error,omitempty"`
	Stored     *StoredArchive `json:"stored,omitempty"`
	Storage    string         `json:"storage,omitempty"`
	Signer     string         `json:"signer,omitempty"`
	SkipReason string         `json:"skip_reason,omitempty"`
	CutSerial  uint64         `json:"cut_serial,omitempty"`
}

func writeAtomicJSON(dir, name string, value any) error {
	temp, err := os.CreateTemp(dir, ".backup-record-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	err = json.NewEncoder(temp).Encode(value)
	if err == nil {
		err = temp.Sync()
	}
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return SyncDir(dir)
}

// RunBackup captures a fresh archive for an explicit run. Calendar jobs may
// reuse their pending upload and skip after a verified copy for the UTC day.
func RunBackup(ctx context.Context, dir string, scheduled bool) (Status, error) {
	cfg, err := boardconfig.Load(dir)
	trusted := clocktrust.Trusted() || (err == nil && cfg.Clock.TrustsSystem())
	return runBackupAt(ctx, dir, scheduled, time.Now().UTC(), trusted)
}

func runBackupAt(ctx context.Context, dir string, scheduled bool, now time.Time, trusted bool) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	if err := localtransport.CheckDir(dir, false); err != nil {
		return Status{}, err
	}
	unlock, err := lockDaily(dir)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	status, err := LoadStatus(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Status{}, err
	}
	work := filepath.Join(dir, ".backup-work")
	config, runErr := ReadConfig(dir)
	if runErr == nil && scheduled && trusted && alreadyStoredToday(status, config.Enrollment, now) {
		status.SkipReason = "a verified archive is already stored for this UTC day"
		return status, nil
	}
	status.SkipReason = ""
	status.Attempt = now
	if runErr == nil {
		var receipt Receipt
		var stored StoredArchive
		day := ""
		if trusted {
			day = now.Format(time.DateOnly)
		}
		receipt, stored, runErr = runBackup(ctx, dir, work, day, config, scheduled)
		if runErr == nil {
			status.Error = ""
			status.LastGood = receipt.Cut.At
			status.Stored = &stored
			status.Storage = config.Enrollment.Storage
			status.Signer = config.Enrollment.Signer
			status.CutSerial = receipt.Cut.Serial
		}
	}
	if runErr != nil {
		message := runErr.Error()
		status.Error = message[:min(len(message), 4096)]
	}
	if err := writeAtomicJSON(dir, StatusFile, status); err != nil {
		return status, errors.Join(runErr, err)
	}
	if runErr == nil {
		_ = os.RemoveAll(work)
	}
	return status, runErr
}

func alreadyStoredToday(status Status, enrollment Enrollment, now time.Time) bool {
	return status.Stored != nil && status.Stored.Day == now.Format(time.DateOnly) &&
		status.Error == "" && status.Storage == enrollment.Storage && status.Signer == enrollment.Signer
}

type pendingUpload struct {
	Day        string     `json:"day"`
	Scheduled  bool       `json:"scheduled"`
	Enrollment Enrollment `json:"enrollment"`
	Receipt    Receipt    `json:"receipt"`
}

func runBackup(
	ctx context.Context, dir, work, day string, config TransferConfig, scheduled bool,
) (Receipt, StoredArchive, error) {
	archive := filepath.Join(work, "verified.age")
	pendingPath := filepath.Join(work, "pending.json")
	var pending pendingUpload
	if !scheduled || !usablePendingUpload(work, pendingPath, archive, day, config.Enrollment, &pending) {
		if err := prepareDailyWork(work); err != nil {
			return Receipt{}, StoredArchive{}, err
		}
		receipt, err := Export(ctx, dir, archive, config.Enrollment)
		if err != nil {
			return Receipt{}, StoredArchive{}, err
		}
		pending = pendingUpload{Day: day, Scheduled: scheduled, Enrollment: config.Enrollment, Receipt: receipt}
		if err := writeAtomicJSON(work, "pending.json", pending); err != nil {
			return Receipt{}, StoredArchive{}, err
		}
	}
	stored, err := config.upload(ctx, archive, pending.Receipt)
	return pending.Receipt, stored, err
}

func usablePendingUpload(work, pendingPath, archive, day string, enrollment Enrollment, pending *pendingUpload) bool {
	if localtransport.CheckDir(work, false) != nil || readSmallJSON(pendingPath, 64<<10, pending) != nil ||
		!pending.Scheduled || pending.Day != day || pending.Enrollment != enrollment ||
		VerifyReceipt(pending.Receipt, enrollment.Signer) != nil {
		return false
	}
	info, err := os.Lstat(archive)
	return err == nil && info.Mode().IsRegular() && info.Size() == pending.Receipt.Bytes
}

func prepareDailyWork(work string) error {
	if err := localtransport.CheckDir(work, false); err == nil {
		if err := os.RemoveAll(work); err != nil {
			return err
		}
	} else if _, err := os.Lstat(work); !errors.Is(err, os.ErrNotExist) {
		return errors.New("backup work directory is not a private directory owned by the board user")
	}
	return os.Mkdir(work, 0o700)
}

func (c TransferConfig) upload(ctx context.Context, archive string, receipt Receipt) (StoredArchive, error) {
	f, err := os.Open(archive) // #nosec G304 -- verified archive in the private spool
	if err != nil {
		return StoredArchive{}, err
	}
	defer func() { _ = f.Close() }()
	reply, err := c.exchange(ctx, receiverRequest{
		Action: "add", Storage: c.Enrollment.Storage, Receipt: &receipt,
	}, f)
	if err != nil {
		return StoredArchive{}, err
	}
	if reply.Stored == nil || reply.Stored.Bytes != receipt.Bytes || reply.Stored.SHA256 != receipt.SHA256 {
		return StoredArchive{}, errors.New("receiver did not confirm the verified ciphertext")
	}
	return *reply.Stored, nil
}

// ListRemote lists the published archives through the same forced command.
func (c TransferConfig) ListRemote(ctx context.Context) ([]StoredArchive, error) {
	reply, err := c.exchange(ctx, receiverRequest{Action: "list", Storage: c.Enrollment.Storage}, strings.NewReader(""))
	return reply.Archives, err
}

func (c TransferConfig) exchange(
	ctx context.Context, request receiverRequest, payload io.Reader,
) (receiverReply, error) {
	var header bytes.Buffer
	if err := json.NewEncoder(&header).Encode(request); err != nil {
		return receiverReply{}, err
	}
	cmd := procexec.Command(ctx, "ssh",
		"-F", "/dev/null", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
		"-o", "ClearAllForwardings=yes", "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3",
		"-o", "UserKnownHostsFile="+strconv.Quote(c.KnownHosts), "-i", c.SSHKey, "-p", strconv.Itoa(c.Port),
		"--", c.Host, "dibs-backup")
	cmd.Stdin = io.MultiReader(&header, payload)
	stdout := new(receiverOutput)
	stderr := new(receiverOutput)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return receiverReply{}, fmt.Errorf("SSH backup receiver failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var response receiverReply
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		return receiverReply{}, errors.New("SSH backup receiver did not return a valid receipt")
	}
	return response, nil
}

type receiverOutput struct{ bytes.Buffer }

func (b *receiverOutput) Write(p []byte) (int, error) {
	room := max(0, 64<<10-b.Len())
	_, _ = b.Buffer.Write(p[:min(room, len(p))])
	return len(p), nil
}
