package cpanel

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"golang.org/x/crypto/ssh"
)

const testSourceToken = "secret-should-never-be-in-a-response"

func mockRemote(t *testing.T, kind string, handler http.HandlerFunc) *Remote {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	source := repository.CPanelSource{ID: "migration", Kind: kind, Host: "example.com", Port: 2087, Username: "root"}
	if kind == "cpanel" {
		source.Port, source.Username = 2083, "account"
	}
	cert := srv.Certificate()
	pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	remote, err := newRemote(source, SourceCredentials{Token: testSourceToken, Pin: "sha256/" + base64.StdEncoding.EncodeToString(pin[:])})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(remote.Close)
	tr := remote.client.Transport.(*http.Transport)
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(cert)
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != sourceAddress(source.Host, source.Port) {
			return nil, errors.New("unexpected outbound destination")
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return remote
}

type testArchiveSSH func(context.Context, repository.CPanelSource, ssh.Signer, io.Writer) error

func (f testArchiveSSH) Stream(ctx context.Context, s repository.CPanelSource, key ssh.Signer, w io.Writer) error {
	return f(ctx, s, key, w)
}

func TestWHMWorkflow(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls []string
	var granted string
	archiveReady := false
	remote := mockRemote(t, "whm", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/json-api/")
		calls = append(calls, name)
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "whm root:"+testSourceToken || q.Get("api.version") != "1" {
			t.Error("missing WHM authentication or version")
			w.WriteHeader(401)
			return
		}
		var data any
		switch name {
		case "listaccts":
			data = map[string]any{"acct": []map[string]any{{"user": "alice", "domain": "example.org", "parked": []string{"alias.example.org"}}}}
		case "list_cparchive_files":
			archives := []map[string]string{{"file": "cpmove-alice.tar.gz", "path": "/home/../root", "user": "alice"}}
			if archiveReady {
				archives = append(archives, map[string]string{"file": "cpmove-alice.tar.gz", "path": "/home", "user": "alice"})
			}
			data = map[string]any{"quickrestore_files": archives}
		case "start_background_pkgacct":
			if q.Get("user") != "alice" || q.Get("tarroot") != "/home" || q.Get("compressionsetting") != "compress" || q.Has("skiphomedir") {
				t.Error("invalid full backup request")
			}
			data = map[string]string{"session_id": "alice20261202"}
		case "get_pkgacct_session_state":
			if q.Get("session_id") != "alice20261202" {
				t.Error("wrong session")
			}
			archiveReady = true
			data = map[string]string{"state": "COMPLETED"}
		case "authorizesshkey":
			switch q.Get("authorize") {
			case "1":
				if !strings.Contains(q.Get("options"), `command="cat -- /home/cpmove-alice.tar.gz",no-agent-forwarding,no-port-forwarding,no-X11-forwarding,no-pty`) ||
					!strings.HasPrefix(q.Get("text"), "ssh-ed25519 ") {
					t.Error("SSH restrictions missing")
				}
				granted = q.Get("text")
				data = map[string]int{"authorized": 1}
			case "0":
				if q.Get("text") != granted {
					t.Error("attempted to revoke the wrong key")
				}
				granted = ""
				data = map[string]int{"authorized": 0}
			default:
				t.Error("unexpected authorization action")
			}
		default:
			t.Errorf("unexpected WHM operation %q", name)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]int{"result": 1}, "data": data})
	})
	accounts, err := remote.Accounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].User != "alice" || len(accounts[0].Parked) == 0 {
		t.Fatalf("accounts: %+v, %v", accounts, err)
	}
	if err := remote.CheckStart(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.StartWHM(ctx, "alice;cat", false); !errors.Is(err, ErrSource) {
		t.Fatal("unsafe account accepted")
	}
	session, err := remote.StartWHM(ctx, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WaitWHM(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := remote.CheckStart(ctx, "alice"); !errors.Is(err, ErrArchiveExists) {
		t.Fatal("a pre-existing archive could be overwritten")
	}
	transport := testArchiveSSH(func(_ context.Context, s repository.CPanelSource, key ssh.Signer, w io.Writer) error {
		if s.Host != "example.com" || key.PublicKey().Type() != ssh.KeyAlgoED25519 {
			t.Error("wrong SSH identity")
		}
		_, err := io.WriteString(w, "archive")
		return err
	})
	for _, fail := range []bool{false, true} {
		err := remote.Download(ctx, transport, "alice", func(reader io.Reader) error {
			if fail {
				return ErrArchive
			}
			raw, err := io.ReadAll(reader)
			if string(raw) != "archive" {
				t.Error("archive stream corrupted")
			}
			return err
		})
		if (!fail && err != nil) || (fail && !errors.Is(err, ErrArchive)) {
			t.Fatalf("download result %v", err)
		}
		mu.Lock()
		if granted != "" {
			t.Error("key left authorized")
		}
		mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"listaccts", "list_cparchive_files", "start_background_pkgacct", "get_pkgacct_session_state", "list_cparchive_files",
		"list_cparchive_files", "authorizesshkey", "authorizesshkey", "list_cparchive_files", "authorizesshkey", "authorizesshkey"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %v", calls)
	}
}

func TestUAPIAndRemoteErrors(t *testing.T) {
	ctx := context.Background()
	remote := mockRemote(t, "cpanel", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "cpanel account:"+testSourceToken || r.URL.Query().Has("api.version") {
			t.Error("invalid UAPI authentication")
		}
		switch r.URL.Path {
		case "/execute/Backup/fullbackup_to_homedir":
			if r.URL.Query().Get("homedir") != "include" {
				t.Error("homedir omitted")
			}
			fmt.Fprint(w, `{"result":{"status":1,"data":{"pid":"42"}}}`)
		case "/execute/Backup/list_backups":
			fmt.Fprint(w, `{"result":{"status":1,"data":["2026-12-02T00:00:00Z"]}}`)
		default:
			t.Errorf("unexpected UAPI call %s", r.URL.Path)
		}
	})
	if err := remote.StartUAPI(ctx); err != nil {
		t.Fatal(err)
	}
	backups, err := remote.Backups(ctx)
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups: %v %v", backups, err)
	}
	if err := remote.CheckStart(ctx, "account"); !errors.Is(err, ErrSource) {
		t.Fatal("UAPI used WHM operations")
	}

	rejected := mockRemote(t, "whm", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json-api/listaccts":
			http.Redirect(w, r, "https://169.254.169.254/latest/meta-data/", 302)
		case "/json-api/get_pkgacct_session_state":
			fmt.Fprint(w, `{"metadata":{"result":1},"data":{"state":"FAILED"}}`)
		case "/json-api/start_background_pkgacct":
			fmt.Fprintf(w, `{"metadata":{"result":0,"reason":%q}}`, testSourceToken)
		default:
			t.Errorf("redirect followed to %s", r.URL.Path)
		}
	})
	if _, err := rejected.Accounts(ctx); !errors.Is(err, ErrRemote) {
		t.Fatalf("redirect accepted: %v", err)
	}
	if err := rejected.WaitWHM(ctx, "session"); !errors.Is(err, ErrRemoteBackup) {
		t.Fatalf("failure state ignored: %v", err)
	}
	if _, err := rejected.StartWHM(ctx, "account", false); err == nil || strings.Contains(err.Error(), testSourceToken) {
		t.Fatal("unsanitized remote error")
	}
}

