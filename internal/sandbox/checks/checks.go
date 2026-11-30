// Package checks verifies lab steps from the sandbox state through the
// driver's check primitives, so every driver shares one implementation.
package checks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/ursus161/shellcamp/internal/sandbox"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const (
	scriptTimeout    = 5 * time.Second
	maxScriptTimeout = 30 * time.Second
)

// Run checks each step condition in order. A driver error aborts the whole
// call: it means the sandbox could not be read, not that the step failed.
func Run(ctx context.Context, d sandbox.Driver, id string, checks []*pb.Check) ([]*pb.CheckResult, error) {
	out := make([]*pb.CheckResult, len(checks))
	for i, c := range checks {
		ok, msg, err := check(ctx, d, id, c)
		if err != nil {
			return nil, err
		}
		_, script := c.Kind.(*pb.Check_Script)
		out[i] = &pb.CheckResult{Passed: ok, Untrusted: script} // a script runs inside, root can fake it
		if !ok {
			out[i].Message = msg
		}
	}
	return out, nil
}

func check(ctx context.Context, d sandbox.Driver, id string, c *pb.Check) (bool, string, error) {
	switch k := c.Kind.(type) {
	case *pb.Check_FileExists:
		_, ok, err := read(ctx, d, id, k.FileExists.Path)
		return ok, k.FileExists.Path + " does not exist", err

	case *pb.Check_FileContains:
		s, ok, err := read(ctx, d, id, k.FileContains.Path)
		return ok && strings.Contains(s, k.FileContains.Substring), k.FileContains.Path + " does not contain the expected text", err

	case *pb.Check_UserExists:
		passwd, _, err := read(ctx, d, id, "/etc/passwd")
		return entry(passwd, k.UserExists.Name) != nil, "user " + k.UserExists.Name + " does not exist", err

	case *pb.Check_GroupMember:
		u, g := k.GroupMember.User, k.GroupMember.Group
		groups, _, err := read(ctx, d, id, "/etc/group")
		if err != nil {
			return false, "", err
		}
		passwd, _, err := read(ctx, d, id, "/etc/passwd")
		ge, ue := entry(groups, g), entry(passwd, u) // name:x:gid:members and name:x:uid:gid:...
		ok := ge != nil && (slices.Contains(strings.Split(ge[3], ","), u) || ue != nil && ue[3] == ge[2])
		return ok, u + " is not in group " + g, err

	case *pb.Check_ProcessRunning:
		procs, err := d.Processes(ctx, id)
		want := k.ProcessRunning.CmdlineContains
		ok := slices.ContainsFunc(procs, func(p sandbox.Process) bool { return strings.Contains(p.Cmdline, want) })
		return ok, "no process matching " + want, err

	case *pb.Check_PortListening:
		ports, err := d.ListeningPorts(ctx, id)
		return slices.Contains(ports, uint16(k.PortListening.Port)), fmt.Sprintf("nothing listens on port %d", k.PortListening.Port), err

	case *pb.Check_Script:
		timeout := time.Duration(k.Script.TimeoutMs) * time.Millisecond
		if timeout <= 0 {
			timeout = scriptTimeout
		}
		ctx, cancel := context.WithTimeout(ctx, min(timeout, maxScriptTimeout))
		defer cancel()
		code, output, err := d.RunScript(ctx, id, k.Script.Source)
		if errors.Is(err, context.DeadlineExceeded) {
			return false, "the check timed out", nil
		}
		return code == 0, strings.TrimSpace(string(output)), err
	}
	return false, "unknown check", nil
}

// read returns a file's text; a missing file is a failed check, not an error.
func read(ctx context.Context, d sandbox.Driver, id, path string) (string, bool, error) {
	b, err := d.ReadFile(ctx, id, path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	return string(b), err == nil, err
}

// entry finds the line of /etc/passwd or /etc/group whose first field is name.
func entry(file, name string) []string {
	for line := range strings.Lines(file) {
		if f := strings.Split(strings.TrimSpace(line), ":"); len(f) >= 4 && f[0] == name {
			return f
		}
	}
	return nil
}
