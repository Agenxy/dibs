// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

// Where the daemon is, and what to speak to it.
//
// Extracted from main.go, which crossed the file-length limit again. These four
// belong together for a better reason than size: they are one question asked in
// two halves, and every time they have drifted apart the CLI has ended up
// talking to a correctly configured board the wrong way. addr() answers WHERE,
// origin() answers HOW, and both defer to the rules the daemon itself uses
// rather than deciding anything on their own.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
	xport "github.com/agenxy/dibs/internal/transport"
)

// defaultAddr is where a daemon nobody configured is listening.
const defaultAddr = "127.0.0.1:4777"

func addr() string {
	// rawAddr, not the environment alone. `dibs configure` writes the operator's
	// answer to dibs.toml and dibd resolves flag -> environment -> file, so an
	// address configured only in the file was invisible here: doctor built its
	// request from 127.0.0.1:4777, reported a perfectly healthy daemon on
	// 192.168.50.10:4777 as unreachable, and then checked the harness
	// configurations against the wrong board. CONFIGURATION.md says doctor
	// reports what is actually in effect; this is what makes that true. Found
	// by the pre-release review.
	a := rawAddr()
	if a == "" {
		return defaultAddr
	}
	// A scheme is accepted here so one variable can carry a whole origin, but
	// callers that want host:port get host:port.
	if _, rest, found := strings.Cut(a, "://"); found {
		return rest
	}
	return a
}

// origin is the daemon's base URL, scheme included.
//
// The scheme is NOT a separate setting, because it is not a free choice: the
// daemon serves plaintext on loopback and TLS on anything else (see
// resolveTransport in cmd/dibd/config.go), so a client that guessed the other
// way simply cannot connect. Deriving it from the same rule means the two
// agree by construction rather than by the operator configuring both to match.
//
// Every request in this binary used to be built as origin(), in
// eighteen places. That is correct for loopback and wrong for every other
// address, so the moment a daemon was moved off 127.0.0.1 to serve a second
// machine, its own CLI could no longer talk to it: `dibs board`, `dibs doctor`
// and the rest failed against a daemon that was working perfectly.
//
// An explicit scheme in DIBS_ADDR wins, for the one case the rule cannot infer:
// a daemon deliberately serving plaintext off-loopback (insecure_plaintext).
// The two schemes, named rather than written inline. A find-and-replace over
// `"http://" + addr()` is exactly how this function's own body was turned into
// a call to itself, which recursed until the stack ran out. Constants are not
// tidiness here; they are what puts this out of a sweep's reach.
const (
	schemePlain = "http://"
	schemeTLS   = "https://"
)

// originFor is origin() for an address this process was TOLD, rather than the
// one it would choose for itself.
//
// `dibs upgrade` discovers the address the target daemon actually bound, from
// the registry each live daemon writes, precisely because assuming it is how a
// LAN board gets restarted on loopback. It then verified through origin(),
// which asks the CLI's own environment and config, so the check ran against
// whichever board that named. Reproduced by the pre-release review with two
// boards: upgrade stopped board A, read board B, printed "upgraded" and
// returned success while A was serving nothing. Discovering an address and not
// using it is worse than never discovering it, because the report is confident.
func originFor(hostPort string) string {
	if hostPort == "" {
		return origin() // nothing discovered: the CLI's own target is the only answer
	}
	if scheme, rest, found := strings.Cut(hostPort, "://"); found {
		return strings.ToLower(scheme) + "://" + rest
	}
	// ONLY WHEN THE CONFIG DESCRIBES THIS ADDRESS, which is the guard
	// replacementAddr already carries a paragraph about.
	//
	// resolveTransport answers for the address the CONFIG names, consulting
	// rawAddr() itself, so borrowing its scheme for a DIFFERENT address asserts
	// the configured board's transport about somebody else's: a TLS target
	// beside a plaintext config is then contacted over HTTP, and a loopback
	// target beside a TLS config over HTTPS. Both fail at the transport, which
	// upgrade reads as "the board did not come back". Found by the pre-release
	// review, in the fix for the round before it.
	if sameHostPort(hostPort, addr()) {
		return origin()
	}
	// A different daemon, so the address is all there is to go on: this is the
	// daemon's own default rule, and it is what that daemon resolved from a
	// bare address unless its config says otherwise.
	if xport.IsLoopback(hostPort) {
		return schemePlain + hostPort
	}
	return schemeTLS + hostPort
}

func origin() string { return originIn(paths.DataDir()) }

func originIn(dir string) string {
	raw := rawAddrIn(dir)
	a := hostPort(raw)
	if raw != "" {
		if scheme, _, found := strings.Cut(raw, "://"); found {
			// LOWERCASED. checkAddr accepts a scheme case-insensitively, and
			// this preserved the operator's spelling, so `HTTPS://host:4777`
			// passed validation and then failed inside Go's HTTP transport as
			// an unsupported scheme: a valid address rejected at the last
			// possible moment, by a layer that cannot explain itself. Found by
			// the pre-release review.
			return strings.ToLower(scheme) + "://" + a
		}
	}
	// A remote profile states its authenticated client transport separately
	// from addr, whose daemon/listener syntax remains bare host:port.
	if kind, err := clientTransportIn(dir); err == nil && kind == localtransport.HTTPS {
		return schemeTLS + a
	}
	// ASK THE SHARED RESOLVER, which is what the daemon serves by.
	//
	// This used to infer from the address alone: loopback means plaintext,
	// anything else means TLS. That ignores two settings the daemon honours and
	// dibs.toml supports, so both of these had every CLI command speaking the
	// wrong transport to a correctly configured daemon:
	//
	//	insecure_plaintext = true on a LAN address  -> daemon plaintext, CLI HTTPS
	//	tls_cert/tls_key on a loopback address      -> daemon TLS, CLI HTTP
	//
	// It reaches doctor, mcp-stdio, admin, await and every ordinary request.
	// Round six fixed which ADDRESS the CLI reads and left it deciding the
	// transport by itself; the pre-release review pointed out the agreement
	// test calls the shared resolver directly and so could not see that this
	// function never did.
	scheme, _, err := resolveTransportAt(dir, raw)
	var unknown *boardconfig.UnknownSettingsError
	if scheme != "" && (err == nil || errors.As(err, &unknown)) {
		return scheme + "://" + a
	}
	// Absent config: back to the inference, which is right for the default
	// board and is the only answer available. A BROKEN one is a different thing
	// and is refused by checkConfigReadable, which the shared transport asks
	// before any request leaves: not here, because this returns a string and a
	// caller that cannot be told is a caller that guesses.
	if xport.IsLoopback(a) {
		return schemePlain + a
	}
	return schemeTLS + a
}

