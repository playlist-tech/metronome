//go:build !unix

package clitest

import (
	"errors"
	"os"
)

func TryLockShared(*os.File) error { return errors.ErrUnsupported }

func TryLockExclusive(*os.File) error { return errors.ErrUnsupported }

func MakeTestFifo(string) error { return errors.ErrUnsupported }
