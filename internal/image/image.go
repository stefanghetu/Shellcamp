// Package image builds the rootfs images of the native driver from the Dockerfiles in images/, and checks them.
// See IMAGES.md for the layout.
package image

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// Root is where the daemon looks for images by default
const Root = "/var/lib/shellcamp/images"

// firstUID is root inside a sandbox, everything in a rootfs is moved up by it. A variable for the tests.
var firstUID = 100000

const manifestFile = "image.json"

// Manifest is image.json. In images/ it's written by hand, next to a built rootfs it also has the digest and size.
type Manifest struct {
	Slug        string `json:"slug,omitempty"` // the name of the directory
	Version     string `json:"version"`
	Base        string `json:"base,omitempty"` // slug:version of the layer below
	Description string `json:"description"`
	Digest      string `json:"digest,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
}

func (m Manifest) Name() string { return m.Slug + ":" + m.Version }

var (
	slugFormat    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,48}$`)
	versionFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

func dir(root, name string) (string, error) {
	slug, version, _ := strings.Cut(name, ":")
	if !slugFormat.MatchString(slug) || !versionFormat.MatchString(version) {
		return "", fmt.Errorf("%q is not a slug:version", name)
	}
	return filepath.Join(root, slug, version), nil
}

func read(path string) (m Manifest, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// Build makes the image of a directory with a Dockerfile and an image.json. It needs root and docker.
// A version that is already there is only replaced with force: sandboxes may be running on it.
func Build(src, root string, force bool) (Manifest, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return Manifest{}, err
	}
	m, err := read(filepath.Join(src, manifestFile))
	if err != nil {
		return m, err
	}
	m.Slug = filepath.Base(src)
	dst, err := dir(root, m.Name())
	if err != nil {
		return m, err
	}
	if _, err := os.Stat(filepath.Join(dst, "rootfs")); err == nil && !force {
		return m, fmt.Errorf("%s is already there; give it a new version, or stop shellcampd and use -force", m.Name())
	}
	if m.Base != "" {
		if err := Verify(root, m.Base); err != nil {
			return m, fmt.Errorf("base: %w", err)
		}
	}
	if err := run("docker", "build", "-q", "-t", m.Name(), src); err != nil {
		return m, fmt.Errorf("docker build %s: %w", m.Name(), err)
	}
	next := filepath.Join(dst, "new")
	if err := os.RemoveAll(next); err != nil { // of a build cut short
		return m, err
	}
	if err := os.MkdirAll(next, 0o755); err != nil {
		return m, err
	}
	defer os.RemoveAll(next)
	if err := os.Chown(next, firstUID, firstUID); err != nil {
		return m, err
	}
	if err := run("bash", "-c", unpack, "unpack", m.Name(), next, strconv.Itoa(firstUID)); err != nil {
		return m, fmt.Errorf("unpack %s: %w", m.Name(), err)
	}
	if m.Digest, m.SizeBytes, err = digest(next); err != nil {
		return m, err
	}
	rootfs := filepath.Join(dst, "rootfs")
	if err := os.RemoveAll(rootfs); err != nil {
		return m, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, err
	}
	if err := os.WriteFile(filepath.Join(dst, manifestFile), append(raw, '\n'), 0o644); err != nil {
		return m, err
	}
	return m, os.Rename(next, rootfs)
}

// unpack puts a docker image ($1) in a directory ($2). tar runs in a user namespace, so root in the image
// becomes uid $3 here and a bad archive can't write anywhere else as root. The driver makes its own /dev.
const unpack = `set -eo pipefail
c=$(docker create "$1" sh)
trap 'docker rm "$c" >/dev/null' EXIT
docker export "$c" | unshare --map-users=0:$3:65536 --map-groups=0:$3:65536 --setuid 0 --setgid 0 tar -x --exclude='dev/*' -C "$2"`

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// digest covers the names, modes, owners and contents of a rootfs, but not the times, which change on every build.
func digest(rootfs string) (sum string, size int64, err error) {
	h := sha256.New()
	// WalkDir goes in lexical order, so the same files give the same digest
	err = filepath.WalkDir(rootfs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var content string
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			content, err = os.Readlink(path)
		case info.Mode().IsRegular():
			var b []byte
			b, err = os.ReadFile(path)
			size += int64(len(b))
			content = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		_, err = fmt.Fprintf(h, "%q %s %d %d %q\n", strings.TrimPrefix(path, rootfs), info.Mode(), int(st.Uid)-firstUID, int(st.Gid)-firstUID, content)
		return err
	})
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), size, err
}

// Verify checks that an image is as it was built, and the ones below it too.
func Verify(root, name string) error {
	d, err := dir(root, name)
	if err != nil {
		return err
	}
	m, err := read(filepath.Join(d, manifestFile))
	if err != nil {
		return err
	}
	sum, _, err := digest(filepath.Join(d, "rootfs"))
	if err != nil {
		return err
	}
	if sum != m.Digest {
		return fmt.Errorf("%s: the files changed since the build", name)
	}
	if m.Base != "" {
		if err := Verify(root, m.Base); err != nil {
			return fmt.Errorf("%s is on top of %w", name, err)
		}
	}
	return nil
}

// List has the names of the built images
func List(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", manifestFile))
	var names []string
	for _, p := range paths {
		version := filepath.Dir(p)
		names = append(names, filepath.Base(filepath.Dir(version))+":"+filepath.Base(version))
	}
	return names, err
}
