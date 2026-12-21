// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
)

type (
	auditTarget struct {
		Name, Path string
		Directory  bool
	}
	auditPlan struct {
		User               string
		UID, Primary, Join int
		PrimaryTLS         bool
		CAHash             string
		Targets            []auditTarget
	}
)

type receipt struct {
	Version        int    `json:"version"`
	OwnerUID       int    `json:"owner_uid"`
	User           string `json:"limited_user"`
	UID            int    `json:"limited_uid"`
	Primary, Join  int
	PathListSHA256 string    `json:"path_list_sha256"`
	PlanSHA256     string    `json:"plan_sha256"`
	Created        time.Time `json:"created_at"`
}

func digest(v []byte) string         { sum := sha256.Sum256(v); return hex.EncodeToString(sum[:]) }
func (p auditPlan) pathHash() string { b, _ := json.Marshal(p.Targets); return digest(b) }
func (p auditPlan) hash() string     { b, _ := json.Marshal(p); return digest(b) }

func (p *auditPlan) bindCA(path string) error {
	if p.User == "" || strings.HasPrefix(p.User, "-") || !filepath.IsAbs(path) {
		return errors.New("invalid user or CA path")
	}
	for _, target := range p.Targets {
		if !filepath.IsAbs(target.Path) || filepath.Clean(target.Path) != target.Path {
			return errors.New("require canonical absolute paths")
		}
	}
	// #nosec G304,G703 -- explicitly supplied PUBLIC CA, never a private key.
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !x509.NewCertPool().AppendCertsFromPEM(b) {
		return errors.New("invalid public CA")
	}
	p.CAHash = digest(b)
	return nil
}

func ownerAudit(out io.Writer, plan auditPlan, path string) int {
	rows := []result{{
		"owner UID", "run as the non-root board owner, with separate sudo query authority",
		os.Getuid() == os.Geteuid() && os.Getuid() != 0 && os.Getuid() != plan.UID,
	}}
	for _, target := range plan.Targets {
		err := localtransport.PrivateFile(target.Path, false)
		if target.Directory {
			err = localtransport.CheckDir(target.Path, false)
		}
		rows = append(rows, result{target.Name, "require existing target, correct type, owner-only mode and ACL", err == nil})
	}
	uid, uidErr := accountID(plan.User)
	rows = append(rows, result{
		"limited identity", "system account must match requested UID", uidErr == nil && uid == plan.UID,
	})
	groups, groupsErr := policyCommand("/usr/bin/id", "-Gn", plan.User)
	rows = append(rows, result{
		"limited groups", "system groups must exclude admin, wheel and sudo",
		groupsErr == nil && !slices.Contains(strings.Fields(string(groups)), "admin") &&
			!slices.Contains(strings.Fields(string(groups)), "wheel") &&
			!slices.Contains(strings.Fields(string(groups)), "sudo"),
	})
	policy, policyErr := policyCommand("/usr/bin/sudo", "-n", "-l", "-U", plan.User)
	rows = append(rows, ownerSudoResult(plan.User, policy, policyErr))
	if report(out, rows) != 0 {
		return 1
	}
	r := receipt{
		Version: 1, OwnerUID: os.Getuid(), User: plan.User, UID: plan.UID, Primary: plan.Primary, Join: plan.Join,
		PathListSHA256: plan.pathHash(), PlanSHA256: plan.hash(), Created: time.Now().UTC(),
	}
	if err := writeReceipt(path, r); err != nil {
		_, _ = fmt.Fprintln(out, "FAIL receipt publication:", err)
		return 1
	}
	b, err := os.ReadFile(path) // #nosec G304,G703 -- newly published public receipt.
	if err != nil {
		return 1
	}
	_, err = fmt.Fprintln(out, "PASS owner receipt: SHA256="+digest(b)+
		"; convey via trusted job configuration; expires in 15 minutes")
	if err != nil {
		return 1
	}
	return 0
}

func policyCommand(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Fixed system executable, no shell; account is an argv value, not code.
	// #nosec G204 -- callers select only /usr/bin/id and /usr/bin/sudo.
	cmd := procexec.Command(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	data, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return data, err
}

func accountID(name string) (int, error) {
	data, err := policyCommand("/usr/bin/id", "-u", name)
	if err != nil {
		return -1, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

func ownerSudoResult(user string, data []byte, err error) result {
	// macOS returns EXIT0 for this explicit denial when queried by an admin.
	// No generic password/command failure can count as that statement.
	denied := strings.Contains(string(data), "User "+user+" is not allowed to run sudo") ||
		strings.Contains(string(data), "User "+user+" may not run sudo")
	return result{
		"owner sudo policy", "privileged query must explicitly deny ALL sudo to the named limited user", err == nil && denied,
	}
}

func writeReceipt(path string, r receipt) error {
	if err := receiptParent(path, r.OwnerUID); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	// This is PUBLIC metadata, deliberately readable by the limited job.
	// Never overwrite an old receipt, follow a link or store any secret here.
	// #nosec G304,G703,G302 -- explicit operator output, public receipt, exclusive create.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	_, werr := f.Write(b)
	err = errors.Join(werr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return nil
}

func receiptParent(path string, owner int) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("receipt requires a canonical absolute path")
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		uid, err := fileUID(info)
		if err != nil || !info.IsDir() || (uid != 0 && uid != owner) {
			return errors.New("receipt ancestors must be real root/owner directories")
		}
		if info.Mode().Perm()&0o022 != 0 && (uid != 0 || info.Mode()&os.ModeSticky == 0) {
			return errors.New("receipt ancestor is writable by another account")
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

func verifyReceipt(path, expectedHash string, plan auditPlan, now time.Time) error {
	r, err := readOwnerReceipt(path, expectedHash, plan.UID)
	if err != nil {
		return err
	}
	if !r.matches(plan) {
		return errors.New("owner receipt does not match exact user, UID, paths, ports, transport and CA")
	}
	if r.Created.IsZero() || now.Before(r.Created) || now.Sub(r.Created) > 15*time.Minute {
		return errors.New("owner receipt is stale; rerun owner preflight")
	}
	return nil
}

func (r receipt) matches(plan auditPlan) bool {
	return r.Version == 1 && r.User == plan.User && r.UID == plan.UID &&
		r.Primary == plan.Primary && r.Join == plan.Join &&
		r.PlanSHA256 == plan.hash() && r.PathListSHA256 == plan.pathHash()
}

func readOwnerReceipt(path, expectedHash string, limitedUID int) (receipt, error) {
	var r receipt
	// No contents other than bounded public receipt JSON are ever read here.
	info, err := os.Lstat(path)
	if err != nil {
		return r, errors.New("missing or unreadable owner receipt")
	}
	owner, err := fileUID(info)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || owner == limitedUID {
		return r, errors.New("receipt is not an owner-controlled regular file")
	}
	if err := receiptParent(path, owner); err != nil {
		return r, err
	}
	// #nosec G304,G703 -- verified owner-controlled public receipt path.
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return r, errors.New("receipt changed while opening")
	}
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(b) > 8192 || digest(b) != expectedHash {
		return r, errors.New("receipt digest missing or differs from trusted owner handoff")
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, errors.New("invalid owner receipt")
	}
	if r.OwnerUID != owner {
		return r, errors.New("receipt file owner differs from its claimed owner")
	}
	return r, nil
}
