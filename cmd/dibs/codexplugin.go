// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/plugins"
	"github.com/agenxy/dibs/internal/procexec"
)

const codexPluginHelp = `dibs codex-plugin install [--dry-run] [--codex PATH]

Installs this binary's embedded Codex plugin through Codex's plugin installer.
It preserves an existing verified dibs@dibs root when only the tool schema
changes. No network fetch or running app is needed.
An explicit source for another root is preserved and refused: Codex would
replace the installed plugin from that source on its next sync. The error
prints how to remove that source if you choose this binary's plugin instead.

New chats and genuine app refreshes can load the changed definition. Running
chats keep their existing tool list until they end or the app refreshes it.
Unchanged contents skip reinstallation. A verified refresh can preserve prior
approval for unchanged hooks with matching MCP wiring. The installer reports
hooks that still need review with dibs codex-hooks --trust or Codex /hooks.

  --dry-run     print the version and installer command; change nothing
  --codex PATH  use this Codex executable instead of the discovered one
`

const codexPluginRepair = "dibs codex-plugin install"

// Executable discovery is an impure input; fixtures replace it before entering
// the real command/upgrade path so no test can reach the operator's installer.
var codexPluginExecutable = discoverCodexPluginExecutable

func discoverCodexPluginExecutable() string {
	return codexBinary()
}

func codexPluginCmd(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println("usage: dibs codex-plugin install [--dry-run] [--codex PATH]")
		fmt.Print(codexPluginHelp)
		return nil
	}
	if len(args) == 0 || args[0] != "install" {
		return fmt.Errorf("usage: %s", codexPluginHelp)
	}
	dry, bin := false, ""
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--dry-run", "-n":
			dry = true
		case "--codex":
			i++
			if i == len(args) || args[i] == "" {
				return errors.New("--codex needs an executable path")
			}
			bin = args[i]
		default:
			return fmt.Errorf("unknown codex-plugin argument %q; %s", args[i], codexPluginHelp)
		}
	}
	return adminOnly("codex-plugin", func() error {
		p, err := planCodexPlugin(bin)
		if err != nil {
			return err
		}
		if dry {
			return p.report(os.Stdout)
		}
		return p.install(os.Stdout, os.Stderr)
	})
}

type codexPluginPlan struct {
	home, bin, version, source string
	files                      map[string]string
}

func codexPluginHome() (string, error) { return plugins.CodexHome() }

func planCodexPlugin(bin string) (*codexPluginPlan, error) {
	home, err := codexPluginHome()
	if err != nil {
		return nil, err
	}
	exe, err := pluginDibsCommand()
	if err != nil {
		return nil, err
	}
	toolsHash := mcp.ToolsFingerprint()
	exe = retainCodexPluginCommand(home, exe, toolsHash)
	files, v, err := plugins.CodexPayload(exe, toolsHash)
	if err != nil {
		return nil, err
	}
	p := &codexPluginPlan{
		home: home, bin: bin, version: v,
		source: filepath.Join(home, "dibs-marketplace", v), files: files,
	}
	if err := p.checkMarketplaceSource(); err != nil {
		return nil, err
	}
	if p.bin == "" {
		p.bin = codexPluginExecutable()
	}
	if p.bin == "" {
		return nil, fmt.Errorf("codex installer not found; install Codex then run %s", codexPluginRepair)
	}
	return p, nil
}

func (p *codexPluginPlan) args() []string {
	// Overrides affect this installer only. They neither replace the person's
	// marketplace source nor create a second Dibs plugin ID.
	source, _ := json.Marshal(p.source)
	return []string{
		"-c", `marketplaces.dibs.source_type="local"`, "-c", "marketplaces.dibs.source=" + string(source),
		"plugin", "add", "dibs@dibs", "--json",
	}
}

func (p *codexPluginPlan) report(out io.Writer) error {
	if version := p.currentVersion(); version != "" {
		_, err := fmt.Fprintf(out, "would keep verified Codex plugin %s; files unchanged.\n", version)
		return err
	}
	_, err := fmt.Fprintf(out, "would install %s\n%q %q\nRunning chats retain their existing tool list.\n",
		p.version, p.bin, p.args())
	return err
}

func (p *codexPluginPlan) cacheBase() string {
	return plugins.CodexCacheBase(p.home)
}

// Only this installed and enabled identity is upgraded. A manual MCP setup,
// another marketplace's Dibs, or an intentionally disabled plugin is not consent
// to install/enable this integration.
func installedCodexPlugin(home string) (bool, error) { return plugins.CodexInstalled(home) }

func runCodexPlugin(bin string, args []string, diagnostics io.Writer) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// #nosec G204 G702 -- discovered operator executable or explicit --codex path; argv, never a shell
	cmd := procexec.Command(ctx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) {
		stdout = nil
		err = fmt.Errorf("incomplete output from %s; plugin result is unknown: %w", filepath.Base(bin), err)
	}
	if err != nil {
		const limit = 2048
		parts := [][]byte{stderr.Bytes()[:min(stderr.Len(), limit)], stdout[:min(len(stdout), limit)]}
		detail := bytes.TrimSpace(bytes.Join(parts, []byte{'\n'}))
		return nil, fmt.Errorf("codex plugin installer failed: %w (%s); run %s",
			err, detail[:min(len(detail), limit)], codexPluginRepair)
	}
	_, _ = stderr.WriteTo(diagnostics)
	return stdout, nil
}
