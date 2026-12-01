package secretbox

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestBox(t *testing.T) {
	box, err := ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := ParseKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("password")
	aad := []byte("mysql_create_user")
	sealed, err := box.Seal(plaintext, aad)
	if err != nil {
		t.Fatal(err)
	}
	other, err := box.Seal(plaintext, aad)
	if err != nil || other == sealed {
		t.Fatal("sealing twice must use distinct nonces")
	}
	opened, err := box.Open(sealed, aad)
	if err != nil || !bytes.Equal(opened, plaintext) {
		t.Fatal("round trip failed")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(sealed, prefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	for _, tc := range []struct {
		name, envelope, aad string
		box                 *Box
	}{
		{"tampered", prefix + base64.RawStdEncoding.EncodeToString(raw), string(aad), box},
		{"wrong key", sealed, string(aad), wrongKey},
		{"wrong scope", sealed, "different action", box},
		{"truncated", prefix + "AA", string(aad), box},
		{"unknown version", "enc:v2:AA", string(aad), box},
		{"invalid encoding", prefix + "@", string(aad), box},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if raw, err := tc.box.Open(tc.envelope, []byte(tc.aad)); err == nil || raw != nil {
				t.Fatal("accepted invalid envelope")
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	t.Setenv("HOSTKIT_SECRET_KEY", "")
	t.Setenv("HOSTKIT_DEV_MODE", "")
	if _, err := FromEnv(logger); err == nil {
		t.Fatal("accepted missing production key")
	}
	t.Setenv("HOSTKIT_DEV_MODE", "1")
	first, err := FromEnv(logger)
	if err != nil || !strings.Contains(logs.String(), "WARN") {
		t.Fatal("development startup must warn")
	}
	second, err := FromEnv(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := first.Seal([]byte("password"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Open(sealed, nil); err == nil {
		t.Fatal("development startup reused its key")
	}
	t.Setenv("HOSTKIT_SECRET_KEY", "invalid")
	if _, err := FromEnv(logger); err == nil {
		t.Fatal("accepted malformed configured key in development")
	}
	t.Setenv("HOSTKIT_SECRET_KEY", strings.Repeat("ab", 32))
	t.Setenv("HOSTKIT_DEV_MODE", "")
	if _, err := FromEnv(logger); err != nil {
		t.Fatal(err)
	}
}
