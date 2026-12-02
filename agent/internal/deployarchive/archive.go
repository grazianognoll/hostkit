// Package deployarchive stages deployment artifacts without following archive links
// or inheriting permissions from their headers.
package deployarchive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid = errors.New("invalid deployment archive")
	ErrLimit   = errors.New("deployment archive exceeds limits")
)

type Limits struct {
	CompressedBytes   int64
	UncompressedBytes int64
	Entries           int
	ExpansionRatio    int64
}

type stage struct {
	root    *os.Root
	limits  Limits
	budget  int64
	written int64
	seen    map[string]struct{}
	dirs    map[string]struct{}
	nodes   int
	files   int
}

// Stage extracts an archive to a fresh private directory under parent. The caller
// must supply a trusted parent and keep the input file private and immutable for
// the duration of the operation. On success the caller owns the returned directory.
func Stage(ctx context.Context, parent string, archive *os.File, format string, limits Limits) (string, int64, error) {
	if limits.CompressedBytes <= 0 || limits.UncompressedBytes <= 0 || limits.Entries <= 0 || limits.ExpansionRatio <= 0 {
		return "", 0, ErrLimit
	}
	info, err := archive.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", 0, ErrInvalid
	}
	if info.Size() > limits.CompressedBytes {
		return "", 0, ErrLimit
	}
	budget := limits.UncompressedBytes
	if info.Size() <= budget/limits.ExpansionRatio {
		budget = info.Size() * limits.ExpansionRatio
	}

	directory, err := os.MkdirTemp(parent, ".artifact-")
	if err != nil {
		return "", 0, err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(directory)
		}
	}()
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	staging := stage{root: root, limits: limits, budget: budget, seen: make(map[string]struct{}), dirs: make(map[string]struct{})}
	input := io.NewSectionReader(archive, 0, info.Size())
	switch format {
	case "tar.gz":
		err = staging.extractTar(ctx, input)
	case "zip":
		err = staging.extractZip(ctx, input)
	default:
		err = ErrInvalid
	}
	if err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if staging.files == 0 {
		return "", 0, ErrInvalid
	}
	success = true
	return directory, staging.written, nil
}

type boundedReader struct {
	ctx       context.Context
	reader    io.Reader
	remaining int64
}

func (r *boundedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		if r.remaining == 0 {
			var extra [1]byte
			n, err := r.reader.Read(extra[:])
			if n > 0 {
				return 0, ErrLimit
			}
			return 0, err
		}
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	return n, err
}

func (s *stage) extractTar(ctx context.Context, input io.Reader) error {
	compressed := bufio.NewReader(input)
	gzipReader, err := gzip.NewReader(compressed)
	if err != nil {
		return ErrInvalid
	}
	defer gzipReader.Close()
	gzipReader.Multistream(false)
	// Bound the entire decoded stream, including invisible extension headers,
	// padding and trailing data.
	decoded := &boundedReader{ctx: ctx, reader: gzipReader, remaining: s.budget}
	reader := tar.NewReader(decoded)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			// Allow conventional tar block padding, check the gzip checksum,
			// and reject concatenated gzip members or trailing data.
			if _, err := io.Copy(zeroPadding{}, decoded); err != nil {
				return archiveReadError(err)
			}
			if _, err := compressed.Peek(1); err != io.EOF {
				return ErrInvalid
			}
			return nil
		}
		if err != nil {
			return archiveReadError(err)
		}
		if (header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg) ||
			header.Linkname != "" || header.Mode&07000 != 0 {
			return ErrInvalid
		}
		for key := range header.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return ErrInvalid
			}
		}
		if err := s.add(ctx, header.Name, header.Typeflag == tar.TypeDir, header.Size, reader); err != nil {
			return err
		}
	}
}

func (s *stage) extractZip(ctx context.Context, input *io.SectionReader) error {
	if err := checkZipDirectory(ctx, input, s.limits.Entries); err != nil {
		return err
	}
	reader, err := zip.NewReader(input, input.Size())
	if err != nil {
		return ErrInvalid
	}
	if len(reader.File) > s.limits.Entries {
		return ErrLimit
	}
	for _, entry := range reader.File {
		mode := entry.Mode()
		if (!mode.IsRegular() && !mode.IsDir()) || mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			return ErrInvalid
		}
		if entry.UncompressedSize64 > uint64(s.budget-s.written) {
			return ErrLimit
		}
		data, err := entry.Open()
		if err != nil {
			return ErrInvalid
		}
		err = s.add(ctx, entry.Name, mode.IsDir(), int64(entry.UncompressedSize64), data)
		_ = data.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *stage) add(ctx context.Context, name string, directory bool, size int64, data io.Reader) error {
	if name != "./" {
		name = strings.TrimPrefix(name, "./")
	}
	if directory {
		name = strings.TrimSuffix(name, "/")
		if name == "" {
			return ErrInvalid
		}
	}
	if (name == "." && !directory) || len(name) > 4096 || !utf8.ValidString(name) || !fs.ValidPath(name) ||
		strings.ContainsAny(name, "\\:") || strings.Count(name, "/") > 63 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 }) {
		return ErrInvalid
	}
	if _, exists := s.seen[name]; exists {
		return ErrInvalid
	}
	if len(s.seen) == s.limits.Entries || size < 0 || size > s.budget-s.written {
		return ErrLimit
	}
	s.seen[name] = struct{}{}
	if directory {
		if size != 0 {
			return ErrInvalid
		}
		if _, err := io.Copy(io.Discard, &boundedReader{ctx: ctx, reader: data}); err != nil {
			return archiveReadError(err)
		}
		return s.mkdir(name)
	}
	if err := s.mkdir(path.Dir(name)); err != nil {
		return err
	}
	if s.nodes == s.limits.Entries {
		return ErrLimit
	}
	s.nodes++
	file, err := s.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(file, &boundedReader{ctx: ctx, reader: data, remaining: size})
	closeErr := file.Close()
	if copyErr != nil {
		return archiveReadError(copyErr)
	}
	if n != size {
		return ErrInvalid
	}
	s.written += n
	s.files++
	return closeErr
}

func (s *stage) mkdir(name string) error {
	if name == "." {
		return nil
	}
	if _, exists := s.dirs[name]; exists {
		return nil
	}
	if err := s.mkdir(path.Dir(name)); err != nil {
		return err
	}
	if s.nodes == s.limits.Entries {
		return ErrLimit
	}
	if err := s.root.Mkdir(name, 0750); err != nil {
		return err
	}
	s.nodes++
	s.dirs[name] = struct{}{}
	return nil
}

func archiveReadError(err error) error {
	if err == nil || errors.Is(err, ErrLimit) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return ErrInvalid
}

type zeroPadding struct{}

func (zeroPadding) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != 0 {
			return 0, ErrInvalid
		}
	}
	return len(p), nil
}
