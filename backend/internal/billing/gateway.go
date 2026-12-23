package billing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type GatewayConfig struct {
	BaseURL, APIKey, WebhookSecret, SuccessURL, PortalURL string
	Grace                                                 time.Duration
}

type Gateway struct {
	GatewayConfig
	http *http.Client
}

type CheckoutRequest struct {
	TenantID, PlanID, AmountCents     int64
	PlanName, Currency, CustomerEmail string
	CustomerName, IdempotencyKey      string
}

type GatewayInvoice struct {
	ID         string         `json:"id"`
	ShortCode  string         `json:"short_code"`
	Status     string         `json:"status"`
	Currency   string         `json:"currency"`
	Total      string         `json:"total"`
	PaymentURL string         `json:"payment_url"`
	Metadata   map[string]any `json:"metadata"`
}

type GatewayEvent struct {
	ID, Event, InvoiceID, Status, ShortCode string
	Metadata                                map[string]any
}

func NewGateway(cfg GatewayConfig) (*Gateway, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" || strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.WebhookSecret) == "" {
		return nil, errors.New("payment gateway URL, API key and webhook secret are required")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || !localBillingHost(u.Hostname()))) {
		return nil, errors.New("payment gateway URL must use HTTPS or loopback HTTP")
	}
	if cfg.Grace == 0 {
		cfg.Grace = 7 * 24 * time.Hour
	}
	if cfg.Grace < time.Second {
		return nil, errors.New("invalid payment gateway grace period")
	}
	return &Gateway{GatewayConfig: cfg, http: &http.Client{Timeout: 8 * time.Second}}, nil
}

func (g *Gateway) Checkout(ctx context.Context, req CheckoutRequest) (GatewayInvoice, error) {
	if req.AmountCents < 1 || req.Currency == "" || req.TenantID < 1 || req.PlanID < 1 {
		return GatewayInvoice{}, errors.New("checkout requires tenant, plan, amount and currency")
	}
	amount := fmt.Sprintf("%d.%02d", req.AmountCents/100, req.AmountCents%100)
	payload := map[string]any{
		"currency":       strings.ToUpper(req.Currency),
		"customer_email": req.CustomerEmail,
		"customer_name":  req.CustomerName,
		"status":         "pending",
		"notes":          "HostKit plan " + req.PlanName,
		"items": []map[string]any{{
			"description": req.PlanName, "quantity": 1, "unit_price": amount,
		}},
		"metadata": map[string]any{
			"tenant_id": req.TenantID, "plan_id": req.PlanID, "checkout_key": req.IdempotencyKey, "source": "hostkit",
		},
	}
	var invoice GatewayInvoice
	if err := g.do(ctx, http.MethodPost, "/api/v1/invoices", payload, req.IdempotencyKey, &invoice); err != nil {
		return GatewayInvoice{}, err
	}
	if invoice.ID == "" || invoice.PaymentURL == "" {
		return GatewayInvoice{}, errors.New("payment gateway returned no checkout URL")
	}
	return invoice, nil
}

func (g *Gateway) Invoice(ctx context.Context, id string) (GatewayInvoice, error) {
	var invoice GatewayInvoice
	err := g.do(ctx, http.MethodGet, "/api/v1/invoices/"+url.PathEscape(id), nil, "", &invoice)
	return invoice, err
}

func (g *Gateway) Invoices(ctx context.Context, tenantID int64) ([]GatewayInvoice, error) {
	var payload struct {
		Items    []GatewayInvoice `json:"items"`
		Invoices []GatewayInvoice `json:"invoices"`
	}
	if err := g.do(ctx, http.MethodGet, "/api/v1/invoices", nil, "", &payload); err != nil {
		return nil, err
	}
	items := payload.Items
	if len(items) == 0 {
		items = payload.Invoices
	}
	out := make([]GatewayInvoice, 0, len(items))
	for _, item := range items {
		if tenantID == 0 || metadataInt(item.Metadata, "tenant_id") == tenantID {
			out = append(out, item)
		}
	}
	return out, nil
}

