// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/agenxy/dibs/internal/privatelog"
)

type fileKind uint8

const (
	control fileKind = iota + 1
	ledgerFile
	retainedBlobs
	filteredNonces
	omitted
	operatorFile
	softwareRollback
	operatorArtifact
)

type fileClass struct {
	kind   fileKind
	reason string
}

// dataFiles is the backup inventory at the data-directory root. Derived
// copies are excluded, even when their underlying data is durable elsewhere.
var dataFiles = map[string]fileClass{
	"ledger.jsonl":                   {ledgerFile, "committed ledger prefix"},
	"snapshot.dibs":                  {ledgerFile, "boot replay anchor"},
	"blobs":                          {retainedBlobs, "only objects in the cut's retained registry"},
	"node_id":                        {control, "board identity"},
	"key":                            {control, "board data encryption key"},
	"local.secret":                   {control, "local board authentication"},
	"dibs.toml":                      {control, "board settings"},
	"overrides.json":                 {control, "operator overrides"},
	"admin.hash":                     {control, "administrator verifier"},
	"invites.json":                   {control, "invitation state"},
	"invites.lock":                   {omitted, "invitation writer lock"},
	"roles.pinned":                   {control, "manual role pin"},
	"coordinator.claim":              {control, "coordinator claim authority"},
	"tls-ca.pem":                     {control, "board TLS trust root"},
	"tls-ca-key.pem":                 {control, "board TLS issuer key"},
	"tls-cert.pem":                   {control, "board TLS leaf"},
	"tls-key.pem":                    {control, "board TLS leaf key"},
	"tls-join-cert.pem":              {control, "joined-host leaf"},
	"tls-join-key.pem":               {control, "joined-host leaf key"},
	"guest-ca.pem":                   {control, "guest trust root"},
	"guest-ca-key.pem":               {control, "guest issuer key"},
	"machine":                        {control, "source identity for relocation"},
	servingBuildFile:                 {control, "last admitted reader build"},
	"host_id":                        {control, "source host binding"},
	"supgang_node_id":                {control, "source host binding"},
	"supgang_node_id.pending":        {control, "pending host identity evidence"},
	"ledger_host_machine":            {control, "original ledger alias placement"},
	"departed_host_ids":              {control, "departed host fences"},
	"reattach-hints.json":            {control, "recovery hints"},
	"scorer-advisories.json":         {control, "existing advisory receipts"},
	"wake-receipts.json":             {control, "accepted wake receipts"},
	"human-posting-receipts.json":    {control, "accepted human notification receipts"},
	"human-posting-epoch.json":       {control, "human notification recovery epoch"},
	"human-keys.json":                {control, "enrolled human presenters"},
	"host-human-keys.json":           {control, "enrolled joined-host presenters"},
	"link-identity.pem":              {control, "board link identity, whose key pin linked boards trust"},
	"harness-session-nonces-v1.json": {filteredNonces, "live mailbox recovery and corresponding scoped ownership"},
	"harness-nonces.json":            {filteredNonces, "live mailbox recovery on legacy bridges"},
	"lock":                           {omitted, "running process lock"},
	"dibd.sock":                      {omitted, "running process socket"},
	"dibd.log":                       {omitted, "regenerable log"},
	"host-bridge.log":                {omitted, "regenerable log"},
	"out":                            {omitted, "materialized plaintext copies"},
	"acme-cache":                     {omitted, "issuer cache can be recreated on the destination"},
	"queued-wakes":                   {omitted, "host app queue markers"},
	"app-opens":                      {omitted, "host app observations"},
	"background-pair.lock":           {omitted, "transient host lock"},
	"client-version-notices":         {omitted, "regenerable local warning status"},
	"ipc-directory-tightening.json":  {omitted, "local directory adjustment notice"},
	"host-human.key":                 {omitted, "private key for this machine's presenter"},
	"human-relay.key":                {omitted, "handle for this Mac's relay key"},
	"human-relay.json":               {omitted, "this Mac's relay enrollment"},
	"bridge-principals":              {omitted, "leases of running bridges, republished on their next request"},
	"trusted-certs.pem":              {omitted, "client-side trust cache"},
	"host.credential":                {omitted, "client-side host authentication"},
	"service.credential":             {omitted, "client-side service authentication"},
	"relocated-hub.json":             {omitted, "fenced source, never captured from a running hub"},
	"relocation-pending.json":        {omitted, "incomplete relocation, never captured from a running hub"},
	"backup-manifest.json":           {omitted, "regenerated from the new capture"},
	"backup-restore.json":            {omitted, "cold restore marker, never captured from a running hub"},
	"backup-recipient.json":          {omitted, "enrollment belongs to the active hub"},
	"backup-config.json":             {omitted, "job configuration belongs to the active hub"},
	"backup-status.json":             {omitted, "job health belongs to the active hub"},
	"backup-recovery.agekey":         {omitted, "key custody must stay on a third computer"},
	"backup.log":                     {omitted, "daily backup supervisor log"},
	"bridge-outage.json":             {omitted, "local notification attempt receipt"},
	".bridge-outage.lock":            {omitted, "local notification receipt writer lock"},
	".backup-run.lock":               {omitted, "backup scheduler lock"},
	".backup-work":                   {omitted, "private temporary daily spool"},

	"backup-signing.key":              {omitted, "hub-only backup receipt signer"},
	"claude-plugin-notice.json":       {omitted, "local plugin drift notification receipt"},
	"codex-hook-approval-notice.json": {omitted, "local hook approval notification receipt"},
	"cli-admin.session":               {omitted, "this user's short-lived CLI admin session"},
	"guest-release.json":              {omitted, "cached release metadata rebuilt by selfupdate"},
	"notifier.lock":                   {omitted, "local notifier lifetime process lock"},
	"resolved_host_id":                {operatorFile, "observed local profile artifact with no writer in this source"},
	"resolved_origin":                 {operatorFile, "observed local profile artifact with no writer in this source"},
	"queued-wakes-aside":              {operatorFile, "retained local queue diagnostics"},
	"dibd-manual.log":                 {operatorFile, "local daemon log"},

	".nonces-scoped-pending": {omitted, "in-flight credential replacement"},
	".nonces-legacy-pending": {omitted, "in-flight credential replacement"},
	"rollback":               {softwareRollback, "old binaries and release assets"},
}

