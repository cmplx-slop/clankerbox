package builder

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCompleteEmbed guards the hash-coverage promise: every regular,
// non-Go file in this directory must be embedded — otherwise it is
// silently absent from both the build context and the artifact identity.
func TestCompleteEmbed(t *testing.T) {
	want := map[string]bool{}
	ds, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		n := d.Name()
		if d.IsDir() || filepath.Ext(n) == ".go" || n[0] == '.' || n[0] == '_' {
			continue
		}
		want[n] = false
		if n != "Dockerfile" {
			// checkout modes matter too: developer (and harness) builds run
			// docker from this directory, where COPY preserves these bits
			if fi, err := d.Info(); err != nil {
				t.Fatal(err)
			} else if fi.Mode().Perm()&0o111 == 0 {
				t.Errorf("%s is not executable in the checkout (exit 126 in-image)", n)
			}
		}
	}
	for _, f := range Files() {
		want[f.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("%s is not embedded — add it to the go:embed pattern or it drifts out of the artifact hash", name)
		}
	}
}

// TestStagedExecutable: the build stages execute the recipes directly;
// COPY preserves context modes, so staged files must be 0755 (0600 here
// showed up as exit 126 inside the image).
func TestStagedExecutable(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := WriteContext(dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range Files() {
		fi, err := os.Stat(filepath.Join(dir, "builder", f.Name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("staged %s mode %v: not executable", f.Name, fi.Mode().Perm())
		}
	}
}
