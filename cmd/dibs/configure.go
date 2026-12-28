// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/remap"
	xport "github.com/agenxy/dibs/internal/transport"
)

// configure is the first-run wizard. It exists because the alternative: making
// people discover flags to get a secure setup: is a UX failure, not a feature.
// Every question has a safe default; pressing Enter through the whole thing
// produces a correct single-machine configuration.
//
// It writes <dir>/dibs.toml, which is the same file an operator can hand-edit
// and the same file the admin UI will drive. One source of truth, three doors.
const serviceHelp = `dibs configure --service: keep the daemon running

  Keeps the board running after the terminal closes and at the next login.

  macOS: registers the installed Dibs.app's background service. The existing
  board directory and service PATH are pinned privately; legacy settings that
  cannot migrate are refused before stopping anything. macOS may require
  approval under System Settings → General → Login Items & Extensions → Dibs.
  Requests Desktop/Documents/Downloads reads once; requested is not granted.

  --remove: unregister that macOS service before uninstalling Dibs. Keeps the
  board and its directory pin. It refuses to remove another board's service.

  Linux: writes $XDG_CONFIG_HOME/systemd/user/dibs.service and prints the load
  command. Repeated configuration succeeds. Refreshes verified generated units;
  preserves hand edits with a warning. Uses a stable package-manager binary link
  and a defined search path, never Homebrew's temporary postflight PATH.
`

// serviceCommand handles `dibs configure --service`.
//
// Separate from the wizard because it is a separate command that happens to
// share a verb, and because it reads EVERY argument before writing anything:
// `configure --service --help` used to write a LaunchAgent and report success,
// which is the same shape as `dibs stop --help` stopping the daemon.
func serviceCommand(rest []string) error {
	// Every argument is read before anything is decided, including help. See the
	// note on stop(): honouring help on sight made an unknown flag pass or fail
	// depending on where the user put it.
	help := false
	remove := false
	for _, a := range rest {
		switch a {
		case "-h", "--help", "help":
			help = true
		case "--remove":
			remove = true
		default:
			return fmt.Errorf("`dibs configure --service` takes no further arguments, "+
				"and %q is not one. It writes a unit for the data directory in DIBS_DIR "+
				"(or ~/.dibs) and nothing else", a)
		}
	}
	if help {
		fmt.Print(serviceHelp)
		return nil
	}
	if err := refuseSelectedSystemService("dibs configure --service"); err != nil {
		return err
	}
	if remove {
		return removeAppService()
	}
	return writeServiceUnit()
}

func configure(args []string) error {
	if len(args) > 0 && args[0] == "--system-service" {
		return systemServiceCommand(args, false)
	}
	// `--service` is a different job from the wizard: it writes an init-system
	// unit so the daemon outlives the shell. Handled here because that is where
	// somebody setting Dibs up for real will look for it.
	//
	// The WHOLE argument vector is inspected, not just args[0]. Looking at the
	// first element alone meant `configure --service --help` wrote a LaunchAgent
	// and exited 0: the identical bug that `dibs stop --help` had, one dispatch
	// layer away, in the form that mutates the operator's machine rather than
	// Dibs' own state. That is three instances of this shape; the rule now is
	// that a command which writes outside the data directory reads every
	// argument before doing anything.
	if len(args) > 0 && args[0] == "--service" {
		return serviceCommand(args[1:])
	}
	// --non-interactive, for the machines that need configuring most.
	//
	// The wizard is the thing a new install is pointed at, and it assumes a
	// TTY. The hosts that most need setting up are headless and reached by
	// `ssh host command`, which has no terminal: the second machine in a fleet
	// hits this on its first command. Reported against v0.0.6.
	//
	// It takes the defaults and prints them rather than asking. The wizard's
	// only real question is the listen address, and the default is the right
	// answer for a host reached through a forward, which is what a headless
	// machine in a fleet usually is.
	args, quiet, help, err := parseConfigureArgs(args)
	if err != nil {
		return err
	}
	if help {
		fmt.Println("usage: dibs configure [dir]")
		fmt.Print(configureHelp)
		return nil
	}

	dir := paths.DataDir()
	if len(args) > 0 && args[0] != "" {
		// A flag is not a directory. `dibs configure --help` was taken as
		// dir="--help": on a terminal the wizard created a directory literally
		// named "--help", wrote dibs.toml into it, printed a tick and told you
		// to run `dibd`: which reads ~/.dibs and had never heard of it. Off a
		// terminal it advised writing "--help/dibs.toml", a corrective action
		// that cannot work.
		if strings.HasPrefix(args[0], "-") {
			return fmt.Errorf("`dibs configure` takes a data directory, not %q. "+
				"run it bare to configure %s", args[0], paths.DataDir())
		}
		dir = args[0]
	}
	if quiet {
		return configureWithDefaults(dir)
	}
	if !interactive() {
		return fmt.Errorf(`"dibs configure" needs an interactive terminal.
For a headless machine: dibs configure --non-interactive
  takes the defaults, writes %s, and prints what it wrote.
Or write that file directly: every field is optional.
Example:
  addr = "0.0.0.0:4777"   # serve agents on other machines (TLS is automatic)`,
			filepath.Join(dir, "dibs.toml"))
	}
	return runWizard(dir)
}

