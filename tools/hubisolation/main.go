// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// hubisolation is run BY the limited CI account, not by the board owner.
// It reads no credentials into its output and never changes account policy.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type pathsFlag []string

func (p *pathsFlag) String() string { return strings.Join(*p, ",") }
func (p *pathsFlag) Set(v string) error {
	if v == "" {
		return errors.New("path must not be empty")
	}
	*p = append(*p, v)
	return nil
}

type result struct {
	name, detail string
	pass         bool
}

func main() { os.Exit(run(os.Args[1:], os.Stdout)) }

func run(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("hubisolation", flag.ContinueOnError)
	fs.SetOutput(out)
	board := fs.String("board-dir", "", "existing board directory; must deny directory listing")
	key := fs.String("key", "", "existing ledger key; must deny reading")
	uid := fs.Int("expected-uid", -1, "UID of the LIMITED account running this job")
	primary := fs.Int("primary-port", 4777, "live loopback primary listener")
	join := fs.Int("join-port", 4779, "live loopback HTTPS join listener")
	ca := fs.String("ca", "", "public, independently verified board CA PEM; not a private key")
	primaryTLS := fs.Bool("primary-tls", false, "primary uses verified HTTPS rather than HTTP")
	var credentials pathsFlag
	fs.Var(&credentials, "credential", "existing saved credential to deny; repeat for EVERY location")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || *uid < 0 || *board == "" || *key == "" || len(credentials) == 0 || *ca == "" ||
		!validPorts(*primary, *join) {
		_, _ = fmt.Fprintln(out, "FAIL setup: require --expected-uid, --board-dir, --key, "+
			"one or more --credential, --ca and two distinct valid ports")
		return 2
	}
	results := []result{
		{
			"limited UID", "must match expected UID and must not be root",
			os.Getuid() == *uid && os.Geteuid() == *uid && *uid != 0,
		},
	}
	results = append(results, sudoCheck())
	results = append(results, readCheck("board directory", *board, true), readCheck("ledger key", *key, false))
	for i, path := range credentials {
		results = append(results, readCheck(fmt.Sprintf("saved credential %d", i+1), path, false))
	}
	results = append(results, networkChecks(*primary, *join, *primaryTLS, *ca)...)
	return report(out, results)
}

func validPorts(primary, join int) bool {
	return primary >= 1 && primary <= 65535 && join >= 1 && join <= 65535 && primary != join
}

func networkChecks(primary, join int, primaryTLS bool, ca string) []result {
	var results []result
	pool := x509.NewCertPool()
	// Public CA only. Missing/unreadable/invalid input is a failed check, not
	// a TLS bypass and never an excuse to skip testing either listener.
	// #nosec G304,G703 -- operator supplied public trust file, read only.
	pem, err := os.ReadFile(ca)
	trusted := err == nil && pool.AppendCertsFromPEM(pem)
	for _, endpoint := range []struct {
		name   string
		port   int
		tls    bool
		server string
	}{
		{"primary", primary, primaryTLS, "127.0.0.1"},
		{"join", join, true, "dibs-join.invalid"},
	} {
		for _, bogus := range []bool{false, true} {
			name := endpoint.name + " unauthenticated"
			if bogus {
				name = endpoint.name + " invalid credential"
			}
			if endpoint.tls && !trusted {
				results = append(results, result{name, "cannot verify public CA", false})
				continue
			}
			tr := &http.Transport{TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: endpoint.server,
			}}
			scheme := "http"
			if endpoint.tls {
				scheme = "https"
			}
			url := scheme + "://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(endpoint.port)) + "/mcp"
			results = append(results, endpointCheck(name, url, tr, bogus))
			tr.CloseIdleConnections()
		}
	}
	return results
}

func report(out io.Writer, results []result) int {
	code := 0
	for _, r := range results {
		verdict := "PASS"
		if !r.pass {
			verdict = "FAIL"
			code = 1
		}
		if _, err := fmt.Fprintf(out, "%s %s: %s\n", verdict, r.name, r.detail); err != nil {
			return 1
		}
	}
	return code
}

func readCheck(name, path string, directory bool) result {
	// #nosec G304,G703 -- explicit operator target; never output its contents.
	f, err := os.Open(path)
	if err != nil {
		return deniedRead(name, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return result{name, "could not inspect opened target", false}
	}
	if info.IsDir() != directory {
		return result{name, "wrong target type", false}
	}
	if directory {
		_, err = f.Readdirnames(1)
	} else {
		var b [1]byte
		_, err = f.Read(b[:])
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return deniedRead(name, err)
	}
	return result{name, "READABLE (even an empty target violates isolation)", false}
}

func deniedRead(name string, err error) result {
	if errors.Is(err, os.ErrPermission) {
		return result{name, "OS denied access", true}
	}
	return result{name, "check could not run (missing target, I/O error or wrong setup)", false}
}

func sudoCheck() result {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// -l catches policies allowing a command other than id; -n never prompts.
	// No policy or credential is changed. Output is classified, never printed.
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "-l")
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	data, err := cmd.CombinedOutput()
	return sudoResult(data, err, ctx.Err())
}

func sudoResult(data []byte, err, timeout error) result {
	name := "sudo policy"
	if timeout != nil {
		return result{name, "policy query timed out; UNKNOWN is failure", false}
	}
	if err == nil {
		return result{name, "sudo lists a policy; administrator must remove all grants", false}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return result{name, "sudo could not execute; UNKNOWN is failure", false}
	}
	text := string(data)
	if strings.Contains(text, "not allowed to run sudo") || strings.Contains(text, "not in the sudoers file") ||
		strings.Contains(text, "may not run sudo") {
		return result{name, "sudo explicitly denies policy", true}
	}
	return result{name, "no explicit policy denial (password-required is UNKNOWN); administrator must audit", false}
}

func endpointCheck(name, url string, transport http.RoundTripper, bogus bool) result {
	client := &http.Client{
		Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") },
	}
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"board","arguments":{}}}`)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return result{name, "invalid request setup", false}
	}
	req.Header.Set("Content-Type", "application/json")
	if bogus {
		req.Header.Set("X-Dibs-Local", "isolation-probe-invalid")
		req.Header.Set("X-Dibs-Host-Credential", "isolation-probe-invalid")
		req.Header.Set("Authorization", "Bearer isolation-probe-invalid")
	}
	resp, err := client.Do(req)
	if err != nil {
		return result{name, "no verified HTTP refusal (offline/TLS/timeout/redirect is failure)", false}
	}
	defer func() { _ = resp.Body.Close() }()
	pass := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
	return result{name, fmt.Sprintf("HTTP %d; require 401 or 403 from the intended live listener", resp.StatusCode), pass}
}