// checkConfigReadable refuses to continue when this data directory's config is
// broken.
//
// The daemon will not start on that file, so nothing the CLI reaches is the
// board the operator configured, and every request carries their local secret.
//
// IT ASKS THE LOADER ITSELF. The first version read a `configFault` global that
// origin() set as a side effect, which was wrong three ways at once. origin()
// returns early when DIBS_ADDR carries an explicit scheme, so the commonest way
// to point the CLI somewhere skipped the check entirely. The global was sticky,
// so a long-lived `mcp-stdio` stayed blocked after the operator repaired the
// file. And two guarded requests read and wrote it without a lock, which is a
// data race. A check that depends on another function's side effects is not a
// check; it is a coincidence.
func checkConfigReadable() error {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return err
	}
	return configReadable(selected.Dir)
}

// configReadable is the decision, on a directory, so a test can hand it one.
//
// UNKNOWN KEYS ARE NOT UNREADABLE. The file decoded and the address came out
// of it; what this build could not place, a newer daemon may well own. That is
// the ordinary state of every running session between a `task install` and
// its own restart, because the bridge is the binary the session started with.
// This refused a `fallback` key the daemon had accepted and started on, and
// said "the daemon will not start on it either" while it was serving. A
// program that is not the file's authority does not get to speak for the one
// that is. The daemon still refuses unknown keys itself, loudly; if it has, the
// connection below fails and says so.
//
// A file that does not PARSE is a different matter: nothing decoded, the
// address is a guess, and the daemon really cannot start on it. That refusal
// stays, with its reasons.
func configReadable(dir string) error {
	_, err := checkedBoardConfig(dir)
	return err
}

func checkedBoardConfig(dir string) (boardconfig.Config, error) {
	cfg, err := readBoardConfig(dir)
	var unknown *boardconfig.UnknownSettingsError
	if errors.As(err, &unknown) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("this board's dibs.toml cannot be read (%w). The daemon "+
			"will not start on it either, so anything reachable now is not the board "+
			"you configured, and requests would carry this directory's local secret "+
			"to it. Fix the file, or run `dibd -check` to see what it objects to",
			err)
	}
	return cfg, nil
}

// boardPeerEnv names the hub as a Supgang peer (its node id, fingerprint,
// name or tag). `dibs mcp-config --board <peer>` writes it beside DIBS_ADDR,
// and the bridge then dials the address Supgang has signed for that computer
// NOW rather than the one it had when the config was printed: a hub that
// moved networks is still the same member.
const boardPeerEnv = "DIBS_BOARD_PEER"

// boardOrigin is origin(), with the host replaced by the hub's current
// Supgang address when the config named the hub as a peer. The port and the
// scheme are Dibs's own and stay: Supgang's candidates carry Supgang's port.
// A resolution that fails keeps the configured address, and says so, because
// a stale address that might still work beats no address.
func boardOrigin() string { return boardOriginIn(paths.DataDir()) }

func boardOriginIn(dir string) string {
	peer := strings.TrimSpace(os.Getenv(boardPeerEnv))
	return resolveBoardOrigin(originIn(dir), peer)
}

func resolveBoardOrigin(base, peer string) string {
	if peer == "" {
		return base
	}
	// ONLY OVER TLS. A configured plaintext address is loopback or an ssh
	// forward, where the boundary is the machine; re-pointing it at whatever
	// host Supgang names would carry the board's credential over the
	// network in the clear. The peer recipe never writes plaintext, so a
	// peer beside a plaintext address is a hand-edited config, and the safe
	// reading is to ignore the peer and say so.
	if !strings.HasPrefix(strings.ToLower(base), "https://") {
		slog.Warn("ignoring "+boardPeerEnv+": the configured address is not https, and a peer's address "+
			"would move a plaintext credential exchange onto the network", "peer", peer, "addr", base)
		return base
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, err := supgang.Resolve(ctx, peer)
	if err != nil || p.Address() == "" {
		slog.Warn("the hub could not be resolved through Supgang; dialling the configured address",
			"peer", peer, "err", err, "addr", base)
		return base
	}
	host, _, err := net.SplitHostPort(p.Address())
	if err != nil {
		return base
	}
	scheme, rest, found := strings.Cut(base, "://")
	if !found {
		scheme, rest = "", base
	}
	_, port, err := net.SplitHostPort(rest)
	if err != nil {
		return base
	}
	out := net.JoinHostPort(host, port)
	if scheme != "" {
		out = scheme + "://" + out
	}
	return out
}