func TestSourcePolicyAndEncryption(t *testing.T) {
	for _, raw := range []string{"169.254.169.254", "::ffff:169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "127.0.0.1", "168.63.129.16", "fe80::1", "100.100.100.200", "0.0.0.0"} {
		if allowedSourceIP(netip.MustParseAddr(raw), true) {
			t.Errorf("allowed special address %s", raw)
		}
	}
	for _, raw := range []string{"10.0.0.2", "fd00::123"} {
		ip := netip.MustParseAddr(raw)
		if allowedSourceIP(ip, false) || !allowedSourceIP(ip, true) {
			t.Errorf("wrong private IP policy for %s", raw)
		}
	}
	box, err := secretbox.ParseKey(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	pin := "sha256/" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	source := repository.CPanelSource{ID: "primary", Kind: "whm", Host: "example.net", Username: "root"}
	credentials := SourceCredentials{Token: testSourceToken, Pin: pin}
	stored, err := NewSource(source, credentials, box)
	if err != nil || stored.Port != 2087 {
		t.Fatalf("source defaults: %+v %v", stored, err)
	}
	raw, err := json.Marshal(stored)
	if err != nil || strings.Contains(string(raw), testSourceToken) || strings.Contains(string(raw), pin) || strings.Contains(stored.Secret, testSourceToken) {
		t.Fatal("source leaks credentials")
	}
	stored.ID = "other"
	if _, err := OpenSource(stored, box); !errors.Is(err, ErrSource) {
		t.Fatal("credential can be replayed for another source")
	}
	for _, port := range []int{0, 2086, 443} {
		if _, err := dialSource(context.Background(), stored, port); !errors.Is(err, ErrRemote) {
			t.Errorf("unexpected allowed port %d", port)
		}
	}
	for _, host := range []string{"example.net:443", "https://example.net", "example.net/path", "169.254.169.254"} {
		source.Host = host
		if _, err := NewSource(source, credentials, box); !errors.Is(err, ErrSource) {
			t.Errorf("accepted host %q", host)
		}
	}
}

func TestWHMRevokesAfterUnknownGrantOutcome(t *testing.T) {
	var revocations int
	var mu sync.Mutex
	remote := mockRemote(t, "whm", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/json-api/list_cparchive_files":
			fmt.Fprint(w, `{"metadata":{"result":1},"data":{"quickrestore_files":[{"path":"/home","file":"cpmove-alice.tar.gz","user":"alice"}]}}`)
		case "/json-api/authorizesshkey":
			if r.URL.Query().Get("authorize") == "0" {
				revocations++
			}
			w.WriteHeader(502)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	})
	transport := testArchiveSSH(func(context.Context, repository.CPanelSource, ssh.Signer, io.Writer) error {
		t.Error("opened SSH after an unconfirmed authorization")
		return nil
	})
	err := remote.Download(t.Context(), transport, "alice", func(io.Reader) error {
		t.Error("staged data after an unconfirmed authorization")
		return nil
	})
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(err, ErrRevoke) || revocations != 2 {
		t.Fatalf("err %v, revocation attempts %d", err, revocations)
	}
}
