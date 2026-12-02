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

func (f fakeHost) runDiscard(ctx context.Context, input io.Reader, env []string, executable string, args ...string) error {
	_, err := f.run(ctx, "", input, env, executable, args...)
	return err
}

func (f fakeHost) runStream(ctx context.Context, input io.Reader, output io.Writer, executable string, args ...string) error {
	raw, err := f.run(ctx, "", input, nil, executable, args...)
	if err != nil {
		return err
	}
	_, err = output.Write(raw)
	return err
}
