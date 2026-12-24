package checks

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const (
	maxChecks = 10
	maxScript = 16 << 10
)

// ParseSpec reads lab_steps.check_spec: {"checks": [{"fileExists": {"path": "/root/a"}}, ...]},
// the JSON form of CheckRequest without the session. A spec that could never
// pass is an error, whose text is meant for the lab's author.
func ParseSpec(raw []byte) ([]*pb.Check, error) {
	var req pb.CheckRequest
	if err := protojson.Unmarshal(raw, &req); err != nil {
		return nil, errors.New("not a list of checks")
	}
	switch {
	case req.SessionId != "":
		return nil, errors.New("session_id does not belong here")
	case len(req.Checks) == 0:
		return nil, errors.New("at least one check is required")
	case len(req.Checks) > maxChecks:
		return nil, fmt.Errorf("at most %d checks", maxChecks)
	}
	for i, c := range req.Checks {
		if msg := invalid(c); msg != "" {
			return nil, fmt.Errorf("check %d: %s", i+1, msg)
		}
	}
	return req.Checks, nil
}

func invalid(c *pb.Check) string {
	abs := func(p string) string {
		if !path.IsAbs(p) {
			return "the path must be absolute"
		}
		return ""
	}
	switch k := c.Kind.(type) {
	case *pb.Check_FileExists:
		return abs(k.FileExists.Path)
	case *pb.Check_FileContains:
		if k.FileContains.Substring == "" {
			return "substring is empty"
		}
		return abs(k.FileContains.Path)
	case *pb.Check_UserExists:
		if k.UserExists.Name == "" {
			return "name is empty"
		}
	case *pb.Check_GroupMember:
		if k.GroupMember.User == "" || k.GroupMember.Group == "" {
			return "user and group are required"
		}
	case *pb.Check_ProcessRunning:
		if k.ProcessRunning.CmdlineContains == "" {
			return "cmdline_contains is empty"
		}
	case *pb.Check_PortListening:
		if p := k.PortListening.Port; p < 1 || p > 65535 {
			return "port must be between 1 and 65535"
		}
	case *pb.Check_Script:
		if strings.TrimSpace(k.Script.Source) == "" {
			return "the script is empty"
		}
		if len(k.Script.Source) > maxScript {
			return "the script is too long"
		}
	default:
		return "unknown kind"
	}
	return ""
}
