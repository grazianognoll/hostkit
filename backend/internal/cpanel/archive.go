package cpanel

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type Limits struct {
	Bytes, Uncompressed int64
	Entries             int
}

var ErrArchive = errors.New("invalid or unsafe cPanel archive")
var ErrLimit = errors.New("cPanel archive exceeds import limits")
var ErrStage = errors.New("private cPanel import storage is unavailable")

func Config() (string, Limits, error) {
	root := os.Getenv("HOSTKIT_CPANEL_IMPORT_ROOT")
	if root == "" {
		root = "/var/lib/hostkit/cpanel-imports"
	}
	limits := Limits{32 << 30, 128 << 30, 500000}
	for key, dest := range map[string]*int64{
		"HOSTKIT_CPANEL_IMPORT_MAX_BYTES":              &limits.Bytes,
		"HOSTKIT_CPANEL_IMPORT_MAX_UNCOMPRESSED_BYTES": &limits.Uncompressed,
	} {
		if value := os.Getenv(key); value != "" {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 || n > 1<<50 {
				return "", Limits{}, ErrStage
			}
			*dest = n
		}
	}
	if value := os.Getenv("HOSTKIT_CPANEL_IMPORT_MAX_ENTRIES"); value != "" {
		count, err := strconv.Atoi(value)
		if err != nil || count < 1 || count > 1000000 {
			return "", Limits{}, ErrStage
		}
		limits.Entries = count
	}
	return root, limits, nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// Stage copies ordered parts into a private spool and keeps only accepted archives.
func Stage(ctx context.Context, dir string, limits Limits, source io.Reader) (string, Plan, error) {
	stage, err := privateStage(dir)
	if err != nil {
		return "", Plan{}, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(stage)
		}
	}()
	f, err := os.OpenFile(filepath.Join(stage, "archive"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return "", Plan{}, ErrStage
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(contextReader{ctx, source}, limits.Bytes+1))
	if n > limits.Bytes {
		return "", Plan{}, ErrLimit
	}
	if err != nil {
		if errors.Is(err, ErrArchive) || errors.Is(err, ErrLimit) || errors.Is(err, ErrSSH) {
			return "", Plan{}, err
		}
		return "", Plan{}, ErrStage
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", Plan{}, ErrStage
	}
	plan, err := Inspect(ctx, f, limits)
	if err != nil {
		return "", Plan{}, err
	}
	if f.Sync() != nil {
		return "", Plan{}, ErrStage
	}
	keep = true
	return filepath.Base(stage), plan, nil
}

func validateSpool(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return ErrStage
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return ErrStage
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || !ownedSpool(info) {
		return ErrStage
	}
	for parent := filepath.Dir(dir); parent != "/"; parent = filepath.Dir(parent) {
		entry, err := os.Lstat(parent)
		if err != nil || !entry.IsDir() || !trustedParent(entry) {
			return ErrStage
		}
	}
	return nil
}

func privateStage(dir string) (string, error) {
	if err := validateSpool(dir); err != nil {
		return "", err
	}
	stage := filepath.Join(dir, "import-"+rand.Text())
	if err := os.Mkdir(stage, 0700); err != nil {
		return "", ErrStage
	}
	return stage, nil
}

var stageID = regexp.MustCompile(`^import-[A-Z2-7]{26}$`)

func RemoveStage(dir, id string) error {
	if !stageID.MatchString(id) {
		return ErrStage
	}
	if err := validateSpool(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrStage
	}
	defer root.Close()
	return root.RemoveAll(id)
}

func normalize(name string) (string, bool) {
	if strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\\') || strings.IndexFunc(name, unicode.IsControl) >= 0 || (len(name) >= 2 && name[1] == ':') || len(name) > 4096 {
		return "", false
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return "", false
		}
	}
	return path.Clean(name), true
}

func readArchive(ctx context.Context, input io.Reader, limits Limits, visit func(string, *tar.Header, io.Reader) error) error {
	compressed := &io.LimitedReader{R: contextReader{ctx, input}, N: limits.Bytes + 1}
	buffer := bufio.NewReader(compressed)
	magic, err := buffer.Peek(2)
	if err != nil {
		return ErrArchive
	}
	var data io.Reader = buffer
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(buffer)
		if err != nil {
			return ErrArchive
		}
		defer gz.Close()
		data = gz
	}
	bounded := &io.LimitedReader{R: data, N: limits.Uncompressed + 1}
	reader := tar.NewReader(bounded)
	for count := 0; ; count++ {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if count >= limits.Entries || bounded.N <= 0 || compressed.N <= 0 {
			return ErrLimit
		}
		if err != nil || h.Size < 0 {
			return ErrArchive
		}
		if h.Size >= bounded.N {
			return ErrLimit
		}
		name, ok := normalize(h.Name)
		if !ok || h.Mode&07000 != 0 {
			return ErrArchive
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse") || key == "SCHILY.realsize" {
				return ErrArchive
			}
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir:
		case tar.TypeSymlink, tar.TypeLink:
			if target, ok := normalize(h.Linkname); !ok || target == "." {
				return ErrArchive
			}
		default:
			return ErrArchive
		}
		if err := visit(name, h, reader); err != nil {
			return err
		}
	}
	// Finish the stream to validate the gzip checksum and reject hidden data
	// following the tar terminator. Some writers pad the final tar block.
	padding := make([]byte, 32<<10)
	for {
		n, err := bounded.Read(padding)
		if bounded.N <= 0 || compressed.N <= 0 {
			return ErrLimit
		}
		for _, b := range padding[:n] {
			if b != 0 {
				return ErrArchive
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ErrArchive
		}
	}
}
