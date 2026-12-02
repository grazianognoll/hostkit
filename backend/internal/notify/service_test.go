package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

type fakeTransport struct {
	recipients []string
	messages   []string
	err        error
}

func (f *fakeTransport) Send(_ context.Context, addr string, message []byte) error {
	f.recipients = append(f.recipients, addr)
	f.messages = append(f.messages, string(message))
	return f.err
}

func notificationFixture(t *testing.T) (*Service, *fakeTransport, *sql.DB, repository.User) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "notification.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "fixture", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient, Username: "fixture", PasswordHash: "unused", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		return store.Notifications().SetContact(ctx, user.ID, "customer@example.test")
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeTransport{}
	return &Service{store: store, box: box, transport: fake, from: "system@example.test", publicURL: "https://panel.example.test", Product: "HostKit"}, fake, db, user
}

func TestDeliveryRetryIdempotencyAndThrottling(t *testing.T) {
	n, fake, db, user := notificationFixture(t)
	ctx := t.Context()
	enq := func(key string) {
		t.Helper()
		if err := n.EnqueueUser(ctx, key, InvoicePaid, user.ID, Params{Link: "https://invoice.example.test/bearer-secret"}); err != nil {
			t.Fatal(err)
		}
	}
	enq("receipt")
	enq("receipt")
	var params string
	if err := db.QueryRow("SELECT params FROM notification_outbox").Scan(&params); err != nil || strings.Contains(params, "bearer-secret") {
		t.Fatalf("unexpected params or error: %q, %v", params, err)
	}
	fake.err = Fault{"SMTP recipient rejected (451)", true}
	if err := n.deliver(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	var created, available int64
	if err := db.QueryRow("SELECT status,created_at,available_at FROM notification_outbox").Scan(&status, &created, &available); err != nil || status != "pending" || available-created < 30 {
		t.Fatalf("delivery did not back off: status=%s created=%d available=%d err=%v", status, created, available, err)
	}
	makeDue := func() {
		t.Helper()
		if _, err := db.Exec("UPDATE notification_outbox SET available_at=0 WHERE status='pending'"); err != nil {
			t.Fatal(err)
		}
	}
	makeDue()
	fake.err = nil
	if err := n.deliver(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fake.messages) != 1 {
		t.Fatalf("recipient throttle bypassed: %d sends", len(fake.messages))
	}
	if _, err := db.Exec("UPDATE notification_rate SET next_at=0"); err != nil {
		t.Fatal(err)
	}
	makeDue()
	if err := n.deliver(ctx); err != nil {
		t.Fatal(err)
	}
	enq("receipt")
	if err := n.deliver(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("duplicate found after successful retry: %v", err)
	}
	var items int
	if err := db.QueryRow("SELECT COUNT(*) FROM notification_outbox WHERE status='sent' AND attempts=2 AND params=''").Scan(&items); err != nil || items != 1 {
		t.Fatalf("sent=%d err=%v", items, err)
	}
	if len(fake.messages) != 2 {
		t.Fatalf("unexpected sends: %d", len(fake.messages))
	}
	for _, msg := range fake.messages {
		for _, value := range []string{"Message-ID: <" + repository.TokenDigest("invoice_paid:receipt:1"), "text/plain", "text/html", "bearer-secret"} {
			if !strings.Contains(msg, value) {
				t.Fatalf("message is missing %q", value)
			}
		}
	}
}

func TestLeaseRecoveryDoesNotReplayAnUncertainSubmission(t *testing.T) {
	n, _, db, user := notificationFixture(t)
	ctx := t.Context()
	if err := n.EnqueueUser(ctx, "service", Suspended, user.ID, Params{}); err != nil {
		t.Fatal(err)
	}
	repo := n.store.Notifications()
	now := time.Now().Unix()
	first, err := repo.Claim(ctx, now, now+2, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Claim(ctx, now+1, now+10, "early"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("claimed live lease: %v", err)
	}
	second, err := repo.Claim(ctx, now+2, now+10, "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.BeginSubmission(ctx, first, now+2); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale lease submitted: %v", err)
	}
	if err := repo.BeginSubmission(ctx, second, now+2); err != nil {
		t.Fatal(err)
	}
	if err := repo.Expire(ctx, now+11); err != nil {
		t.Fatal(err)
	}
	var submission string
	if err := db.QueryRow("SELECT status FROM notification_outbox").Scan(&submission); err != nil || submission != "submitting" {
		t.Fatalf("submission did not outlive its original claim lease: %q, %v", submission, err)
	}
	if err := repo.Expire(ctx, now+32); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Claim(ctx, now+32, now+90, "third"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ambiguous delivery reclaimed: %v", err)
	}
	var status, message, params string
	if err := db.QueryRow("SELECT status,error,params FROM notification_outbox").Scan(&status, &message, &params); err != nil ||
		status != "dead" || message != "SMTP delivery outcome unknown" || params != "" {
		t.Fatalf("%q %q %q err=%v", status, message, params, err)
	}
}

func TestObservationRearmsAndHonorsPreferences(t *testing.T) {
	n, fake, db, user := notificationFixture(t)
	ctx := t.Context()
	now := time.Now()
	observe := func(active bool, when time.Time) {
		t.Helper()
		if err := n.Observe(ctx, *user.TenantID, "disk:80", Quota, active, Params{Resource: "disk", Threshold: 80}, when); err != nil {
			t.Fatal(err)
		}
	}
	observe(true, now)
	observe(true, now.Add(time.Hour))
	observe(true, now.Add(24*time.Hour))
	observe(false, now.Add(25*time.Hour))
	observe(true, now.Add(26*time.Hour))
	off := false
	if _, err := n.store.Notifications().SetPreferences(ctx, user.ID, &off, nil); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := n.deliver(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM notification_outbox WHERE status='skipped'").Scan(&count); err != nil || count != 3 || len(fake.messages) != 0 {
		t.Fatalf("skipped=%d sends=%d err=%v", count, len(fake.messages), err)
	}
	if err := n.EnqueueUser(ctx, "critical", Suspended, user.ID, Params{}); err != nil {
		t.Fatal(err)
	}
	if err := n.deliver(ctx); err != nil || len(fake.messages) != 1 {
		t.Fatalf("critical message suppressed: %v", err)
	}
}

func TestHTMLAndHeaderProtection(t *testing.T) {
	n, _, _, _ := notificationFixture(t)
	message := repository.Notification{Key: "test", Template: Certificate, Recipient: "user@example.test"}
	rendered, err := n.render(message, Params{Resource: "<script>alert(1)</script>", Date: "2026-12-01"})
	if err != nil {
		t.Fatal(err)
	}
	email, err := mail.ReadMessage(strings.NewReader(string(rendered)))
	if err != nil {
		t.Fatal(err)
	}
	_, media, err := mime.ParseMediaType(email.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	parts := multipart.NewReader(email.Body, media["boundary"])
	if _, err := parts.NextPart(); err != nil {
		t.Fatal(err)
	}
	html, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(html)
	if err != nil || strings.Contains(string(content), "<script>") || !strings.Contains(string(content), "&lt;script&gt;") {
		t.Fatalf("HTML escaping failed: %v", err)
	}
	for _, address := range []string{"display name <a@example.test>", "a@example.test\r\nBcc:b@example.test", "a@example.test,b@example.test", "a@", "a@example.test\x00"} {
		if ValidAddress(address) {
			t.Fatalf("accepted %q", address)
		}
	}
	n.Product = "HostKit\r\nBcc: attacker@example.test"
	message.Template = Welcome
	if _, err := n.render(message, Params{}); err == nil {
		t.Fatal("accepted injected subject")
	}
}

func TestFailedDeliveryRedactsUnknownErrors(t *testing.T) {
	n, fake, db, user := notificationFixture(t)
	fake.err = errors.New("sentinel-secret returned by remote")
	if err := n.EnqueueUser(t.Context(), "reset", PasswordReset, user.ID, Params{Link: "https://panel.example.test/auth/reset-password#token=sentinel-secret"}); err != nil {
		t.Fatal(err)
	}
	if err := n.deliver(t.Context()); err != nil {
		t.Fatal(err)
	}
	items, err := n.store.Notifications().Recent(t.Context())
	result, _ := json.Marshal(items)
	if err != nil || len(items) != 1 || items[0].Status != "dead" || strings.Contains(string(result), "sentinel-secret") {
		t.Fatalf("%s err=%v", result, err)
	}
	var params string
	if err := db.QueryRow("SELECT params FROM notification_outbox").Scan(&params); err != nil || params != "" {
		t.Fatalf("terminal delivery retained params: %q", params)
	}
}
