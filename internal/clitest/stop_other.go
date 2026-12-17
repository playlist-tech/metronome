//go:build !unix

package clitest

import "errors"

func serverStopHelper([]string) (int, error) { return 99, errors.ErrUnsupported }
