package cliconnect_test

import (
	"context"
	"io"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

type env = clienv.Env

func TestMain(m *testing.M) {
	clitest.Main(m, func(ctx context.Context, args []string, out, errOut io.Writer, stdin io.Reader, notionBaseURL string) int {
		return cli.RunWithDeps(ctx, args, out, errOut, cli.Deps{Stdin: stdin, NotionBaseURL: notionBaseURL})
	})
}