func (g *Gateway) Portal(ctx context.Context, invoiceID string) (string, error) {
	if g.PortalURL != "" {
		return g.PortalURL, nil
	}
	if invoiceID == "" {
		if g.SuccessURL != "" {
			return g.SuccessURL, nil
		}
		return g.BaseURL, nil
	}
	invoice, err := g.Invoice(ctx, invoiceID)
	if err != nil {
		return "", err
	}
	if invoice.PaymentURL != "" {
		return invoice.PaymentURL, nil
	}
	return g.BaseURL, nil
}

func VerifyGatewaySignature(body []byte, signature, timestamp, secret string, now time.Time) error {
	signature = strings.TrimSpace(signature)
	hexDigest, ok := strings.CutPrefix(signature, "sha256=")
	if !ok || hexDigest == "" || secret == "" {
		return errors.New("invalid payment gateway signature")
	}
	got, err := hex.DecodeString(hexDigest)
	if err != nil {
		return errors.New("invalid payment gateway signature")
	}
	if strings.TrimSpace(timestamp) == "" {
		return errors.New("payment gateway timestamp is required")
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid payment gateway timestamp")
	}
	ts := time.Unix(unix, 0)
	if ts.Before(now.Add(-5*time.Minute)) || ts.After(now.Add(5*time.Minute)) {
		return errors.New("payment gateway timestamp outside tolerance")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "." + string(body)))
	if subtle.ConstantTimeCompare(got, mac.Sum(nil)) != 1 {
		return errors.New("payment gateway signature mismatch")
	}
	return nil
}

func ParseGatewayEvent(body []byte) (GatewayEvent, error) {
	var raw struct {
		Event     string         `json:"event"`
		InvoiceID string         `json:"invoice_id"`
		Status    string         `json:"status"`
		ShortCode string         `json:"short_code"`
		Timestamp string         `json:"timestamp"`
		Metadata  map[string]any `json:"metadata"`
		ID        string         `json:"id"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return GatewayEvent{}, err
	}
	if raw.Event == "" || raw.InvoiceID == "" {
		return GatewayEvent{}, errors.New("payment gateway event is missing invoice details")
	}
	id := raw.ID
	if id == "" {
		id = raw.Event + ":" + raw.InvoiceID + ":" + raw.Timestamp + ":" + raw.Status
	}
	return GatewayEvent{ID: id, Event: raw.Event, InvoiceID: raw.InvoiceID, Status: raw.Status, ShortCode: raw.ShortCode, Metadata: raw.Metadata}, nil
}

func MapGatewayStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "paid", "active":
		return "active"
	case "trialing":
		return "trialing"
	case "overdue", "past_due":
		return "past_due"
	case "pending", "draft", "incomplete":
		return "incomplete"
	case "cancelled", "canceled", "refunded":
		return "canceled"
	case "unpaid":
		return "unpaid"
	case "paused":
		return "paused"
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

func MapGatewayEvent(event, status string) string {
	switch event {
	case "invoice.paid", "subscription.active", "subscription.resumed":
		return "active"
	case "invoice.overdue", "invoice.payment_failed", "subscription.past_due":
		return "past_due"
	case "invoice.cancelled", "invoice.canceled", "invoice.refunded", "subscription.cancelled", "subscription.canceled":
		return "canceled"
	case "subscription.paused":
		return "paused"
	default:
		return MapGatewayStatus(status)
	}
}

func metadataInt(metadata map[string]any, key string) int64 {
	if metadata == nil {
		return 0
	}
	switch value := metadata[key].(type) {
	case float64:
		return int64(value)
	case json.Number:
		n, _ := value.Int64()
		return n
	case int64:
		return value
	case int:
		return int64(value)
	case string:
		n, _ := strconv.ParseInt(value, 10, 64)
		return n
	}
	return 0
}

func MetadataInt(metadata map[string]any, key string) int64 { return metadataInt(metadata, key) }

func (g *Gateway) do(ctx context.Context, method, path string, payload any, idempotency string, dest any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.APIKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("payment gateway request failed: %s", resp.Status)
	}
	if dest == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dest)
}
