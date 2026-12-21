// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/overlap"
	"github.com/agenxy/dibs/internal/paths"
)

// shipIndexOnRegister makes the bridge the side that reads the checkout when
// the daemon cannot (issue #19).
//
// Matching mines the repository, so the daemon needed read access to every
// tree its agents work in, and on macOS a daemon started by launchd is not
// granted ~/Desktop, ~/Documents or ~/Downloads: /usr/bin/git blocks there on
// a prompt no background process can show. This bridge runs INSIDE the
// checkout, as a child of the harness, with the access the person already
// granted the harness. So after a registration it asks the daemon whether it
// could read this tree and, only when the daemon says it could not, mines the
// two bounded things the index is built from (tracked paths, commit subjects
// with the files each touched; never contents) and ships them.
//
// Only when asked, because a daemon that can read the tree already has a
// better index than a copy, and shipping ~400 KB on every session start for
// it to be discarded would be work for nothing. The daemon's verdict is
// asynchronous (it indexes on the registration's goroutine), so this asks
// shortly after registering and once more later, then stops: a tree the
// daemon indexed in between needs nothing from here.
func shipIndexOnRegister(
	ctx context.Context, client *http.Client, url, secret string, timing shipTiming, next func(sent, reply []byte),
) func(sent, reply []byte) {
	return func(sent, reply []byte) {
		next(sent, reply)
		// THE DIRECTORY THE AGENT REGISTERED, not the one this bridge runs in.
		// register takes a cwd and update can correct it, and the daemon's
		// verdict is about that tree; a bridge started outside the checkout
		// watched its own directory and the verdict for the real one never
		// triggered a shipment. Round seven of the pre-release review.
		var tok, cwd string
		switch toolNameOf(sent) {
		case "register", "resume":
			// The directory the BOARD recorded for this agent, read from the
			// board every register and resume reply carries: `resume` takes
			// no cwd, and a register's argument is what the model typed
			// before the bridge filled it in. Round nine of the pre-release
			// review found the resume branch falling back to this bridge's
			// own directory, which need not be the agent's.
			tok = agentTokenIn(reply)
			cwd = agentCWDIn(reply, agentIDIn(reply))
			if cwd == "" {
				cwd = argIn(sent, "cwd")
			}
		case "update":
			tok, cwd = argIn(sent, "token"), argIn(sent, "cwd")
			if cwd == "" {
				return // an update that did not move the agent
			}
		default:
			return
		}
		if tok == "" {
			return
		}
		if cwd == "" {
			wd, err := os.Getwd()
			if err != nil {
				return
			}
			cwd = wd
		}
		root := repoRootOf(filepath.Clean(cwd))
		if root == "" {
			return // not a checkout; nothing to index anywhere
		}
		shipFor(ctx, client, url, secret, root, tok, timing)
	}
}

// shipments is every tree this bridge ships for and the credential each
// ships with: one shipper per root, for the life of the bridge, and carried
// across an upgrade (currentShipments, restoreShipments). It was a map local
// to the hook, so the handoff could not see it: an upgraded bridge answered
// every call and shipped nothing until the agent happened to register,
// resume or move, while a daemon restarted in between held no index for
// its tree and matching there stayed off. Round twenty-six of the
// pre-release review.
var shipments struct {
	sync.Mutex
	byRoot map[string]*shipper
}

// shipFor starts shipping for root with tok, or hands a running shipper the
// new credential.
func shipFor(ctx context.Context, client *http.Client, url, secret, root, tok string, timing shipTiming) {
	shipments.Lock()
	defer shipments.Unlock()
	if shipments.byRoot == nil {
		shipments.byRoot = map[string]*shipper{}
	}
	sh := shipments.byRoot[root]
	if sh == nil {
		sh = &shipper{token: tok}
		shipments.byRoot[root] = sh
		go shipWhenUnreadable(ctx, client, url, secret, sh, root, timing)
		return
	}
	// THE CREDENTIAL ROTATES: a resume, or a register that reattached,
	// returns a fresh token and revokes the one the shipper captured. A
	// shipment with the old one is a 401 from the daemon and no index for
	// that tree, however many times the agent re-registers. Round eight of
	// the pre-release review.
	sh.set(tok)
}

// shipHandoff is one shipment as the next image needs it.
type shipHandoff struct {
	Root    string `json:"root"`
	Token   string `json:"token,omitempty"`
	Custody string `json:"custody,omitempty"`
}

