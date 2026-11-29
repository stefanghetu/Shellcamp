package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

func (d *Driver) ReadFile(ctx context.Context, id, p string) ([]byte, error) {
	for range 8 { // follow at most 8 symlinks, docker cp does not
		res, err := d.c.CopyFromContainer(ctx, name(id), client.CopyFromContainerOptions{SourcePath: p})
		if errdefs.IsNotFound(err) { // docker says not found for a missing container too
			if _, err := d.c.ContainerInspect(ctx, name(id), client.ContainerInspectOptions{}); errdefs.IsNotFound(err) {
				return nil, sandbox.ErrNotFound
			}
			return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
		}
		if err != nil {
			return nil, err
		}
		tr := tar.NewReader(res.Content) // docker sends the file as a tar archive
		h, err := tr.Next()
		if err != nil {
			res.Content.Close()
			return nil, err
		}
		if h.Typeflag == tar.TypeSymlink {
			res.Content.Close()
			if path.IsAbs(h.Linkname) {
				p = h.Linkname
			} else {
				p = path.Join(path.Dir(p), h.Linkname)
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxFileSize))
		res.Content.Close()
		return data, err
	}
	return nil, fmt.Errorf("%s: too many symlinks", p)
}

func (d *Driver) Processes(ctx context.Context, id string) ([]sandbox.Process, error) {
	res, err := d.c.ContainerTop(ctx, name(id), client.ContainerTopOptions{Arguments: []string{"-eo", "pid,args"}})
	if err != nil {
		return nil, notFound(err)
	}
	rows := res.Processes // sorted by pid
	if len(rows) >= 2 && strings.HasPrefix(rows[0][1], "/sbin/docker-init") {
		rows = rows[2:] // the two oldest are the keep-alive (docker-init, sleep), checks must not see them
	}
	out := make([]sandbox.Process, 0, len(rows))
	for _, r := range rows {
		pid, _ := strconv.Atoi(r[0])
		out = append(out, sandbox.Process{PID: pid, Cmdline: r[1]})
	}
	return out, nil
}

func (d *Driver) ListeningPorts(ctx context.Context, id string) ([]uint16, error) {
	// /proc/net is per network namespace, so this sees the container's sockets
	_, out, err := d.RunScript(ctx, id, "cat /proc/net/tcp /proc/net/tcp6 2>/dev/null")
	if err != nil {
		return nil, err
	}
	return sandbox.ParseListeningPorts(out), nil
}

func (d *Driver) RunScript(ctx context.Context, id, source string) (int, []byte, error) {
	cmd := []string{"/bin/sh", "-c", source}
	if dl, ok := ctx.Deadline(); ok {
		// docker cannot kill an exec, so the script carries its own timeout (busybox and coreutils both have it)
		secs := int(time.Until(dl)/time.Second) + 1 // rounds up, never 0
		cmd = append([]string{"timeout", "-s", "KILL", strconv.Itoa(secs)}, cmd...)
	}
	h, execID, err := d.exec(ctx, id, client.ConsoleSize{Height: 24, Width: 200}, cmd...)
	if err != nil {
		return 0, nil, err
	}
	stop := context.AfterFunc(ctx, h.Close) // timeout cuts the stream
	defer stop()
	var buf bytes.Buffer
	_, err = io.Copy(&buf, io.LimitReader(h.Reader, maxOutput))
	if err == nil {
		_, err = io.Copy(io.Discard, h.Reader) // drain past the cap, closing early broke the exit code
	}
	h.Close()
	if ctx.Err() != nil {
		return 0, buf.Bytes(), ctx.Err()
	}
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return 0, buf.Bytes(), err
	}
	code, err := d.exitCode(context.WithoutCancel(ctx), execID)
	return code, buf.Bytes(), err
}
