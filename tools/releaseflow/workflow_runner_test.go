// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestPortableReleaseJobsUseLinux(t *testing.T) {
	for _, job := range []struct{ path, name string }{
		{workflowPath, "candidate-source"},
		{workflowPath, "cask"},
		{workflowPath, "cask-key-diagnose"},
		{proofWorkflow, "proof-check"},
	} {
		t.Run(job.name, func(t *testing.T) {
			body, err := os.ReadFile("../../" + job.path)
			if err != nil {
				t.Fatal(err)
			}
			pins, err := workflowSetupPins(string(body), job.name)
			if err != nil || pins["runner"] != "ubuntu-latest" {
				t.Fatalf("portable job must not wait for macOS: runner=%q err=%v", pins["runner"], err)
			}
		})
	}
}

func TestNativeReleaseJobsKeepMacOS(t *testing.T) {
	for _, job := range []struct{ path, name string }{
		{workflowPath, "preflight"},
		{workflowPath, "release"},
		{publicationWorkflow, "full-publication"},
		{".github/workflows/candidate-install.yml", "artifacts"},
		{".github/workflows/ci.yml", "gate"},
	} {
		body, err := os.ReadFile("../../" + job.path)
		if err != nil {
			t.Fatal(err)
		}
		_, block, found := strings.Cut(string(body), "\n  "+job.name+":\n")
		if next := workflowJobStart.FindStringIndex(block); next != nil {
			block = block[:next[0]]
		}
		if !found || !strings.Contains("\n"+block, "\n    runs-on: macos-latest\n") {
			t.Fatalf("native job %s must retain macOS", job.name)
		}
	}
}

func TestCaskWorkflowInstallsPinnedGitHubHostBeforePush(t *testing.T) {
	body, err := os.ReadFile("../../" + workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(body), "\n  cask:\n")
	end := strings.Index(string(body), "\n  cask-key-diagnose:\n")
	if start < 0 || end <= start {
		t.Fatal("cask job missing")
	}
	job := string(body[start:end])
	install := strings.Index(job, `run: install -D -m 600 .github/github_known_hosts "$HOME/.ssh/known_hosts"`)
	push := strings.Index(job, "run: go run ./tools/releaseflow -phase cask\n")
	if install < 0 || push <= install {
		t.Fatal("strict SSH push needs pinned known_hosts installed first")
	}
	data, err := os.ReadFile("../../.github/github_known_hosts")
	if err != nil {
		t.Fatal(err)
	}
	marker, hosts, key, _, rest, err := ssh.ParseKnownHosts(data)
	if err != nil || marker != "" || len(hosts) != 1 || hosts[0] != "github.com" || len(rest) != 0 {
		t.Fatalf("expected exactly the reviewed GitHub host key: %v", err)
	}
	if ssh.FingerprintSHA256(key) != "SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU" {
		t.Fatal("GitHub host key differs from the reviewed published fingerprint")
	}
}

// Enter the real validate phase with only network/verifier verdicts stubbed.
// Darwin archives are opaque signed bytes here, not executables to inspect.
func TestCandidateValidationNeedsOnlyPortableVerification(t *testing.T) {
	c := fixture(t)
	c.phase = "validate"
	run := withPublicationFixture(t, &c, func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		if name != "git" {
			t.Fatalf("validation attempted nonportable or build command: %s %v", name, args)
		}
		return command(ctx, env, name, args...)
	})
	var verified int
	if err := execute(context.Background(), c, func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		if name == "cosign" {
			verified++
		}
		return run(ctx, env, name, args...)
	}); err != nil {
		t.Fatal(err)
	}
	if verified != 2 {
		t.Fatalf("validation did not verify both receipt and payload: %d", verified)
	}
	if _, err := os.Stat("dist"); !os.IsNotExist(err) {
		t.Fatalf("read-only validation created a build stage: %v", err)
	}
}