var operatorPrefixes = []string{"dibs.toml.bak-", "solis-forward."}

var dataPrefixes = map[string]string{
	"recovery-cache-before-retirement-": "private unfiltered recovery undo copy, retained for its operator",
	".incident-floor-":                  "interrupted protected genesis publication",
	".bridge-outage-":                   "local notification receipt publication temporary",
	"notification-receipt-":             "private temporary reply socket directory",
	".client-drift-":                    "in-flight client drift receipt replacement",
	".guest-release-":                   "in-flight release cache replacement",
	".host-human-key-":                  "in-flight presenter key replacement",
	".invites-":                         "in-flight invitation replacement",
	".ipc-directory-":                   "in-flight directory adjustment notice",
	".link-identity-":                   "in-flight board link identity replacement",
	".profile-credential-":              "in-flight client credential replacement",
	".dibs.toml.retired-":               "in-flight settings replacement",
	".ledger-":                          "in-flight ledger replacement",
	".snapshot-":                        "in-flight snapshot replacement",
	".dibs-age-":                        "in-flight encrypted output",
	".dibs-verified-":                   "legacy in-flight backup verification",
	"dibd.fallback-":                    "private daemon fallback log",
	"host-bridge.fallback-":             "private host bridge fallback log",
	"backup.fallback-":                  "private daily backup supervisor fallback log",
	".backup-record-":                   "private configuration publication temporary",
	".dibs-restore-":                    "in-flight restore staging",
	".relocation-":                      "in-flight relocation metadata",
	".relocated-hub-":                   "in-flight relocation metadata",
	".service-":                         "in-flight local service metadata",
	"dibs.toml.before-":                 "old local settings",
}

