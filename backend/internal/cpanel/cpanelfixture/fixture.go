// Package cpanelfixture builds small backup fixtures without checking in credentials.
package cpanelfixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

type Entry struct {
	Name, Body, Link string
	Kind             byte
	Size             int64
	Mode             int64
}

func Build(t testing.TB, wrapper string, gzipArchive bool, entries []Entry) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	writer := tar.NewWriter(&out)
	if gzipArchive {
		writer = tar.NewWriter(gz)
	}
	for _, entry := range entries {
		h := &tar.Header{Name: wrapper + entry.Name, Typeflag: entry.Kind, Mode: entry.Mode,
			Size: int64(len(entry.Body)), Linkname: entry.Link}
		if h.Mode == 0 {
			h.Mode = 0600
		}
		if entry.Size > 0 {
			h.Size = entry.Size
		}
		if err := writer.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if entry.Size > int64(len(entry.Body)) {
			// Return just the header to test rejection before consuming the claim.
			if gzipArchive {
				t.Fatal("oversized-header fixture must be raw tar")
			}
			return out.Bytes()
		}
		if _, err := writer.Write([]byte(entry.Body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if gzipArchive {
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func Example(t testing.TB) []Entry {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.org"},
		DNSNames: []string{"example.org"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	public, err := x509.CreateCertificate(rand.Reader, &cert, &cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return []Entry{
		{Name: "version", Body: "999\n"},
		{Name: "cp/example", Body: "USER=example\nDNS=example.org\nPLAN=basic\nCONTACTEMAIL=admin@example.org\n"},
		{Name: "quota", Body: "10485760\n"},
		{Name: "userdata/main", Body: "main_domain: example.org\nparked_domains:\n  - parked.example.net\naddon_domains:\n  addon.example.net: addon.example.org\n"},
		{Name: "userdata/example.org", Body: "servername: example.org\ndocumentroot: /home/example/public_html\nphpversion: ea-php81\n"},
		{Name: "userdata/addon.example.net", Body: "servername: addon.example.net\ndocumentroot: /home2/example/addon\nphpversion: ea-php83\n"},
		{Name: "homedir/public_html/index.php", Body: "<?php echo 'fixture';"},
		{Name: "homedir/public_html/.htaccess", Body: "DirectoryIndex index.php\n"},
		{Name: "homedir/addon/index.html", Body: "<h1>Addon</h1>"},
		{Name: "mysql/example_wp.sql", Body: "CREATE TABLE posts (id int);\nINSERT INTO posts VALUES (1);\n"},
		{Name: "mysql.sql", Body: "GRANT SELECT ON `example_wp`.* TO 'example_wp'@'localhost' IDENTIFIED BY PASSWORD '*" + strings.Repeat("AB", 20) + "';\nCREATE USER 'example_reset'@'localhost';\n"},
		{Name: "homedir/etc/example.org/passwd", Body: "info:x:123:123:::/usr/sbin/nologin\n"},
		{Name: "homedir/etc/example.org/shadow", Body: "info:$6$demo$" + strings.Repeat("A", 86) + ":1234::::::\n"},
		{Name: "homedir/mail/example.org/info/cur", Kind: tar.TypeDir},
		{Name: "homedir/mail/example.org/info/cur/1.example:2,S", Body: "Subject: cPanel test\n\nHello\n"},
		{Name: "homedir/mail/example.org/info/.Archive/new/2.example", Body: "Subject: Archived cPanel mail\n\nHello\n"},
		{Name: "homedir/mail/example.org/info/dovecot.index", Body: "Do not restore Dovecot metadata"},
		{Name: "va/example.org", Body: "sales@example.org: info@example.org\n"},
		{Name: "dnszones/example.org.db", Body: "$TTL 300\n@ IN A 192.0.2.5\n@ IN MX 10 mx.example.org.\n"},
		{Name: "cron/example", Body: "5 * * * * /usr/bin/php /home/example/cron.php\n"},
		{Name: "sslcerts/example.org.crt", Body: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: public}))},
		{Name: "sslkeys/example.org.key", Body: string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))},
		{Name: "psql/example_pg.dump", Body: "fixture PG dump"},
		{Name: "vf/example.org", Body: "fixture Exim filter"},
	}
}
