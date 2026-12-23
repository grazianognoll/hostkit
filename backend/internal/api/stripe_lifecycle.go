package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	stripe "github.com/stripe/stripe-go/v87"
)

func (s *Server) applyStripeSubscription(ctx context.Context, state repository.StripeState, sub *stripe.Subscription, bound bool, now time.Time) error {
	previous := state
	state.Provider, state.SubscriptionID, state.Status = "stripe", sub.ID, string(sub.Status)
	if !bound {
		state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = "", 0, 0
	}
	updateStripeGrace(&state, previous, now, s.stripe().Grace)
	state.RenewalAt = 0
	var item *stripe.SubscriptionItem
	if sub.Items != nil && !sub.Items.HasMore && len(sub.Items.Data) == 1 {
		item = sub.Items.Data[0]
		if sub.Status != stripe.SubscriptionStatusCanceled && sub.Status != stripe.SubscriptionStatusIncompleteExpired && !sub.CancelAtPeriodEnd && sub.CancelAt == 0 {
			state.RenewalAt = item.CurrentPeriodEnd
		}
	}
	if state.Status == "active" || state.Status == "trialing" {
		if item == nil || item.Price == nil || item.Quantity != 1 {
			return errors.New("Stripe subscription requires one fixed-price item")
		}
		plan, err := s.store.Plans().ByStripePrice(ctx, item.Price.ID)
		if err != nil {
			return err
		}
		before, err := s.store.Plans().ForTenant(ctx, state.TenantID)
		if err != nil {
			return err
		}
		if before.Plan.ID != plan.ID {
			actor, err := s.stripeJobActor(ctx, state.TenantID)
			if err != nil {
				return err
			}
			if err := s.store.Plans().Assign(ctx, state.TenantID, plan.ID); err != nil {
				return err
			}
			if err := s.publishPlanChange(ctx, actor, state.TenantID, before); err != nil {
				return err
			}
			if err := s.recordStripeChange(ctx, state.TenantID, 0, "system", "billing.plan.assigned", now, map[string]int64{"plan_id": plan.ID}); err != nil {
				return err
			}
		}
	}
	if state.GraceUntil > 0 && state.GraceUntil != previous.GraceUntil {
		if err := s.cfg.Notifications.EnqueueTenant(ctx, fmt.Sprintf("%s:%d", state.SubscriptionID, state.GraceUntil), notify.BillingGrace, state.TenantID,
			notify.Params{Date: time.Unix(state.GraceUntil, 0).UTC().Format("2006-01-02 15:04 UTC")}); err != nil {
			return err
		}
	}
	if state != previous {
		if err := s.store.Billing().SaveStripeState(ctx, state); err != nil {
			return err
		}
		if err := s.recordStripeChange(ctx, state.TenantID, 0, "system", "billing.subscription.changed", now, state); err != nil {
			return err
		}
	}
	if state.Status == "active" || state.Status == "trialing" {
		if err := s.activatePaidTenant(ctx, state.TenantID); err != nil {
			return err
		}
	}
	return s.reconcileStripeTenant(ctx, state, now)
}

func updateStripeGrace(state *repository.StripeState, previous repository.StripeState, now time.Time, grace time.Duration) {
	if state.Status != "past_due" {
		state.GraceUntil = 0
	} else if previous.Status != "past_due" || previous.SubscriptionID != state.SubscriptionID || previous.GraceUntil == 0 {
		state.GraceUntil = now.Add(grace).Unix()
	}
}

func (s *Server) stripeJobActor(ctx context.Context, id int64) (repository.User, error) {
	users, err := s.store.Users().ListByTenantID(ctx, id)
	if err != nil {
		return repository.User{}, err
	}
	for _, user := range users {
		if user.Role == repository.RoleClient {
			return user, nil
		}
	}
	return repository.User{}, errors.New("Stripe tenant has no client job owner")
}

func (s *Server) auditStripe(ctx context.Context, id, actor int64, role repository.Role, action, metadata string) error {
	_, err := s.store.AuditLogs().Create(ctx, repository.AuditLog{
		TenantID: &id, ActorID: actor, ActorRole: role, Action: action, Target: fmt.Sprintf("tenant:%d", id), Result: "success", Metadata: metadata,
	})
	return err
}

func (s *Server) recordStripeChange(ctx context.Context, id, actor int64, role repository.Role, action string, now time.Time, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := s.auditStripe(ctx, id, actor, role, action, string(payload)); err != nil {
		return err
	}
	return s.store.Billing().Enqueue(ctx, repository.BillingEvent{
		ID: action + ":" + rand.Text(), TenantID: id, Type: action, OccurredAt: now.Unix(), Data: payload,
	})
}

func (s *Server) makeBillingManual(ctx context.Context, id int64, user repository.User) error {
	state, err := s.store.Billing().StripeState(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now()
	if state.CheckoutUntil > now.Unix() {
		return mailRequestError{http.StatusConflict, "wait for the pending Stripe Checkout to expire or complete"}
	}
	if state.Provider == "manual" && state.CheckoutKey == "" {
		return nil
	}
	state.Provider, state.Status, state.RenewalAt, state.GraceUntil = "manual", "", 0, 0
	state.CheckoutKey, state.CheckoutPlan, state.CheckoutUntil = "", 0, 0
	if err := s.store.Billing().SaveStripeState(ctx, state); err != nil {
		return err
	}
	if err := s.recordStripeChange(ctx, id, user.ID, user.Role, "billing.provider.changed", now, state); err != nil {
		return err
	}
	return s.reconcileStripeTenant(ctx, state, now)
}

func (s *Server) reconcileStripeTenant(ctx context.Context, state repository.StripeState, now time.Time) error {
	tenant, err := s.store.Tenants().ByID(ctx, state.TenantID)
	if err != nil {
		return err
	}
	desired := state.DesiredServiceStatus(tenant, now.Unix())
	if desired == "" {
		return nil
	}
	if state.PendingJob != 0 && state.PendingStatus == desired {
		job, err := s.store.Jobs().ByID(ctx, state.PendingJob)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		switch job.Status {
		case repository.JobPending, repository.JobRunning, repository.JobDead:
			return nil
		}
	}
	actor, err := s.stripeJobActor(ctx, tenant.ID)
	if err != nil {
		return err
	}
	job, err := s.enqueueAgentActionJob(ctx, actor, "set_tenant_suspension", &tenant.ID, map[string]any{"status": desired, "reason": "billing"})
	if err != nil {
		return err
	}
	state.PendingJob, state.PendingStatus = job.ID, desired
	if err := s.store.Billing().SaveStripeState(ctx, state); err != nil {
		return err
	}
	return s.recordStripeChange(ctx, tenant.ID, 0, "system", "billing.service.queued", now, map[string]any{
		"job_id": job.ID, "status": desired, "reason": "billing", "subscription_status": state.Status,
	})
}

func (s *Server) RunStripeBilling(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if s.hostedBillingEnabled() {
			if err := s.reconcileStripeBilling(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("Stripe service reconciliation failed", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) reconcileStripeBilling(ctx context.Context, now time.Time) error {
	ids, err := s.store.Billing().StripeReconcileIDs(ctx, now.Unix())
	if err != nil {
		return err
	}
	var failed error
	for _, id := range ids {
		err := s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
			state, err := s.store.Billing().StripeState(ctx, id)
			if err != nil {
				return err
			}
			return s.reconcileStripeTenant(ctx, state, now)
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			failed = errors.Join(failed, fmt.Errorf("tenant %d: %w", id, err))
		}
	}
	return failed
}
