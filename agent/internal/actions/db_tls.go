package actions

import (
	"crypto/x509"
	"fmt"
	"os"
)

func allowUnverifiedDBTLS() bool {
	return os.Getenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS") == "1"
}

func mysqlTLSArgs() ([]string, error) {
	if ca := os.Getenv("HOSTKIT_MYSQL_ADMIN_CA"); ca != "" {
		return []string{"--ssl-mode=VERIFY_IDENTITY", "--ssl-ca=" + ca}, nil
	}
	if allowUnverifiedDBTLS() {
		return []string{"--ssl-mode=REQUIRED"}, nil
	}
	return nil, fmt.Errorf("HOSTKIT_MYSQL_ADMIN_CA is required for verified MySQL TLS")
}

func caStatus(variable string) string {
	path := os.Getenv(variable)
	if path == "" && allowUnverifiedDBTLS() {
		return "development_unverified"
	}
	pem, err := os.ReadFile(path)
	if err != nil || !x509.NewCertPool().AppendCertsFromPEM(pem) {
		return "missing_or_invalid_ca"
	}
	return "ok"
}
