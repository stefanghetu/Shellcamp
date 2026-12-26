package image

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// put makes a built image by hand, owned by whoever runs the test
func put(t *testing.T, root string, m Manifest) string {
	t.Helper()
	d := filepath.Join(root, m.Slug, m.Version)
	if err := os.MkdirAll(filepath.Join(d, "rootfs/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "rootfs/bin/sh"), []byte("#!"), 0o755)
	os.Symlink("sh", filepath.Join(d, "rootfs/bin/bash"))
	var err error
	if m.Digest, m.SizeBytes, err = digest(filepath.Join(d, "rootfs")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(d, manifestFile), raw, 0o644)
	return d
}

func TestVerify(t *testing.T) {
	old := firstUID
	firstUID = os.Getuid()
	t.Cleanup(func() { firstUID = old })
	root := t.TempDir()
	base := put(t, root, Manifest{Slug: "base", Version: "1"})
	put(t, root, Manifest{Slug: "tools", Version: "2", Base: "base:1"})
	put(t, root, Manifest{Slug: "alone", Version: "1", Base: "missing:1"})

	fails := func(name, want string) {
		t.Helper()
		if err := Verify(root, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	if err := Verify(root, "tools:2"); err != nil {
		t.Fatal(err)
	}
	if names, _ := List(root); len(names) != 3 || names[1] != "base:1" {
		t.Fatalf("names = %v", names)
	}
	fails("alone:1", "no such file")
	fails("../base:1", "not a slug:version")
	fails("base:..", "not a slug:version")
	fails("base", "not a slug:version")

	sh := filepath.Join(base, "rootfs/bin/sh")
	os.Chmod(sh, 0o700)
	fails("base:1", "changed")
	os.Chmod(sh, 0o755)
	os.WriteFile(sh, []byte("!#"), 0o755)
	fails("tools:2", "tools:2 is on top of base:1: the files changed")
}
