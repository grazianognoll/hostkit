package actions

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const ActionCPanelImportTLS = "cpanel_import_tls"
const tlsIngressMount = "/run/hostkit-import-tls"

var errCPanelTLS = errors.New("could not import cPanel TLS material")

func readTLSFile(root *os.Root, name string, owner func(os.FileInfo) bool) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !owner(info) || info.Mode().Perm() != 0600 || info.Size() > 1<<20 {
		return nil, errCPanelTLS
	}
	return root.ReadFile(name)
}

func validArchivedTLS(hostname string, certificate, key []byte, now time.Time, siteHosts ...string) bool {
	if validateHostname(hostname) != nil || len(certificate) > 1<<20 || len(key) > 1<<20 {
		return false
	}
	rest := bytes.TrimSpace(certificate)
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return false
		}
		block, remaining := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" {
			return false
		}
		parsed, err := x509.ParseCertificate(block.Bytes)
		if err != nil || now.Before(parsed.NotBefore) || !now.Before(parsed.NotAfter) {
			return false
		}
		rest = bytes.TrimSpace(remaining)
	}
	private, remainder := pem.Decode(bytes.TrimSpace(key))
	if private == nil || !bytes.HasPrefix(bytes.TrimSpace(key), []byte("-----BEGIN "+private.Type+"-----")) ||
		len(bytes.TrimSpace(remainder)) != 0 {
		return false
	}
	pair, err := tls.X509KeyPair(certificate, key)
	if err != nil || pair.Leaf == nil || pair.Leaf.IsCA || pair.Leaf.VerifyHostname(hostname) != nil {
		return false
	}
	// Traefik selects certificates by SNI globally. Only exact names on
	// this site's current reservation (or verified routes) may be served.
	owned := func(name string) bool {
		name = strings.ToLower(name)
		return validateHostname(name) == nil && (name == hostname || slices.Contains(siteHosts, name))
	}
	if cn := pair.Leaf.Subject.CommonName; cn != "" && !owned(cn) {
		return false
	}
	for _, name := range pair.Leaf.DNSNames {
		if !owned(name) {
			return false
		}
	}
	return len(pair.Leaf.DNSNames) > 0 && len(pair.Leaf.IPAddresses) == 0 &&
		len(pair.Leaf.URIs) == 0 && len(pair.Leaf.EmailAddresses) == 0
}

