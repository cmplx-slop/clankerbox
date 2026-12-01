package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/cmplx-slop/clankerbox/builder"
)

// Artifact bootstrap. The CLI carries its own build recipes (embedded in
// the builder package), so a bare `go install` binary is the complete
// distribution: the first run builds kernel+rootfs+initramfs fresh in
// Docker, files them under the content-addressed store, seeds the starter
// config, and the boot proceeds.

// ensureArtifacts is called before every boot: once a version is filed,
// it is a single file read.
func ensureArtifacts() error {
	seedConfigWarn() // a deleted config.toml is re-seeded on any run
	if _, err := currentVersion(); err == nil {
		return nil
	}
	_, err := buildArtifacts()
	return err
}

// buildArtifacts stages the embedded recipes as a docker build context,
// runs the build, and files the output atomically. Returns the version
// hash it made current.
func buildArtifacts() (string, error) {
	seedConfigWarn()
	release, err := lockBuild("another clankerbox is building artifacts right now")
	if err != nil {
		return "", err
	}
	defer release()

	hash := builder.Hash()
	verDir := filepath.Join(dataDir(), "versions", hash)
	if installed(verDir) {
		// recipes unchanged since the last build — just repoint current
		if err := setCurrent(hash); err != nil {
			return "", err
		}
		fmt.Printf("clankerbox: artifacts already built (version %s)\n", shortHash(hash))
		return hash, nil
	}

	if err := preflightBuild(); err != nil {
		return "", err
	}
	fmt.Fprintln(os.Stderr, "clankerbox: building artifacts in docker — the first build is slow (kernel ~45 min cold, minutes with a warm build cache)")

	// Staging lives under dataDir so filing is a same-filesystem rename —
	// the artifacts are hundreds of MB and $TMPDIR is often tmpfs.
	staging, err := os.MkdirTemp(dataDir(), ".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)

	ctxDir, err := os.MkdirTemp(dataDir(), ".ctx-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(ctxDir)
	ctx, dockerfile, err := builder.WriteContext(ctxDir)
	if err != nil {
		return "", err
	}

	bxr := os.Getenv("CLANKERBOX_BUILDER")
	if bxr == "" {
		bxr = "clankerbox"
	}
	if exec.Command("docker", "buildx", "inspect", bxr).Run() != nil {
		if out, err := exec.Command("docker", "buildx", "create", "--name", bxr, "--driver", "docker-container").CombinedOutput(); err != nil {
			return "", fmt.Errorf("buildx create: %w: %s", err, trimOut(out))
		}
	}
	build := exec.Command("docker", "buildx", "build",
		"--builder", bxr,
		"-f", dockerfile,
		"--output", "type=local,dest="+staging,
		ctx)
	build.Stderr = os.Stderr // build progress belongs to the user
	build.Stdout = os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("artifact build failed: %w", err)
	}

	// File atomically: a half-written version dir must never be visible
	// under its final name, and "present" must mean "complete" — the
	// .done marker written last is what the installed() fast path trusts
	// (same lesson as 0-byte qemu-img leftovers: size/existence alone lies).
	partial := verDir + ".partial"
	_ = os.RemoveAll(partial)
	if err := os.MkdirAll(partial, 0o755); err != nil {
		return "", err
	}
	for _, name := range []string{"vmlinux", "rootfs-debian.squashfs", "rootfs-arch.squashfs", "initrd.cpio"} {
		if err := fileInto(partial, filepath.Join(staging, name)); err != nil {
			_ = os.RemoveAll(partial)
			return "", err
		}
	}
	done, err := os.Create(filepath.Join(partial, ".done"))
	if err != nil {
		_ = os.RemoveAll(partial)
		return "", err
	}
	_ = done.Sync()
	_ = done.Close()
	if err := os.Rename(partial, verDir); err != nil {
		_ = os.RemoveAll(partial)
		if !installed(verDir) {
			return "", fmt.Errorf("filing version %s: %w", shortHash(hash), err)
		}
		// a concurrent builder won and completed: fine
	}
	if err := setCurrent(hash); err != nil {
		return "", err
	}
	fmt.Printf("clankerbox: installed version %s\n", shortHash(hash))
	return hash, nil
}

// installed reports whether a version dir holds a COMPLETE filing.
func installed(verDir string) bool {
	if !fileExists(filepath.Join(verDir, ".done")) {
		return false
	}
	for _, name := range []string{"vmlinux", "rootfs-debian.squashfs", "rootfs-arch.squashfs", "initrd.cpio"} {
		if !fileExists(filepath.Join(verDir, name)) {
			return false
		}
	}
	return true
}

// fileInto moves src into the partial version dir, fsyncing the content
// before it can be renamed into place; falls back to copy across devices.
func fileInto(partialDir, src string) error {
	dest := filepath.Join(partialDir, filepath.Base(src))
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("build output missing %s: %w", filepath.Base(src), err)
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// preflightBuild: what docker needs, with actionable hints.
func preflightBuild() error {
	if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("docker is required to build artifacts (install docker)")
	}
	if err := exec.Command("docker", "buildx", "version").Run(); err != nil {
		return fmt.Errorf("docker buildx is required (install the buildx plugin)")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		return fmt.Errorf("the docker daemon is not reachable")
	}
	return nil
}

// setCurrent repoints `current` atomically (text file, not a symlink).
func setCurrent(hash string) error {
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return err
	}
	next := filepath.Join(dataDir(), "current.next")
	if err := os.WriteFile(next, []byte(hash+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(next, filepath.Join(dataDir(), "current"))
}

const starterConfig = `# clankerbox
memory = "2G"
smp = 4
disk = "8G"

# guest distribution for the read-only root: "debian" or "arch"
rootfs = "debian"

# default agent for clankerbox here (opencode, claude-code, codex, pi, …)
agent = ""

[network]
# vmgate carries all guest traffic through a WireGuard tunnel; point this at
# a wg-quick configuration file, or set disable = true for an offline VM.
# vpn = "~/.config/clankerbox/wg.conf"
disable = true
`

// seedConfigWarn writes the starter config on first contact. A failure is
// a warning, not a failed run: the built-in defaults are identical to the
// starter, so the user only loses their editability of it. Comment text
// is hand-written because the TOML encoder emits none (see setDefaultEnv).
func seedConfigWarn() {
	path := configPath()
	if fileExists(path) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "clankerbox: warning: could not seed %s: %v\n", path, err)
		return
	}
	if err := os.WriteFile(path, []byte(starterConfig), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "clankerbox: warning: could not seed %s: %v\n", path, err)
	}
}

func trimOut(b []byte) string {
	s := string(b)
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}
