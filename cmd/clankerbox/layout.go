package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Data layout, all under one directory the user can rm -rf:
//
//	~/.local/share/clankerbox/
//	  current                 active version hash
//	  versions/<hash>/        vmlinux rootfs-debian.squashfs
//	                          rootfs-arch.squashfs initrd.cpio
//	                          (hash = sha256 over the embedded build recipes;
//	                          one version carries every rootfs flavor)
//	  envs/<name>/            disk.qcow2 (persistent upper) + meta (base pin)
//	  runs/<id>/              disk.img exec.sh exitcode live(lock)
//	  lock-<env>.lock         per-env flock; .lock-build guards builds/prune
//
// Transient while installing a version: current.next, versions/<hash>.partial.
// A version dir counts as complete only once it holds .done (see build.go).
//
// Config lives in ~/.config/clankerbox/config.toml, env configs in envs/.

func dataDir() string {
	if d := os.Getenv("CLANKERBOX_DATA"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "clankerbox")
}

func configDir() string {
	if c := os.Getenv("CLANKERBOX_CONFIG"); c != "" {
		return c
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "clankerbox")
}

func currentVersion() (string, error) {
	b, err := os.ReadFile(filepath.Join(dataDir(), "current"))
	if err != nil {
		return "", fmt.Errorf("no artifacts yet (no %s): the first clankerbox here builds them, or run clankerbox update", filepath.Join(dataDir(), "current"))
	}
	return strings.TrimSpace(string(b)), nil
}

type artifacts struct {
	Hash   string
	Dir    string
	Kernel string
	Rootfs string
	Initrd string
}

// rootfsFlavors are the guest distributions a version can boot; the first
// is the product default everywhere a flavor is not chosen (the fallback
// sites below all read rootfsFlavors[0], so the literal lives only here).
var rootfsFlavors = []string{"debian", "arch"}

func validRootfs(s string) bool {
	for _, f := range rootfsFlavors {
		if s == f {
			return true
		}
	}
	return false
}

func resolveArtifacts(flavor string) (*artifacts, error) {
	h, err := currentVersion()
	if err != nil {
		return nil, err
	}
	return resolveArtifactsFor(h, flavor)
}

// resolveArtifactsOK is the non-fatal probe doctor uses.
func resolveArtifactsOK(flavor string) (*artifacts, bool) {
	a, err := resolveArtifacts(flavor)
	return a, err == nil
}

func resolveArtifactsFor(hash, flavor string) (*artifacts, error) {
	if !validRootfs(flavor) {
		return nil, fmt.Errorf("unknown rootfs flavor %q (have: %s)", flavor, strings.Join(rootfsFlavors, ", "))
	}
	a := &artifacts{Hash: hash, Dir: filepath.Join(dataDir(), "versions", hash)}
	a.Kernel = filepath.Join(a.Dir, "vmlinux")
	a.Rootfs = filepath.Join(a.Dir, "rootfs-"+flavor+".squashfs")
	a.Initrd = filepath.Join(a.Dir, "initrd.cpio")
	// pre-flavor versions (built before rootfs-arch existed) only carry
	// rootfs.squashfs; env pins to those keep booting Debian.
	if flavor == "debian" && !fileExists(a.Rootfs) {
		a.Rootfs = filepath.Join(a.Dir, "rootfs.squashfs")
	}
	for _, p := range []string{a.Kernel, a.Rootfs, a.Initrd} {
		if !fileExists(p) {
			return nil, fmt.Errorf("artifact %s missing from version %s: run clankerbox update, or rebase this env", p, hash)
		}
	}
	return a, nil
}

func runsDir() string { return filepath.Join(dataDir(), "runs") }

type runPaths struct {
	ID       string
	Dir      string
	Disk     string // upper: runs/<id>/disk.img (raw) or an env's disk.qcow2 (set by boot)
	Exec     string
	Exitcode string
}

func newRunPaths(id string) *runPaths {
	d := filepath.Join(runsDir(), id)
	return &runPaths{
		ID:       id,
		Dir:      d,
		Disk:     filepath.Join(d, "disk.img"),
		Exec:     filepath.Join(d, "exec.sh"),
		Exitcode: filepath.Join(d, "exitcode"),
	}
}

// cleanStaleRuns removes run dirs older than a day (the exit path deletes
// its own, so leftovers come from a crashed CLI). A live run can outlive
// the threshold, so its flock (lockRun) decides, not the clock.
func cleanStaleRuns() {
	ds, err := os.ReadDir(runsDir())
	if err != nil {
		return
	}
	keep := time.Now().Add(-24 * time.Hour)
	for _, d := range ds {
		if !d.IsDir() {
			continue
		}
		info, err := d.Info()
		if err != nil || info.ModTime().After(keep) {
			continue
		}
		p := filepath.Join(runsDir(), d.Name())
		if runIsLive(p) {
			continue
		}
		_ = os.RemoveAll(p)
	}
}

// runIsLive reports whether some clankerbox still holds <dir>/live.
func runIsLive(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "live"), os.O_RDWR, 0)
	if err != nil {
		return false // no lock file: nothing owns it
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// lockRun marks a run directory as alive so cleanStaleRuns can never yank
// a live run (9p exports and the exitcode channel) out from under a VM.
func lockRun(p *runPaths) (func(), error) {
	f, err := os.OpenFile(filepath.Join(p.Dir, "live"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("run %s is already owned by another clankerbox", p.ID)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func lockPath(env string) string {
	return filepath.Join(dataDir(), "lock-"+sanitize(env)+".lock")
}

// lockBuild guards the artifact bootstrap and prune. It sits OUTSIDE the
// env lock namespace on purpose: an env literally named "build" would
// otherwise collide with lock-build.lock and cross-wire VM runs against
// artifact builds.
func lockBuild(busyMsg string) (func(), error) {
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dataDir(), ".lock-build"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New(busyMsg)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// lockEnv takes the per-env flock (never blocks); a second clankerbox
// refuses rather than corrupting the shared upper disk. busyMsg is the refusal.
func lockEnv(env, busyMsg string) (func(), error) {
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath(env), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New(busyMsg)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

func listVersions() ([]string, error) {
	ds, err := os.ReadDir(filepath.Join(dataDir(), "versions"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range ds {
		if d.IsDir() {
			out = append(out, d.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}