// currentShipments lists what this image ships for, sorted by root so the
// handoff is the same whichever order the shippers started in.
func currentShipments() []shipHandoff {
	shipments.Lock()
	defer shipments.Unlock()
	out := make([]shipHandoff, 0, len(shipments.byRoot))
	for root, sh := range shipments.byRoot {
		out = append(out, shipHandoff{Root: root, Token: sh.get()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return out
}

// restoreShipments restarts what the previous image was shipping for.
func restoreShipments(
	ctx context.Context, client *http.Client, url, secret string, carried []shipHandoff, timing shipTiming,
) {
	for _, s := range carried {
		if s.Root == "" || s.Token == "" {
			continue
		}
		shipFor(ctx, client, url, secret, s.Root, s.Token, timing)
	}
}

// shipper is one tree's shipment loop and the credential it ships with, which
// the hook replaces on every register or resume that hands out a new one.
type shipper struct {
	mu    sync.Mutex
	token string
}

func (s *shipper) set(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = tok
}

func (s *shipper) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// agentCWDIn reads, from the board a register or resume reply carries, the
// working directory recorded for the agent the reply names; "" when the
// reply has no board or the agent is not on it.
func agentCWDIn(reply []byte, agentID string) string {
	if agentID == "" {
		return ""
	}
	var env struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &env) != nil || len(env.Result.Content) == 0 {
		return ""
	}
	var res struct {
		Board struct {
			Agents []struct {
				ID    string `json:"id"`
				Agent struct {
					CWD string `json:"cwd"`
				} `json:"agent"`
			} `json:"agents"`
		} `json:"board"`
	}
	if json.Unmarshal([]byte(env.Result.Content[0].Text), &res) != nil {
		return ""
	}
	for _, a := range res.Board.Agents {
		if a.ID == agentID {
			return a.Agent.CWD
		}
	}
	return ""
}

// argIn reads one string argument of a tools/call, or "".
func argIn(sent []byte, key string) string {
	var m struct {
		Params struct {
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(sent, &m) != nil {
		return ""
	}
	v, _ := m.Params.Arguments[key].(string)
	return v
}

// shipSchedule is how long to wait between each look at the daemon's verdict.
//
// It has to outlast the daemon's own patience with Git. The daemon gives a
// git call four minutes (cmd/dibd gitDeadline), because on macOS a blocked
// read is a permission dialog waiting for a person, and only after that does
// it mark the tree unreadable. This used to look at three and forty-eight
// seconds and stop, so for the documented TCC hang both looks saw "indexing",
// nothing shipped, and the fallback this exists for never activated. Found
// by the pre-release review. Bounded, cheap (one GET each), and it stops the
// moment there is something to ship.
var shipSchedule = []time.Duration{
	3 * time.Second, 45 * time.Second,
	time.Minute, time.Minute, time.Minute, time.Minute, time.Minute,
}

// shipTiming is when a shipper looks at the verdict: the bounded schedule
// after registration, then the slow recheck for the life of the bridge. A
// value handed to the shipper rather than globals it reads, so a test can
// shorten it without writing under a goroutine that is reading it.
type shipTiming struct {
	schedule []time.Duration
	recheck  time.Duration
}

// defaultShipTiming is what the bridge ships on.
func defaultShipTiming() shipTiming {
	return shipTiming{schedule: shipSchedule, recheck: shipRecheckEvery}
}

// daemonGitDeadline mirrors cmd/dibd's gitDeadline, which this package cannot
// import; the test beside this holds the schedule to it.
const daemonGitDeadline = 4 * time.Minute

// shipRecheckEvery is how often, after the schedule above has run out, the
// bridge keeps looking at the daemon's verdict for as long as it lives.
//
// A supplied index is held in the daemon's memory, and a daemon restart
// (`dibs upgrade`, a reboot) loses it, while the bridge and its token go on
// working: the schedule had run out on registration, nothing asked again,
// and matching stayed unavailable for that tree until another registration
// happened to ship. One GET every few minutes per bridge is the cost of a
// verdict that can change. Round five of the pre-release review.
const shipRecheckEvery = 5 * time.Minute

// shipWhenUnreadable watches the daemon's verdict on the schedule above and
// then at shipRecheckEvery for the life of the bridge, ships whenever the
// daemon wants an index this bridge has not supplied, and says nothing on
// success: the daemon logs what it installed.
func shipWhenUnreadable(
	ctx context.Context, client *http.Client, url, secret string, sh *shipper, root string, timing shipTiming,
) {
	for i := 0; ; i++ {
		wait := timing.recheck
		if i < len(timing.schedule) {
			wait = timing.schedule[i]
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		// The daemon this bridge REGISTERED with, at the address it reached
		// it through. fetchMatchStatus builds its own from origin(), which is
		// the configured address before Supgang resolved a moved hub, so the
		// shipment went one way and every verdict poll the other. Round three
		// of the pre-release review.
		st := fetchMatchStatusCtx(ctx, client, apiBase(url), secret)
		if !shouldShip(st, root, hostID(), runtime.GOOS) {
			continue
		}
		if err := shipIndex(ctx, client, url, secret, sh.get(), root); err != nil {
			fmt.Fprintln(os.Stderr, "dibs: could not ship the index for", root+":", err)
		}
	}
}

// shouldShip decides whether this bridge still owes the daemon an index
// for root: the daemon wants one for that tree, and does not already
// hold one this machine shipped.
//
// SPELLED THE WAY IT WAS SHIPPED. The upload converts the root to its
// portable form and the daemon keys its status by that, while this asked
// with the native one: on Windows the two never matched, so a bridge
// mined and uploaded the whole repository every five minutes for a
// shipment it had already made, and the daemon's fingerprint check threw
// the result away after the work and the transfer were done. Round
// fifty-two of the pre-release review, on round forty-two's own fix,
// which converted what goes out and left what comes back compared the
// other way. Separated from the ticker so the decision can be tested:
// the loop it lived in cannot.
func shouldShip(st matchStatusJSON, root, own, goos string) bool {
	asked := spellFor(goos, root)
	return wantsIndex(st, asked) && !suppliedFor(st, asked, own)
}

// suppliedFor reports whether the daemon already holds a shipped index for
// this root FROM THIS MACHINE: after one shipment the verdict still lists
// the tree (it is still one the daemon cannot read), and Supplied is what
// says it is served. A path repeats across machines and an index is served
// only to the machine it was shipped from, so another machine's index at
// this path is not ours: shipping then gets the daemon's plain refusal
// (one path holds one tree) instead of silence. Round twelve of the
// pre-release review.
func suppliedFor(st matchStatusJSON, root, own string) bool {
	if _, ok := st.Supplied[root]; !ok {
		return false
	}
	if st.Host == "" && st.SuppliedHosts == nil {
		return true // a daemon from before indexes were per machine: one machine, ours
	}
	by := st.SuppliedHosts[root]
	if by == "" {
		by = st.Host // shipped from the daemon's own machine
	}
	if own == "" {
		own = st.Host // this bridge asserts nothing: it is on the daemon's machine
	}
	return by == own
}

// wantsIndex reads the daemon's verdict: it tried this tree and could not
// read it. A tree it indexed, is indexing, or has not looked at yet is not
// one to ship for.
func wantsIndex(st matchStatusJSON, root string) bool {
	for _, tree := range st.Unreadable {
		if tree == root || underDir(tree, root) {
			return true
		}
	}
	// A tree on another machine: unreadable here by definition, and never
	// tried, so it is listed apart. This bridge is on that machine when the
	// root matches. Round four of the pre-release review.
	for _, tree := range st.Remote {
		if tree == root || underDir(tree, root) {
			return true
		}
	}
	return false
}

// portablePayload spells a shipment's paths the way every other path from
// this bridge is spelled, so the root it names is the root the agent's own
// registration recorded.
//
// The daemon refuses a shipment whose root is not the root it holds for
// that agent, and this sent the native `C:\work\repo` against a
// registration of `C:/work/repo`: 403 every time, so a Windows checkout
// could never ship the index that is the only way its tree gets matched at
// all. Round forty's fix taught the HUB to accept the portable spelling and
// left the bridge sending the native one, which is half a path. The
// platform is a parameter so a test on any machine can ask what a Windows
// bridge sends. Round forty-two of the pre-release review.
func portablePayload(goos string, p *overlap.Payload) {
	if p == nil {
		return
	}
	p.Root = spellFor(goos, p.Root)
	p.RepoDir = spellFor(goos, p.RepoDir)
}

func shipIndex(ctx context.Context, client *http.Client, url, secret, token, root string) error {
	ctx = fenceBackgroundCredential(ctx, token)
	mctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	payload, err := overlap.Ship(mctx, root, overlap.DefaultCoChangeOptions)
	if err != nil {
		return err
	}
	// The project's identity as this side reads it, so the daemon can pair
	// this index with another clone's. Its word, and used only for that.
	payload.RepoDir, payload.RepoRemote, payload.RepoRoots, _ = paths.Identify(root).Identity()
	portablePayload(runtime.GOOS, payload)
	body, err := json.Marshal(struct {
		Token string `json:"token"`
		*overlap.Payload
	}{token, payload})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(mctx, http.MethodPost, indexURL(url), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", secret)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Accepted bool   `json:"accepted"`
		Error    string `json:"error"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("daemon answered %d with no readable verdict: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || !out.Accepted {
		why := out.Error
		if why == "" {
			why = out.Reason
		}
		return fmt.Errorf("daemon did not take it (%d): %s", resp.StatusCode, why)
	}
	return nil
}

// indexURL is the /api/index beside the /mcp the bridge already talks to.
func indexURL(mcpURL string) string {
	return apiBase(mcpURL) + "/api/index"
}

// apiBase is the daemon's origin as reached through its MCP URL.
func apiBase(mcpURL string) string {
	if len(mcpURL) >= 4 && mcpURL[len(mcpURL)-4:] == "/mcp" {
		return mcpURL[:len(mcpURL)-4]
	}
	return mcpURL
}
