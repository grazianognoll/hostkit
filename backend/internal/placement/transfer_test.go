package placement

import (
	"testing"
	"time"
)

func TestTransferTokenRejectsExpiryForgeryAndMismatch(t *testing.T) {
	secret := "panel-signing-key"
	token, err := IssueTransferToken(secret, TransferClaims{
		MigrationID: 3, Tenant: "t0000000000000001", SourceNode: 1, TargetNode: 2, Direction: "export",
		Expires: time.Now().UTC().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTransferToken(secret, token, "t0000000000000001", "export", 3, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTransferToken(secret, token+"x", "t0000000000000001", "export", 3, time.Now().UTC()); err == nil {
		t.Fatal("expected forged token rejection")
	}
	if _, err := VerifyTransferToken(secret, token, "t0000000000000002", "export", 3, time.Now().UTC()); err == nil {
		t.Fatal("expected tenant mismatch rejection")
	}
	expired, err := IssueTransferToken(secret, TransferClaims{
		MigrationID: 3, Tenant: "t0000000000000001", SourceNode: 1, TargetNode: 2, Direction: "import",
		Expires: time.Now().UTC().Add(-time.Second), Nonce: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTransferToken(secret, expired, "t0000000000000001", "import", 3, time.Now().UTC()); err == nil {
		t.Fatal("expected expired token rejection")
	}
}