// runWizard is the interactive path: the questions, and the file they produce.
// Split from configure so the dispatch above stays about deciding WHICH job
// this is, which is where the argument-handling bugs have all been.
func runWizard(dir string) error {
	// The path is the operator's own data dir, given by them on their own
	// machine: it is an argument, not untrusted input.
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // G703: operator-supplied path is the feature
		return err
	}
	cfgPath := filepath.Join(dir, "dibs.toml")

	fmt.Println("\nAgents: setup")
	fmt.Println("─────────────")
	if _, err := os.Stat(cfgPath); err == nil { //nolint:gosec // G703: see above
		fmt.Printf("\n%s already exists. Continuing will overwrite it.\n", cfgPath)
		if !confirm("Continue?", false) {
			fmt.Println("Nothing changed.")
			return nil
		}
	}

	fmt.Println(`
Where will agents connect from?

  1. This machine only            (default: nothing else can reach it)
  2. This machine and others       (LAN or private network)
  3. Others across the internet`)
	addr := "127.0.0.1:4777"
	switch ask("Choice [1]", "1") {
	case "2":
		addr = defaultLANAddr()
		fmt.Printf("\n  Serving on %s. Dibs will generate a TLS certificate automatically.\n", addr)
	case "3":
		addr = "0.0.0.0:4777"
		fmt.Println(`
  Serving on all interfaces. Dibs generates a TLS certificate automatically,
  but a self-signed certificate is not a substitute for thinking about exposure:
  keep this behind a firewall, a private network, or a reverse proxy you trust.`)
	}

	name := askBoardName(addr)
	body := []byte(defaultConfig(addr, name))
	if err := boardconfig.WriteNew(dir, body); err != nil {
		return err
	}

	fmt.Printf("\n✓ Wrote %s\n", cfgPath)
	fmt.Println("\nNext:")
	fmt.Println("  dibd                 start the daemon")
	fmt.Println("  dibs mcp-config       print the config to paste into each agent")
	if name != "" {
		fmt.Printf("  http://%s/            the board, by the name Remap routes to it\n", name)
	}
	if addr != "127.0.0.1:4777" {
		fmt.Println("\nThe daemon generates its certificate on first start; run it once before")
		fmt.Println("`dibs mcp-config` so the printed config can include the certificate path.")
	}
	fmt.Println()
	return nil
}

// interactive reports whether we can hold a conversation with a human. A daemon
// under systemd/launchd/Docker has no TTY, and must never block on a prompt.
func interactive() bool {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	fo, err := os.Stdout.Stat()
	return err == nil && fo.Mode()&os.ModeCharDevice != 0
}

func ask(prompt, def string) string {
	fmt.Printf("%s: ", prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return def
	}
	if s := strings.TrimSpace(line); s != "" {
		return s
	}
	return def
}

func confirm(prompt string, def bool) bool {
	suffix := " [y/N]"
	if def {
		suffix = " [Y/n]"
	}
	switch strings.ToLower(ask(prompt+suffix, "")) {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	default:
		return def
	}
}

// defaultLANAddr suggests this host's private address so the operator does not
// have to go and look it up.
func defaultLANAddr() string {
	if ip := privateIPv4(); ip != "" {
		return ip + ":4777"
	}
	return "0.0.0.0:4777"
}

// interfaceIPs is the machine's addresses. Tests pin it: which addresses a
// laptop has is a fact about the network it is on at that moment, and two
// tests that assumed a private one failed the gate on a public network.
var interfaceIPs = netInterfaceAddrs

