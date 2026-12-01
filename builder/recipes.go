// Package builder carries the artifact recipes to the machine that runs
// them: the CLI embeds this directory and synthesizes the Docker build
// context at runtime, so `go install` of a single binary is the complete
// distribution. The build logic itself stays in the shell recipes (they
// run inside the Docker stages); this file only embeds, hashes, and
// stages them.
package builder

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// The embed pattern is deliberately narrow (top-level Dockerfile,
// initramfs-init, and *.sh): anything added here must match one of those
// names to ride along — a new extension or subdir would be silently absent
// from both the build context and the artifact hash.
//
//go:embed Dockerfile initramfs-init *.sh
var recipes embed.FS

// File is one embedded recipe.
type File struct {
	Name string
	Data []byte
}

// Files returns every recipe sorted by name — the order defines the hash.
// The embed FS is fixed at compile time, so any read failure means the
// binary itself is broken; panic rather than hash a silently smaller set.
func Files() []File {
	var out []File
	err := fs.WalkDir(recipes, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := recipes.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, File{Name: p, Data: data})
		return nil
	})
	if err != nil {
		panic("embedded recipes unreadable: " + err.Error())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Hash is the artifact content hash: sha256 over every recipe's name and
// bytes. It deliberately covers ONLY the recipes — rebuilding the CLI
// must not orphan env pins; only recipe changes rebake artifacts.
func Hash() string {
	h := sha256.New()
	for _, f := range Files() {
		h.Write([]byte(f.Name))
		h.Write([]byte{0})
		h.Write(f.Data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// WriteContext stages the recipes into dir as a Docker build context:
// the files land under <dir>/builder/ so the Dockerfile's COPY paths
// resolve, and the Dockerfile itself is at <dir>/builder/Dockerfile.
// Mode 0755 is load-bearing: COPY preserves context file modes, and the
// stages execute these scripts directly (0600 here = exit 126 there).
func WriteContext(dir string) (ctxDir string, dockerfile string, err error) {
	for _, f := range Files() {
		if err := writeFileBytes(dir+"/builder/"+f.Name, f.Data); err != nil {
			return "", "", err
		}
	}
	return dir, dir + "/builder/Dockerfile", nil
}

func writeFileBytes(dest string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o755)
}
