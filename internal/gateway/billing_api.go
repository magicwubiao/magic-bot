package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/store"
)

// planConfig finds the configured plan by id (case-insensitive).
func (s *HTTPServer) planConfig(id string) (*config.PlanConfig, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for i := range s.opts.Plans {
		if strings.EqualFold(s.opts.Plans[i].ID, id) {
			return &s.opts.Plans[i], true
		}
	}
	if id == "free" || id == "" {
		return &config.PlanConfig{ID: "free", Name: "Free"}, true
	}
	return nil, false
}

// priceFor resolves the effective price of a model: a pricing override stored
// in the database wins over the static configuration.
func (s *HTTPServer) priceFor(ctx context.Context, model string) store.Price {
	if s.db != nil {
		if p, err := s.db.PricingByModel(ctx, model); err == nil {
			return store.Price{PromptPerMillion: p.Prompt, CompletionPerMillion: p.Completion}
		}
	}
	return s.opts.Pricing[model]
}

// --- Billing orders ---------------------------------------------------------

func (s *HTTPServer) handleBillingOrders(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	switch r.Method {
	case http.MethodGet:
		userID := p.UserID
		if p.IsAdmin() && r.URL.Query().Get("all") == "1" {
			userID = 0
		}
		limit := 50
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		orders, err := s.db.ListBillingOrders(r.Context(), userID, limit)
		if err != nil {
			s.log.Error("list billing orders failed", "err", err)
			writeError(w, http.StatusInternalServerError, "failed to list orders")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"orders": orders})
	case http.MethodPost:
		var req struct {
			Plan string `json:"plan"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		plan, ok := s.planConfig(req.Plan)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown plan")
			return
		}
		if _, ok := s.planByID(req.Plan); !ok {
			writeError(w, http.StatusBadRequest, "unknown plan")
			return
		}
		// Free plans are activated immediately; paid plans await payment
		// confirmation by an administrator.
		if plan.PriceCents <= 0 {
			if err := s.db.SetUserPlan(r.Context(), p.UserID, strings.ToLower(plan.ID)); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to update plan")
				return
			}
			s.audit(r, p, "billing.plan", "user:"+strconv.FormatInt(p.UserID, 10), plan.ID)
			writeJSON(w, http.StatusOK, map[string]any{"plan": strings.ToLower(plan.ID), "order": nil})
			return
		}
		order := &store.BillingOrder{UserID: p.UserID, Plan: strings.ToLower(plan.ID), AmountCents: plan.PriceCents}
		if err := s.db.CreateBillingOrder(r.Context(), order); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to create order")
			return
		}
		s.audit(r, p, "billing.order.create", "order:"+strconv.FormatInt(order.ID, 10), order.Plan)
		writeJSON(w, http.StatusCreated, map[string]any{"order": order})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleBillingOrderByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/billing/orders/"), "/")
	parts := strings.Split(rest, "/")
	id, ok := parseID(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	order, err := s.db.BillingOrderByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	if order.UserID != p.UserID && !p.IsAdmin() {
		writeError(w, http.StatusForbidden, "not allowed to access this order")
		return
	}
	if len(parts) == 2 && parts[1] == "pay" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.startOrderPayment(w, r, order)
		return
	}
	if len(parts) == 2 && parts[1] == "confirm" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required to confirm payment")
			return
		}
		if err := s.db.MarkBillingOrderPaid(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "order is not pending")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to confirm order")
			return
		}
		if err := s.db.SetUserPlan(r.Context(), order.UserID, order.Plan); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to apply plan")
			return
		}
		updated, _ := s.db.BillingOrderByID(r.Context(), id)
		s.audit(r, p, "billing.order.paid", "order:"+strconv.FormatInt(id, 10), "user="+strconv.FormatInt(order.UserID, 10)+" plan="+order.Plan)
		writeJSON(w, http.StatusOK, map[string]any{"order": updated, "user_id": order.UserID, "plan": order.Plan})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"order": order})
	case http.MethodDelete:
		if err := s.db.CancelBillingOrder(r.Context(), id, order.UserID); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "only pending orders can be cancelled")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to cancel order")
			return
		}
		updated, _ := s.db.BillingOrderByID(r.Context(), id)
		s.audit(r, p, "billing.order.cancel", "order:"+strconv.FormatInt(id, 10), "")
		writeJSON(w, http.StatusOK, map[string]any{"order": updated})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Pricing overrides ------------------------------------------------------

func (s *HTTPServer) handlePricing(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		overrides := []store.PricingEntry{}
		if s.db != nil {
			if list, err := s.db.ListPricing(r.Context()); err == nil {
				overrides = list
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"pricing": s.opts.Pricing, "overrides": overrides})
	case http.MethodPut, http.MethodPost:
		p := principalFrom(r)
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required")
			return
		}
		var req struct {
			Model                string   `json:"model"`
			PromptPerMillion     *float64 `json:"prompt_per_million"`
			CompletionPerMillion *float64 `json:"completion_per_million"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		s.upsertPricing(w, r, strings.TrimSpace(req.Model), req.PromptPerMillion, req.CompletionPerMillion)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handlePricingByModel(w http.ResponseWriter, r *http.Request) {
	model := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/pricing/"), "/")
	if unescaped, err := url.PathUnescape(model); err == nil {
		model = unescaped
	}
	model = strings.TrimSpace(model)
	if model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	switch r.Method {
	case http.MethodGet:
		p, err := s.db.PricingByModel(r.Context(), model)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "no pricing override for this model")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to load pricing")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pricing": p})
	case http.MethodPut, http.MethodPatch, http.MethodPost:
		p := principalFrom(r)
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required")
			return
		}
		var req struct {
			PromptPerMillion     *float64 `json:"prompt_per_million"`
			CompletionPerMillion *float64 `json:"completion_per_million"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		s.upsertPricing(w, r, model, req.PromptPerMillion, req.CompletionPerMillion)
	case http.MethodDelete:
		p := principalFrom(r)
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required")
			return
		}
		if err := s.db.DeletePricing(r.Context(), model); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to delete pricing")
			return
		}
		s.audit(r, p, "pricing.delete", "model:"+model, "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) upsertPricing(w http.ResponseWriter, r *http.Request, model string, prompt, completion *float64) {
	if model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	if (prompt != nil && *prompt < 0) || (completion != nil && *completion < 0) {
		writeError(w, http.StatusBadRequest, "prices must be non-negative")
		return
	}
	entry := store.PricingEntry{Model: model}
	if existing, err := s.db.PricingByModel(r.Context(), model); err == nil {
		entry = *existing
	}
	if prompt != nil {
		entry.Prompt = *prompt
	}
	if completion != nil {
		entry.Completion = *completion
	}
	if err := s.db.UpsertPricing(r.Context(), entry); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to store pricing")
		return
	}
	s.audit(r, principalFrom(r), "pricing.upsert", "model:"+model, "")
	writeJSON(w, http.StatusOK, map[string]any{"pricing": entry})
}