// privateIPv4 returns this host's first RFC1918 address, or "".
func privateIPv4() string {
	addrs, err := interfaceIPs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ip := a.To4()
		if ip == nil || ip.IsLoopback() {
			continue
		}
		switch {
		case ip[0] == 10,
			ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31,
			ip[0] == 192 && ip[1] == 168:
			return ip.String()
		}
	}
	return ""
}

func netInterfaceAddrs() ([]net.IP, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []net.IP
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				out = append(out, n.IP)
			}
		}
	}
	return out, nil
}

// defaultConfig is what the wizard writes when every question is answered with
// Enter. One source, so the interactive and non-interactive paths cannot come
// to different conclusions about what "the defaults" are.
func defaultConfig(addr, name string) string {
	var b strings.Builder
	b.WriteString("# Dibs configuration. Every field is optional;\n")
	b.WriteString("# deleting this file returns Dibs to its defaults.\n\n")
	fmt.Fprintf(&b, "addr = %q\n", addr)
	b.WriteString("client_transport = \"local\" # first-party clients use this profile's owner-authenticated IPC socket\n")
	if name != "" {
		fmt.Fprintf(&b, "name = %q   # Remap routes http://%s/ to this board\n", name, name)
	} else {
		b.WriteString("# name = \"dibs\"   # a hostname for this board, routed by Remap (github.com/Agenxy/remap)\n")
	}
	b.WriteString("\n# tls_cert = \"/path/cert.pem\"   # bring your own certificate\n")
	b.WriteString("# tls_key  = \"/path/key.pem\"\n")
	b.WriteString("# insecure_plaintext = false     # never set this on an untrusted network\n")
	return b.String()
}

// configureWithDefaults is `dibs configure --non-interactive`.
//
// It prints the file it wrote rather than a tick. The operator cannot see a
// wizard's questions here, so the only way for them to know what was decided
// on their behalf is to be shown it.
func configureWithDefaults(dir string) error {
	// The path is the operator's own data dir. See the note on the wizard.
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // G703: operator-supplied path is the feature
		return err
	}
	cfgPath := filepath.Join(dir, "dibs.toml")
	// No prompt to confirm an overwrite exists on this path, so refuse.
	// Silently replacing a configuration somebody wrote by hand, in a command
	// whose whole purpose is to run unattended, is how a scripted re-run
	// destroys a hub's settings.
	if _, err := os.Stat(cfgPath); err == nil { //nolint:gosec // G703: see above
		return fmt.Errorf("%s already exists and --non-interactive will not overwrite it: "+
			"edit it, or delete it and run this again", cfgPath)
	}
	body := defaultConfig("127.0.0.1:4777", "")
	if err := boardconfig.WriteNew(dir, []byte(body)); err != nil {
		return err
	}
	fmt.Printf("Wrote %s:\n\n%s\n", cfgPath, body)
	fmt.Println("Loopback only, which is the right default for a host reached through an")
	fmt.Println("ssh forward. To serve other machines directly, set addr and restart dibd.")
	// Carrying the directory, because this path was given one.
	//
	// It printed bare `dibs configure --service` and `dibd`, both of which use
	// the DEFAULT data directory: the sequence this command advertises would
	// have configured one board and then created and started another. Only
	// printed when the directory is not the default, so the ordinary case reads
	// as it did.
	prefix := ""
	if dir != paths.DataDir() {
		prefix = "DIBS_DIR=" + shellArg(dir) + " "
	}
	fmt.Println("\nNext:")
	fmt.Printf("  %sdibs configure --service    keep the daemon running past this terminal\n", prefix)
	fmt.Printf("  %sdibd                        start it now\n", prefix)
	if prefix != "" {
		fmt.Println("\nDIBS_DIR is not optional there: without it both act on " +
			paths.DataDir() + ", which is a different board.")
	}
	return nil
}

const configureHelp = `dibs configure [dir]: write the daemon's configuration

  Bare, it asks; every question has a safe default and pressing Enter through
  it produces a correct single-machine setup. It writes <dir>/dibs.toml and
  nothing else.

  --non-interactive   take the defaults, write the file, print what it wrote.
                      For a headless host reached by "ssh host command", which
                      has no terminal. Refuses to overwrite an existing config.
  --service           write an init-system unit instead, so the daemon
                      survives a closed terminal. The unit is USER scoped, so
                      it comes back with your session: on a machine nobody
                      logs into, that is not at boot, and the command says so
                      for this machine and names the setting that changes it
  --system-service    PRINT a native boot-time system service plan only
                      (macOS LaunchDaemon; Linux systemd system unit).
                      Explicit account and absolute paths; no privileged work.
                      Run dibs configure --system-service --help for the contract
`