func archivedTLSPEM(root *os.Root, host string, owner func(os.FileInfo) bool) ([]byte, []byte, error) {
	combined := filepath.Join(host, "combined.pem")
	if _, err := root.Lstat(combined); err == nil {
		data, err := readTLSFile(root, combined, owner)
		if err != nil {
			return nil, nil, err
		}
		return splitArchivedTLSPEM(data)
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	cert, certErr := readTLSFile(root, filepath.Join(host, "cert.pem"), owner)
	key, keyErr := readTLSFile(root, filepath.Join(host, "key.pem"), owner)
	if certErr != nil || keyErr != nil {
		return nil, nil, errCPanelTLS
	}
	bundle := filepath.Join(host, "chain.pem")
	if _, err := root.Lstat(bundle); err == nil {
		chain, err := readTLSFile(root, bundle, owner)
		if err != nil {
			return nil, nil, err
		}
		cert = append(append(cert, '\n'), chain...)
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	return cert, key, nil
}

func splitArchivedTLSPEM(raw []byte) (certificate, key []byte, err error) {
	for raw = bytes.TrimSpace(raw); len(raw) != 0; raw = bytes.TrimSpace(raw) {
		block, rest := pem.Decode(raw)
		if block == nil || !bytes.HasPrefix(raw, []byte("-----BEGIN "+block.Type+"-----")) {
			return nil, nil, errCPanelTLS
		}
		switch block.Type {
		case "CERTIFICATE":
			certificate = append(certificate, pem.EncodeToMemory(block)...)
		case "RSA PRIVATE KEY", "EC PRIVATE KEY", "PRIVATE KEY":
			if len(key) != 0 {
				return nil, nil, errCPanelTLS
			}
			key = pem.EncodeToMemory(block)
		default:
			return nil, nil, errCPanelTLS
		}
		raw = rest
	}
	return certificate, key, nil
}

func tlsSiteStorage(site int64) string { return fmt.Sprintf(".hostkit/tls-site-%d", site) }

func (e *Executor) importCPanelTLS(_ context.Context, tenant string, payload json.RawMessage) (string, error) {
	var in struct {
		cpanelWebInput
		Hostname string   `json:"hostname"`
		Hosts    []string `json:"site_hostnames"`
	}
	if json.Unmarshal(payload, &in) != nil || !cpanelTenant.MatchString(tenant) || in.Tenant != tenant ||
		!cpanelImportID.MatchString(in.ID) || validateHostname(in.Hostname) != nil || in.Site <= 0 {
		return "", ErrScope
	}
	if _, err := in.uid(); err != nil {
		return "", ErrScope
	}
	public := sitePublicPath(in.Site)
	files, err := e.files.Lstat(public)
	if err != nil || !files.IsDir() {
		return "", ErrScope
	}
	marker := filepath.Join(filepath.Dir(public), ".cpanel-"+in.ID)
	markerInfo, err := e.files.Lstat(marker)
	if err != nil || !markerInfo.Mode().IsRegular() || !trustedOwner(markerInfo) || markerInfo.Size() > 128 {
		return "", ErrScope
	}
	markerData, err := e.files.ReadFile(marker)
	if err != nil || string(markerData) != cpanelFileID(files) {
		return "", ErrScope
	}
	if os.Getenv("HOSTKIT_IMPORTED_TLS_ROOT") == "" {
		return "ACME: archived TLS is disabled on the agent", nil
	}
	edge, err := openImportedTLSRoot()
	if err != nil {
		return "", errCPanelTLS
	}
	edge.Close()

	tree, uid, err := openCPanelDelivery(tenant, in.ID, "tls", in.UID)
	if err != nil {
		return "", errCPanelTLS
	}
	defer tree.Close()
	dir, err := tree.Lstat(in.Hostname)
	if err != nil || !dir.IsDir() || !cpanelOwner(dir, uid, 0700) {
		return "", errCPanelTLS
	}
	owner := func(info os.FileInfo) bool { return cpanelOwner(info, uid, 0600) }
	cert, key, err := archivedTLSPEM(tree, in.Hostname, owner)
	if err != nil || !validArchivedTLS(in.Hostname, cert, key, time.Now(), in.Hosts...) {
		return "ACME: archived TLS pair did not pass validation", nil
	}
	if err := ensureClientDir(e.files); err != nil {
		return "", errCPanelTLS
	}
	location := filepath.Join(tlsSiteStorage(in.Site), in.Hostname)
	if err := e.files.MkdirAll(location, 0700); err != nil ||
		atomicWrite(e.files, filepath.Join(location, "cert.pem"), cert, 0600) != nil ||
		atomicWrite(e.files, filepath.Join(location, "key.pem"), key, 0600) != nil {
		return "", errCPanelTLS
	}
	return "archived TLS pair installed for verified deployment", nil
}

func openImportedTLSRoot() (*os.Root, error) {
	name := os.Getenv("HOSTKIT_IMPORTED_TLS_ROOT")
	if trustedBackupDir(name) != nil {
		return nil, errCPanelTLS
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, errCPanelTLS
	}
	for _, directory := range []string{"dynamic", "certs"} {
		info, err := root.Lstat(directory)
		if err != nil || !info.IsDir() || !trustedOwner(info) || info.Mode().Perm() != 0700 {
			root.Close()
			return nil, errCPanelTLS
		}
	}
	return root, nil
}

func tlsSiteEdgeName(tenant string, site int64) string {
	return tenant + "-" + strconv.FormatInt(site, 10)
}

type ingressCertificate struct {
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
}

func (e *Executor) syncSiteCertificates(tenant string, site int64, hosts []string) error {
	if os.Getenv("HOSTKIT_IMPORTED_TLS_ROOT") == "" {
		return nil
	}
	if !cpanelTenant.MatchString(tenant) || site <= 0 {
		return nil // Legacy developer tenants have no imported certificates.
	}
	root, err := openImportedTLSRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return e.writeSiteCertificates(root, tenant, site, hosts)
}

func (e *Executor) writeSiteCertificates(root *os.Root, tenant string, site int64, hosts []string) error {
	name := tlsSiteEdgeName(tenant, site)
	config := "dynamic/" + name + ".yml"
	var certificates []ingressCertificate
	for _, host := range hosts {
		if validateHostname(host) != nil {
			return errCPanelTLS
		}
		private := filepath.Join(tlsSiteStorage(site), host)
		if _, err := e.files.Lstat(private); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return errCPanelTLS
		}
		cert, certErr := readTLSFile(e.files, filepath.Join(private, "cert.pem"), trustedOwner)
		key, keyErr := readTLSFile(e.files, filepath.Join(private, "key.pem"), trustedOwner)
		if certErr != nil || keyErr != nil {
			return errCPanelTLS
		}
		if !validArchivedTLS(host, cert, key, time.Now(), hosts...) {
			continue
		}
		reference := filepath.Join("certs", name, host)
		if err := root.MkdirAll(reference, 0700); err != nil ||
			atomicWrite(root, filepath.Join(reference, "cert.pem"), cert, 0600) != nil ||
			atomicWrite(root, filepath.Join(reference, "key.pem"), key, 0600) != nil {
			return errCPanelTLS
		}
		certificates = append(certificates, ingressCertificate{
			CertFile: filepath.Join(tlsIngressMount, reference, "cert.pem"),
			KeyFile:  filepath.Join(tlsIngressMount, reference, "key.pem"),
		})
	}
	if len(certificates) == 0 {
		if err := root.Remove(config); err != nil && !os.IsNotExist(err) {
			return errCPanelTLS
		}
		return root.RemoveAll(filepath.Join("certs", name))
	}
	raw, err := yaml.Marshal(map[string]any{"tls": map[string]any{"certificates": certificates}})
	if err != nil {
		return errCPanelTLS
	}
	return atomicWrite(root, config, raw, 0600)
}

func removeTenantCertificates(tenant string) error {
	if os.Getenv("HOSTKIT_IMPORTED_TLS_ROOT") == "" || !cpanelTenant.MatchString(tenant) {
		return nil
	}
	root, err := openImportedTLSRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	for _, folder := range []string{"dynamic", "certs"} {
		directory, err := root.Open(folder)
		if err != nil {
			return errCPanelTLS
		}
		names, err := directory.Readdirnames(-1)
		directory.Close()
		if err != nil {
			return errCPanelTLS
		}
		for _, name := range names {
			if strings.HasPrefix(name, tenant+"-") {
				if err := root.RemoveAll(filepath.Join(folder, name)); err != nil {
					return errCPanelTLS
				}
			}
		}
	}
	return nil
}
