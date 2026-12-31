// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

const cliFixtureRootEnv = "DIBS_TEST_CLI_FIXTURE_ROOT"
const cliScratchBaseEnv = "DIBS_TEST_CLI_SCRATCH_BASE"

var (
	operatorHomeForTest  = os.Getenv("HOME")
	inheritedFixtureRoot = os.Getenv(cliFixtureRootEnv)
	defaultTestDaemon    string
	serviceFixtureRoot   string
	serviceFixtureSource string
	serviceFixtureOnce   sync.Once
	serviceFixtureBytes  []byte
	serviceFixtureErr    error
	serviceAppOnce       sync.Once
	serviceAppTemplate   string
	serviceAppErr        error
)

func isolateCLIServiceHome(root string) {
	systemLaunchDaemons = filepath.Join(root, "system-launch-daemons")
	readSystemServiceJob = func(string, time.Duration) ([]byte, error) { return nil, errAppServiceNotLoaded }
	serviceFixtureRoot = root
	serviceFixtureSource, _ = os.Getwd()
	if err := os.Setenv(cliFixtureRootEnv, root); err != nil {
		panic(err)
	}
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		if os.Getenv("DIBS_TEST_APP_SERVICE_HELPER") != "1" || !fixtureServicePath(cmd.Path) ||
			!fixtureServicePath(os.Getenv("DIBS_TEST_APP_SERVICE_STATE")) {
			panic(fmt.Sprintf("unfaked app service command in CLI test: %s", cmd.Path))
		}
		return cmd.CombinedOutput()
	}
	privateDir := fixtureServicePath(os.Getenv("DIBS_DIR"))
	if fixtureServicePath(os.Getenv("HOME")) && privateDir {
		return // a nested fixture already supplied its isolated identity and board
	}

	// Keep Go's existing caches available when nested build fixtures change HOME.
	if goPath, lookupErr := exec.LookPath("go"); lookupErr == nil && operatorHomeForTest != "" {
		for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
			if os.Getenv(key) != "" {
				continue
			}
			out, runErr := exec.Command(goPath, "env", key).Output()
			if runErr != nil {
				panic(runErr)
			}
			if err := os.Setenv(key, strings.TrimSpace(string(out))); err != nil {
				panic(err)
			}
		}
	}
	home, bin := filepath.Join(root, "home"), filepath.Join(root, "bin")
	if err := os.MkdirAll(home, 0o700); err != nil {
		panic(err)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		panic(err)
	}
	defaultTestDaemon = filepath.Join(bin, "dibd")
	if err := os.WriteFile(defaultTestDaemon, nil, 0o700); err != nil {
		panic(err)
	}
	settings := map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config")}
	if !privateDir {
		settings["DIBS_DIR"] = filepath.Join(home, "board")
		settings["DIBS_ADDR"] = "http://127.0.0.1:1"
		settings["PATH"] = bin + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	for key, value := range settings {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
}

func fixtureServicePath(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	// A CLI test and a re-executed helper can each have a private scratch
	// directory outside TMPDIR to fit the Unix socket address limit.
	for _, base := range []string{serviceFixtureRoot, inheritedFixtureRoot, os.TempDir()} {
		if !filepath.IsAbs(base) {
			continue
		}
		root, err := filepath.EvalSymlinks(base)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(root, canonical); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func TestServiceLookupsStayInsideTheTestHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == operatorHomeForTest || !fixtureServicePath(home) {
		t.Fatal("service tests resolved the operator's real home")
	}
	pin, err := paths.ServiceConfigPath()
	if err != nil || pin != filepath.Join(home, "Library", "Application Support", "org.agenxy.dibs", "service.toml") {
		t.Fatalf("service pin escaped isolated home: %s %v", pin, err)
	}
	daemon, err := daemonPath()
	if err != nil || daemon != defaultTestDaemon {
		t.Fatalf("installed daemon lookup escaped isolated fixture: %s %v", daemon, err)
	}
	unit, _ := unitDaemon()
	if unit != "" {
		rel, err := filepath.Rel(home, unit)
		if err != nil || !filepath.IsLocal(rel) {
			t.Fatal("service unit escaped isolated home:", unit)
		}
	}
}

// ServiceManagement is a native external helper, not Go code under test. Use
// an uninstrumented fixture process so each status call does not inherit the
// Go race runtime's one-second exit delay. The CLI and its transaction driver
// remain race-instrumented; no gate or race detector option is changed.
func serviceFixtureImage(t *testing.T) ([]byte, error) {
	t.Helper()
	serviceFixtureOnce.Do(func() {
		image := filepath.Join(serviceFixtureRoot, "app-service-fixture")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		cmd := procexec.Command(ctx, "go", "test", "-c", "-race=false", "-o", image, ".")
		cmd.Dir = serviceFixtureSource
		output, err := cmd.CombinedOutput()
		if err != nil {
			serviceFixtureErr = fmt.Errorf("build external service fixture: %w: %s", err, output)
			return
		}
		serviceFixtureBytes, serviceFixtureErr = os.ReadFile(image)
	})
	return serviceFixtureBytes, serviceFixtureErr
}

// Only for an external native/CLI double. Drivers which execute Dibs code keep
// the current race-instrumented test image. Reusing the existing native image
// avoids one race-runtime exit delay per fake OS helper invocation.
func writeNativeFixtureHelper(t *testing.T, path string) {
	t.Helper()
	image, err := serviceFixtureImage(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, image, 0o700); err != nil {
		t.Fatal(err)
	}
	testexec.PrepareExecutable(t, exec.Command(path, "--dibs-test-prepare")) // #nosec G204 -- private external double
}

// Signing is setup, not the behavior exercised by each lifecycle case. Build
// one pristine signed app, then copy its files into each private fixture. Never
// hard-link writable test images: a stale-code case must not change its peers.
func serviceFixtureApp(t *testing.T) (string, error) {
	t.Helper()
	serviceAppOnce.Do(func() {
		image, err := serviceFixtureImage(t)
		if err != nil {
			serviceAppErr = err
			return
		}
		serviceAppTemplate = filepath.Join(serviceFixtureRoot, "signed-template", "Dibs.app")
		macos := filepath.Join(serviceAppTemplate, "Contents", "MacOS")
		if err := os.MkdirAll(macos, 0o700); err != nil {
			serviceAppErr = err
			return
		}
		for _, name := range []string{"dibd", "dibs-notify"} {
			if err := os.WriteFile(filepath.Join(macos, name), image, 0o700); err != nil {
				serviceAppErr = err
				return
			}
		}
		plist := `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>org.agenxy.dibs.service-test</string><key>CFBundleExecutable</key><string>dibs-notify</string><key>CFBundlePackageType</key><string>APPL</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(serviceAppTemplate, "Contents", "Info.plist"), []byte(plist), 0o600); err != nil {
			serviceAppErr = err
			return
		}
		service := filepath.Join(serviceAppTemplate, appServiceRelative)
		if err := os.MkdirAll(filepath.Dir(service), 0o700); err != nil {
			serviceAppErr = err
			return
		}
		if err := os.WriteFile(service, []byte(fixtureAppServicePlist), 0o600); err != nil {
			serviceAppErr = err
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		for _, at := range []string{filepath.Join(macos, "dibd"), serviceAppTemplate} {
			if out, err := procexec.Command(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", at).CombinedOutput(); err != nil {
				serviceAppErr = fmt.Errorf("sign external service fixture: %w: %s", err, out)
				return
			}
		}
	})
	return serviceAppTemplate, serviceAppErr
}

func TestAppServiceExecutorRefusesUnfakedHelpers(t *testing.T) {
	t.Setenv("DIBS_TEST_APP_SERVICE_HELPER", "")
	defer func() {
		if recover() == nil {
			t.Fatal("an unfaked app service command reached external execution")
		}
	}()
	_, _ = executeAppServiceCommand(exec.Command("/nonexistent/unfaked-app-service"))
}