// IsSoftwareRollback reports whether a top-level basename names retained
// program copies. Other backup exclusions can contain sensitive data and
// should not be skipped by a private-data audit.
func IsSoftwareRollback(name string) bool {
	class, ok := classification(name)
	return ok && class.kind == softwareRollback
}

// IsOperatorArtifact names retained user copies of Dibs launchd configuration,
// not private state. Other operator files, including logs and settings backups,
// can contain credentials and must retain strict private-data checks.
func IsOperatorArtifact(name string) bool {
	class, ok := classification(name)
	return ok && class.kind == operatorArtifact
}

func operatorPlistCopy(name string) bool {
	return strings.HasPrefix(name, "org.agenxy.dibs.plist.") ||
		strings.HasPrefix(name, "org.agenxy.dibs-bridge-") && strings.Contains(name, ".plist.")
}

func classification(name string) (fileClass, bool) {
	if class, ok := dataFiles[name]; ok {
		return class, true
	}
	if slices.Contains(privatelog.ManagedLogNames(), name) {
		return fileClass{omitted, "regenerable service log"}, true
	}
	if strings.HasPrefix(name, "rollback-") || strings.HasPrefix(name, ".rollback-") {
		return fileClass{softwareRollback, "old binaries and release assets"}, true
	}
	if operatorPlistCopy(name) {
		return fileClass{operatorArtifact, "operator-retained launchd configuration copy"}, true
	}
	for prefix, reason := range dataPrefixes {
		if strings.HasPrefix(name, prefix) {
			return fileClass{omitted, reason}, true
		}
	}
	for _, prefix := range operatorPrefixes {
		if strings.HasPrefix(name, prefix) {
			return fileClass{operatorFile, "local operator file"}, true
		}
	}
	if reason := numericTemporaryReason(name); reason != "" {
		return fileClass{omitted, reason}, true
	}
	for suffix, reason := range map[string]string{".lock": "writer lock", ".tmp": "in-flight replacement"} {
		base, ok := strings.CutSuffix(name, suffix)
		if _, known := dataFiles[base]; ok && known {
			return fileClass{omitted, reason}, true
		}
	}
	if name == "harness-nonces.json.scope.lock" {
		return fileClass{omitted, "credential writer lock"}, true
	}
	return fileClass{}, false
}

func numericTemporaryReason(name string) string {
	for _, temporary := range []struct{ prefix, reason string }{
		{StagePrefix, "private in-flight backup staging"},
		{".nonces-", "abandoned credential staging"},
		{privatelog.RotationTempPrefix, "private in-flight service log rotation"},
	} {
		if NumericTemp(name, temporary.prefix) {
			return temporary.reason
		}
	}
	return ""
}

// NumericTemp identifies one numeric os.CreateTemp/os.MkdirTemp filename.
func NumericTemp(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
		return false
	}
	_, err := strconv.ParseUint(suffix, 10, 64)
	return err == nil
}

// Inventory reports counts and a small, bounded sample of unclassified names.
// Operator files are counted separately to avoid routine backup warnings.
type Inventory struct {
	Unknown  int
	Sample   []string
	Operator int
}

const inventorySampleSize = 8

// InspectInventory reads names only, including when thousands of files are present.
func InspectInventory(dir string, declared ...string) (Inventory, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Inventory{}, err
	}
	var result Inventory
	for _, entry := range entries {
		name := entry.Name()
		if class, ok := classification(name); ok {
			if class.kind == operatorFile || class.kind == operatorArtifact {
				result.Operator++
			}
			continue
		}
		if slices.Contains(declared, name) {
			continue
		}
		result.Unknown++
		if len(result.Sample) < inventorySampleSize {
			result.Sample = append(result.Sample, name)
		}
	}
	return result, nil
}
