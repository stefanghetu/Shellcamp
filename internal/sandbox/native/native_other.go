//go:build !linux || !(amd64 || arm64)

package native

import (
	"errors"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

var errLinux = errors.New("native driver needs linux on amd64 or arm64")

type Driver struct{ sandbox.Driver }

func New(images, state, init, cgroup string) (*Driver, error) { return nil, errLinux }

func Init() error { return errLinux }
