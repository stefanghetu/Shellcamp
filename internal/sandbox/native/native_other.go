//go:build !linux

package native

import (
	"errors"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

var errLinux = errors.New("native driver needs linux")

type Driver struct{ sandbox.Driver }

func New(images, state, init string) (*Driver, error) { return nil, errLinux }

func Init() error { return errLinux }
