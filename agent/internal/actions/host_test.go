package actions

import (
	"context"
	"io"
	"os"
)

type fakeHost func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error)

func (f fakeHost) run(ctx context.Context, dir string, input io.Reader, env []string, name string, args ...string) ([]byte, error) {
	return f(ctx, dir, input, env, name, args...)
}

func (fakeHost) chown(*os.Root, string, int, int) error { return nil }

func (fakeHost) checkChroot(string) error { return nil }
