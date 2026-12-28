// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Supported reports an implemented, kernel-authenticated local transport.
func Supported() bool { return true }

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && uint64(st.Uid) == uint64(os.Geteuid()) // #nosec G115 -- Unix euid is nonnegative.
}

// CheckDir checks the final directory through a no-follow descriptor. Ancestor
// spelling aliases are permitted; the connected peer is verified separately.
func CheckDir(dir string, create bool) error {
	f, info, err := openProfileDirectory(dir, create)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := privateDirectoryAccess(dir, f, info); err != nil {
		return err
	}
	return checkAuthorityFiles(dir)
}

// CheckDirectoryBoundary checks only a real owned 0700 directory, its ACLs
// and trusted ancestors. It does not inspect child authority/credential files;
// profile admission must continue to use CheckDir or InspectDirectory instead.
func CheckDirectoryBoundary(dir string) error {
	f, info, err := openProfileDirectory(dir, false)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return privateDirectoryAccess(dir, f, info)
}

// EnsurePrivateDirectoryLeaf checks an existing private directory or creates
// only its final component under an existing, trusted parent.
func EnsurePrivateDirectoryLeaf(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("choose an absolute path for the private directory")
	}
	dir = filepath.Clean(dir)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return CheckDirectoryBoundary(dir)
	}
	if err := createPrivateDirectoryLeaf(dir); err != nil {
		return err
	}
	return CheckDirectoryBoundary(dir)
}

func createPrivateDirectoryLeaf(dir string) error {
	parent, err := trustedPath(filepath.Dir(dir))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("private directory parent is missing: %w; prepare it with mkdir -p -m 700 %s",
			err, literalPath(filepath.Dir(dir)))
	}
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// A concurrent creator may have won. The caller rechecks the leaf
	// without following a symlink, regardless of who created it.
	if err := root.Mkdir(filepath.Base(dir), 0o700); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func privateDirectoryAccess(dir string, f *os.File, info os.FileInfo) error {
	if info.Mode().Perm() != 0o700 {
		return directoryModeError(dir)
	}
	if err := checkDirectoryACL(f, true); err != nil {
		return err
	}
	if err := checkAncestors(filepath.Clean(dir), info); err != nil {
		return err
	}
	return nil
}

func openProfileDirectory(dir string, create bool) (*os.File, os.FileInfo, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, nil, errors.New("local IPC requires a nonempty absolute data-directory path; " +
			"select this board's absolute DIBS_DIR or service pin, never the current working directory")
	}
	// File and socket paths use filepath.Join, which cleans the directory
	// spelling first. Validate that same object: a symlink followed by /.. can
	// otherwise make Open inspect a different directory from the credential IO.
	dir = filepath.Clean(dir)
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, err
		}
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return nil, nil, fmt.Errorf("data directory %s is not a real no-follow directory: %w; "+
				"run ls -ld %s and select its physical private directory; never chmod or chown through a symlink",
				dir, err, literalPath(dir))
		}
		return nil, nil, fmt.Errorf("open private data directory %s without following a symlink: %w; "+
			"select its real private directory, then %s", dir, err, directoryRepair(dir))
	}
	f := os.NewFile(uintptr(fd), dir)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.IsDir() || !owned(info) {
		_ = f.Close()
		st := info.Sys().(*syscall.Stat_t)
		if os.Geteuid() == 0 && st.Uid != 0 {
			return nil, nil, fmt.Errorf("data directory %s belongs to uid %d, not root; run without sudo "+
				"as that board's OS user; the daemon accepts only its own UID on local IPC", dir, st.Uid)
		}
		return nil, nil, fmt.Errorf("data directory %s has mode %04o, uid %d, gid %d; %w",
			dir, info.Mode().Perm(), st.Uid, st.Gid, directoryModeError(dir))
	}
	return f, info, nil
}

func directoryModeError(dir string) error {
	return fmt.Errorf("data directory %s must be owned by this user with mode 0700; %s", dir, directoryRepair(dir))
}

func directoryRepair(dir string) string {
	dir = filepath.Clean(dir)
	return fmt.Sprintf("run chmod 700 %s; if its owner is not uid %d, first run sudo chown %d:%d %s",
		literalPath(dir), os.Geteuid(), os.Geteuid(), os.Getegid(), literalPath(dir))
}