// parseConfigureArgs reads EVERY argument before anything is decided.
//
// The rule this file already states twice, arrived at the hard way: a command
// that writes outside the data directory reads all of its arguments first.
// `configure --service --help` wrote a LaunchAgent and exited 0, and `dibs stop
// --help` stopped the daemon, both by acting on the first thing they
// recognised.
//
// It happened a third time here. Arguments after the directory were silently
// ignored, which was harmless while the wizard needed a terminal to do
// anything: `configure <dir> --non-interactive --help` then WROTE the config
// and exited 0, turning an ignored flag into a silent write on a path built to
// run unattended. Found by the pre-release review, which reproduced it.
func parseConfigureArgs(args []string) (rest []string, quiet, help bool, err error) {
	rest = args[:0:0]
	for _, a := range args {
		switch a {
		case "--non-interactive":
			quiet = true
		case "-h", "--help", "help":
			help = true
		default:
			if strings.HasPrefix(a, "-") {
				return nil, false, false, fmt.Errorf("dibs configure: unknown flag %q\n\n%s",
					a, configureHelp)
			}
			if len(rest) > 0 {
				return nil, false, false, fmt.Errorf("dibs configure takes ONE data "+
					"directory, and was given %q and %q\n\n%s", rest[0], a, configureHelp)
			}
			rest = append(rest, a)
		}
	}
	return rest, quiet, help, nil
}

// askBoardName offers the board a name when Remap, the Agenxy name plane, is
// on this machine: `http://<name>/` then reaches the board, and the daemon
// accepts that name as its own origin. Nothing is registered silently: the
// question is asked, a blank answer registers nothing, and a Remap that
// refuses the mapping is quoted rather than worked around. Without Remap the
// question is not asked and the config carries the commented-out key.
func askBoardName(addr string) string {
	if !remap.Available() {
		return ""
	}
	if why := nameWithheldFor(addr); why != "" {
		fmt.Printf("\n%s\n", why)
		return ""
	}
	if err := remapAnswers(); err != nil {
		fmt.Printf("\nRemap is installed but not answering (%v); the board keeps its address.\n", err)
		return ""
	}
	fmt.Println(`
Remap is on this machine. Give the board a name and http://<name>/ reaches it,
or press Enter to leave it unnamed:`)
	// NO DEFAULT. Enter means none, as the prompt says; a default here would
	// register a name, and retarget an existing one, on a keystroke that
	// meant "skip".
	name := strings.TrimSpace(ask("Name (blank for none)", ""))
	if name == "" {
		return ""
	}
	if err := (boardconfig.Config{Name: name}).ValidateName(); err != nil {
		fmt.Printf("\n  %v; the board keeps its address.\n", err)
		return ""
	}
	target := "http://" + addr + "/"
	if !xport.IsLoopback(addr) {
		target = "https://" + addr + "/"
	}
	// A bound around the call, not around the person: the deadline starts
	// when Remap is asked, after the answer is typed.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := remap.Set(ctx, name, target); err != nil {
		fmt.Printf("\n  %v; the board keeps its address.\n", err)
		return ""
	}
	fmt.Printf("\n  ✓ remap set %s %s\n", name, target)
	return name
}

// nameWithheldFor is why the wizard does not offer a name for this address,
// or "" when it may. A daemon off loopback serves TLS and sets its session
// cookie Secure; Remap serves a name over plain HTTP; a browser at an
// http:// origin discards that cookie. The wizard used to register the
// mapping, report it with a tick and send the operator to a board the name
// could reach and never unlock, spending the single-use link on the way:
// the same mismatch `dibs web` (namedLink) and `dibs doctor` now refuse to
// hide. Round nineteen of the pre-release review.
func nameWithheldFor(addr string) string {
	if xport.IsLoopback(addr) {
		return ""
	}
	return "Remap is on this machine, but this board is off loopback and serves TLS: Remap serves " +
		"names over plain HTTP and the board's session cookie is TLS-only, so a name would reach " +
		"a board you could not unlock through it. The board keeps its address; reach it at " +
		"https://" + addr + "/."
}

// remapAnswers asks Remap's daemon for its status, within a bound of its own.
func remapAnswers() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := remap.Status(ctx)
	return err
}
