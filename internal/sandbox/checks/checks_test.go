package checks

import (
	"context"
	"io/fs"
	"testing"

	"github.com/ursus161/shellcamp/internal/sandbox"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

type fake struct{ sandbox.Driver }

func (fake) ReadFile(_ context.Context, _, path string) ([]byte, error) {
	files := map[string]string{
		"/etc/passwd": "root:x:0:0::/root:/bin/sh\nana:x:1000:1000::/home/ana:/bin/sh\n",
		"/etc/group":  "root:x:0:\nana:x:1000:\nwheel:x:10:bob,ana\n",
		"/etc/motd":   "hello world",
	}
	if s, ok := files[path]; ok {
		return []byte(s), nil
	}
	return nil, fs.ErrNotExist
}
func (fake) Processes(context.Context, string) ([]sandbox.Process, error) {
	return []sandbox.Process{{Cmdline: "nginx: master process"}}, nil
}
func (fake) ListeningPorts(context.Context, string) ([]uint16, error) { return []uint16{80}, nil }
func (fake) RunScript(context.Context, string, string) (int, []byte, error) {
	return 1, []byte("not yet\n"), nil
}

func TestRun(t *testing.T) {
	cases := []struct {
		c    *pb.Check
		want bool
	}{
		{&pb.Check{Kind: &pb.Check_FileExists{FileExists: &pb.FileExists{Path: "/etc/motd"}}}, true},
		{&pb.Check{Kind: &pb.Check_FileExists{FileExists: &pb.FileExists{Path: "/nope"}}}, false},
		{&pb.Check{Kind: &pb.Check_FileContains{FileContains: &pb.FileContains{Path: "/etc/motd", Substring: "world"}}}, true},
		{&pb.Check{Kind: &pb.Check_UserExists{UserExists: &pb.UserExists{Name: "ana"}}}, true},
		{&pb.Check{Kind: &pb.Check_UserExists{UserExists: &pb.UserExists{Name: "an"}}}, false},
		{&pb.Check{Kind: &pb.Check_GroupMember{GroupMember: &pb.GroupMember{User: "ana", Group: "wheel"}}}, true}, // listed member
		{&pb.Check{Kind: &pb.Check_GroupMember{GroupMember: &pb.GroupMember{User: "ana", Group: "ana"}}}, true},   // primary group
		{&pb.Check{Kind: &pb.Check_GroupMember{GroupMember: &pb.GroupMember{User: "root", Group: "wheel"}}}, false},
		{&pb.Check{Kind: &pb.Check_ProcessRunning{ProcessRunning: &pb.ProcessRunning{CmdlineContains: "nginx"}}}, true},
		{&pb.Check{Kind: &pb.Check_PortListening{PortListening: &pb.PortListening{Port: 443}}}, false},
		{&pb.Check{Kind: &pb.Check_Script{Script: &pb.Script{Source: "false"}}}, false},
		{&pb.Check{}, false},
	}
	for i, tc := range cases {
		res, err := Run(t.Context(), fake{}, "s1", []*pb.Check{tc.c})
		if err != nil || res[0].Passed != tc.want {
			t.Errorf("case %d: %v, %v; want passed=%v", i, res, err, tc.want)
		}
	}
}