func literalPath(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'" }

func credentialRepair(path string) string {
	return fmt.Sprintf("for a verified regular file run chmod 600 %s; if its owner is not uid %d, "+
		"first run sudo chown %d:%d %s; never repair a symlink in place",
		literalPath(path), os.Geteuid(), os.Geteuid(), os.Getegid(), literalPath(path))
}

// A private final directory is insufficient if another OS user can rename it
// from its parent. Root/current-user ownership and non-writable ancestors (or
// a trusted sticky directory such as /tmp) make the pathname stable against
// the other-UID adversary while ordinary path I/O opens this profile's files.
func checkAncestors(dir string, final os.FileInfo) error {
	resolved, err := trustedPath(dir)
	if err != nil {
		return err
	}
	current, err := os.Stat(resolved)
	if err != nil || !os.SameFile(final, current) {
		return errors.New("data directory changed during validation; inspect its parent and retry")
	}
	return nil
}

// Follow each alias only after checking the directory containing it. Checking
// just the final resolved ancestry would hide an attacker-controlled alias,
// including a second alias inside the first one's target spelling.
func trustedPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = cwd + string(filepath.Separator) + path
	}
	w := pathWalk{current: string(filepath.Separator), parts: strings.Split(path, string(filepath.Separator))}
	for len(w.parts) != 0 {
		if err := w.step(); err != nil {
			return "", err
		}
	}
	return w.current, nil
}

type pathWalk struct {
	current string
	parts   []string
	links   int
}

func (w *pathWalk) step() error {
	part := w.parts[0]
	w.parts = w.parts[1:]
	if part == "" || part == "." {
		return nil
	}
	if part == ".." {
		w.current = filepath.Dir(w.current)
		return nil
	}
	next := filepath.Join(w.current, part)
	info, err := os.Lstat(next)
	if err != nil {
		return err
	}
	if !trustedPathOwner(info) {
		return unsafeAncestor(next)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		w.links++
		if w.links > 255 {
			return errors.New("too many data-directory aliases; choose a direct private profile path")
		}
		target, err := os.Readlink(next)
		if err != nil {
			return err
		}
		if filepath.IsAbs(target) {
			w.current = string(filepath.Separator)
		}
		w.parts = append(strings.Split(target, string(filepath.Separator)), w.parts...)
		return nil
	}
	if !info.IsDir() || (info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
		return unsafeAncestor(next)
	}
	if err := checkAncestorACL(next, info); err != nil {
		return err
	}
	w.current = next
	return nil
}

func trustedPathOwner(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == 0 || uint64(st.Uid) == uint64(os.Geteuid())) // #nosec G115 -- euid is nonnegative.
}

func unsafeAncestor(path string) error {
	return fmt.Errorf("data directory ancestor %s can be replaced by another OS user; "+
		"move this profile beneath your own private home or a root-owned sticky temporary directory", path)
}

func checkSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &notListening{socketError(path, err)}
		}
		return socketError(path, err)
	}
	if info.Mode()&os.ModeSocket == 0 || !owned(info) || info.Mode().Perm() != 0o600 {
		return socketError(path, errors.New("endpoint must be a socket owned by this user with mode 0600"))
	}
	return nil
}

// Dial verifies filesystem authority and then the actual connected peer before
// the returned connection can carry headers, bodies, tickets or credentials.
func Dial(ctx context.Context, dir string) (net.Conn, error) {
	if err := CheckDir(dir, false); err != nil {
		return nil, err
	}
	path := Path(dir)
	if err := checkSocket(path); err != nil {
		return nil, err
	}
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, socketError(path, err)
	}
	if err := verifyPeer(conn); err != nil {
		_ = conn.Close()
		return nil, socketError(path, err)
	}
	return conn, nil
}

func verifyPeer(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("local IPC requires a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var peerErr error
	// #nosec G115 -- a live socket fd fits int.
	if err := raw.Control(func(fd uintptr) { peerErr = peerIsUser(int(fd)) }); err != nil {
		return err
	}
	return peerErr
}

func peerPID(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	// #nosec G115 -- a live socket fd fits int.
	if err := raw.Control(func(fd uintptr) { pid = kernelPeerPID(int(fd)) }); err != nil {
		return 0
	}
	return pid
}

// Listen never steals an existing live endpoint. A stale owned socket is
// removed only after a refused connection and an unchanged inode check.
func Listen(dir string) (net.Listener, error) {
	if err := CheckDir(dir, true); err != nil {
		return nil, err
	}
	path := Path(dir)
	old, err := os.Lstat(path)
	if err == nil {
		if err := checkSocket(path); err != nil {
			return nil, err
		}
		c, dialErr := net.DialTimeout("unix", path, 250*time.Millisecond)
		if dialErr == nil {
			_ = c.Close()
			return nil, fmt.Errorf("local IPC %s is already serving; stop this data directory's existing daemon first", path)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, socketError(path, dialErr)
		}
		now, statErr := os.Lstat(path)
		if statErr != nil || !os.SameFile(old, now) {
			return nil, socketError(path, errors.New("endpoint changed while checking it; inspect the data directory and retry"))
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return listenPrepared(dir, path)
}

type listener struct {
	*net.UnixListener
	path  string
	inode os.FileInfo
}

// The kernel bound a private preparation name, which is no longer a route.
// Callers must continue to see the fixed, published endpoint.
func (l *listener) Addr() net.Addr { return &net.UnixAddr{Name: l.path, Net: "unix"} }

func (l *listener) Close() error {
	err := l.UnixListener.Close()
	removeSocketIfSame(l.path, l.inode)
	return err
}
