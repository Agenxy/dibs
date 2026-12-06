// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package plugins

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The embedded copy must match the canonical plugin in the repository root.
//
// Embedding cannot reach above its own package, so the files a connecting agent
// receives are a COPY of plugins/ rather than the thing itself. That copy is a
// liability the moment it drifts: an agent would be handed a plugin that no
// longer matches the one this project ships and tests, and the failure would
// appear as hooks that quietly do not fire: indistinguishable from not having
// installed it. skills.md has the same arrangement for the same reason.
func TestEmbeddedPluginsMatchTheRepository(t *testing.T) {
	// Walk the CANONICAL tree, rather than checking a hand-written list of pairs.
	//
	// The list could only ever verify the files somebody remembered to add to it,
	// so it was blind to the failure that actually happened: a bare `go:embed
	// data` skipped every dotfile, and .claude-plugin/plugin.json and .mcp.json
	// vanished from a payload documented as the whole plugin while this test
	// stayed green. A missing file is the defect this exists to catch, so the
	// source of truth has to be the directory, not the test.
	for _, dir := range []string{"antigravity", "claude-code", "codex", "codex-hooks", "gemini-cli", "hermes", "openclaw"} {
		root := filepath.Join("..", "..", "plugins", dir)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			want, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			embedded := path.Join("data", dir, filepath.ToSlash(rel))
			got, gerr := files.ReadFile(embedded)
			if gerr != nil {
				// Reported, not returned: a missing file is the defect being looked
				// for, and aborting the walk on the first one would hide the rest.
				// The whole point is to list everything the payload is short of.
				t.Errorf("plugins/%s/%s is not embedded: an agent installing from "+
					"dibs://plugin would write an incomplete plugin. Copy it to "+
					"internal/plugins/%s (and remember go:embed needs all: for dotfiles)",
					dir, rel, embedded)
				return nil //nolint:nilerr // continue the walk; every gap should be named
			}
			if string(got) != string(want) {
				t.Errorf("plugins/%s/%s has drifted from its embedded copy", dir, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}

	marketplace, err := files.ReadFile("data/marketplace.json")
	if err != nil {
		t.Fatalf("embedded marketplace.json missing: %v", err)
	}
	canonical, err := os.ReadFile(filepath.Join("..", "..", ".claude-plugin", "marketplace.json"))
	if err != nil {
		t.Fatalf("canonical marketplace.json missing: %v", err)
	}
	if string(marketplace) != string(canonical) {
		t.Error("the embedded marketplace descriptor has drifted from .claude-plugin/marketplace.json")
	}
}

func TestAntigravityLoadsTheWholeSkill(t *testing.T) {
	skill, err := files.ReadFile("data/antigravity/skills/dibs/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(skill), "\n---\n\n")
	if !ok || !strings.Contains(body, "dibs://skills") {
		t.Fatal("Antigravity's skill needs frontmatter and the full guide's MCP resource")
	}
	if len(body) > 24_000 {
		t.Fatalf("agy plugin validate limits the skill body to 24000 bytes, got %d", len(body))
	}
}

// The Claude Code payload must carry the files that make it a plugin at all.
//
// Named explicitly, on top of the walk above, because these two are the ones
// whose absence is invisible: hooks.json and SKILL.md were present, so the
// payload looked plausible, while the manifest and the MCP server definition
// were missing and an offline install could not have worked.
func TestTheClaudeCodePluginCarriesItsManifestAndServer(t *testing.T) {
	p, ok := For("claude-code")
	if !ok {
		t.Fatal("no claude-code plugin")
	}
	for _, needed := range []string{
		".claude-plugin/plugin.json",
		".mcp.json",
		"hooks/hooks.json",
		"skills/dibs/SKILL.md",
	} {
		if _, has := p.Files[needed]; !has {
			t.Errorf("claude-code payload is missing %s. %v", needed, keysOf(p.Files))
		}
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestEveryPluginIsActionable(t *testing.T) {
	for _, p := range All() {
		if len(p.Files) == 0 {
			t.Errorf("%s has no files: an agent told to install it has nothing to write", p.Harness)
		}
		if p.Verify == "" {
			t.Errorf("%s has no end-to-end verification", p.Harness)
		}
		if len(p.Setup) == 0 {
			t.Errorf("%s has no setup steps", p.Harness)
		}
		for i, s := range p.Setup {
			if s.Do == "" || s.Check == "" {
				t.Errorf("%s step %d is missing do or check: a step whose effect cannot "+
					"be confirmed lets a broken setup look finished", p.Harness, i)
			}
		}
	}
}

// The harness name agents actually report must resolve.
//
// register takes `harness` as free text and agents spell it differently.
// Answering "no plugin exists" to a spelling variant would reproduce exactly the
// gap this package closes, so the variants seen in the wild are pinned.
func TestHarnessNamesResolveHowAgentsSpellThem(t *testing.T) {
	for _, name := range []string{
		"claude-code", "claude_code", "Claude Code", "claude", "CLAUDECODE",
		"codex", "chatgpt-desktop", "gpt",
	} {
		if _, ok := For(name); !ok {
			t.Errorf("For(%q) found nothing: an agent reporting this harness would be "+
				"told there is no plugin for it", name)
		}
	}
	if _, ok := For("emacs"); ok {
		t.Error("For(\"emacs\") matched something; unknown harnesses must not be given " +
			"a plugin that does not fit them")
	}
}

// The Codex payload's file key must be the path Codex actually reads.
//
// `Files` maps a path RELATIVE TO Root, and Codex's root is `~/.codex`. The key
// was `hooks/hooks.json`, which is Claude Code's layout, so a consumer honouring
// the structured contract wrote `~/.codex/hooks/hooks.json`: a valid file in a
// place Codex never looks. The catalogue's own prose said `~/.codex/hooks.json`
// in the same breath, so the two halves of one document disagreed and only the
// half a human reads was right.
//
// This is the failure this project keeps paying for: an install that reports
// success and does nothing. Nothing compared the key with the instruction, so
// nothing could see it.
func TestTheCodexPayloadPutsItsHookWhereCodexReadsIt(t *testing.T) {
	p, ok := For("codex")
	if !ok {
		t.Fatal("no codex plugin")
	}
	if _, has := p.Files["hooks.json"]; !has {
		t.Errorf("the codex payload has no \"hooks.json\" at its root; keys are %v. "+
			"Files are written relative to Root (%s), and Codex reads hooks.json "+
			"there: a nested key writes a correct file to a path it never opens",
			keysOf(p.Files), p.Root)
	}
	if _, wrong := p.Files["hooks/hooks.json"]; wrong {
		t.Error("the codex payload still keys its hook under \"hooks/hooks.json\", " +
			"which is Claude Code's layout. Codex reads ~/.codex/hooks.json")
	}
	// And the setup prose must name the same place, because the two halves of
	// this catalogue disagreeing is how the defect survived: a machine follows
	// Files, a person follows the steps, and only one of them was right.
	var says bool
	for _, st := range p.Setup {
		if strings.Contains(st.Check, "~/.codex/hooks.json") ||
			strings.Contains(st.Do, "~/.codex/") {
			says = true
		}
	}
	if !says {
		t.Error("no setup step names ~/.codex as where hooks.json goes, so a reader " +
			"has nothing to check the structured path against")
	}
}

// A plugin's own README must not deny the hook file shipped beside it.
//
// The Codex guide said, in the same document, that the executor landed and Dibs
// ships a working hooks.json AND that mcp_tool is dropped for want of an
// executor, that the reader should wait until it stops being None, and that
// Codex is pull-only. Two rewrites fixed the passages somebody happened to
// read; the contradiction survived twice, further down each time.
//
// This is not archival prose. The README is embedded into the plugin payload
// and served to agents over dibs://plugin, so the contradiction ships to a
// reader who cannot check it against the tree. The drift guard proves the two
// copies are identical, which only means both copies are wrong together.
//
// So the falsifiable half is checked: a plugin that HAS a hook file may not
// state, unconditionally, that it has none or that its harness cannot run one.
// Conditional statements are fine and necessary, because the answer depends on
// the reader's build; a bare present-tense denial is not.
func TestAPluginReadmeDoesNotDenyItsOwnHookFile(t *testing.T) {
	checked := 0
	for _, name := range Names() {
		p, ok := For(name)
		if !ok {
			t.Fatalf("catalogue lists %q and For() does not return it", name)
		}
		readme, has := p.Files["README.md"]
		if !has {
			continue
		}
		ships := false
		for k := range p.Files {
			if path.Base(k) == "hooks.json" {
				ships = true
			}
		}
		if !ships {
			continue
		}
		checked++
		// BY SENTENCE, not by line. Markdown wraps, so a denial and the past
		// tense that excuses it routinely sit on different lines; a line-based
		// version of this flagged the paragraph explaining the history of the
		// very mistake it was written to catch.
		flat := strings.Join(strings.Fields(strings.ReplaceAll(readme, "\n", " ")), " ")
		for _, sentence := range strings.Split(flat, ". ") {
			l := strings.ToLower(sentence)
			denies := false
			for _, d := range []string{"ships no hook", "ships no `hooks.json`", "ships no hooks.json"} {
				if strings.Contains(l, d) {
					denies = true
				}
			}
			if !denies {
				continue
			}
			// A sentence that names a version, a date, a condition or the past
			// is describing WHEN, which is the honest way to say this and the
			// way this file now does. A bare present-tense denial is not.
			for _, qualified := range []string{
				"if ", "predates", "older", "until", "used to", "went on saying",
				"earlier", "no longer", "the second said", "the first ",
			} {
				if strings.Contains(l, qualified) {
					denies = false
				}
			}
			if denies {
				t.Errorf("%s/README.md ships a hooks.json and says it does not:\n  %s\n"+
					"This file is embedded and served over dibs://plugin, so the reader "+
					"cannot check it against the tree", name, strings.TrimSpace(sentence))
			}
		}
	}
	if checked == 0 {
		t.Fatal("no plugin was found that ships both a README and a hooks.json, " +
			"so this check verified nothing")
	}
}

// The Codex plugin carries the same skill as the Claude Code plugin, because
// it IS the same skill: how to use Dibs well does not depend on the harness.
// Two copies exist only because each plugin root must be self-contained, and
// two copies of one document drift, which is the recurring failure this file
// exists for. Edit plugins/claude-code/skills/dibs/SKILL.md and copy.
func TestCodexAndClaudeCodeShipOneSkill(t *testing.T) {
	a, err := os.ReadFile(filepath.Join("..", "..", "plugins", "claude-code", "skills", "dibs", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "codex", "skills", "dibs", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Error("plugins/codex/skills/dibs/SKILL.md has drifted from the Claude Code copy; the root one is canonical")
	}
}
