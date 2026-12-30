package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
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

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/store"
)

const defaultStripeAPIBase = "https://api.stripe.com"

func paymentProvider(cfg config.PaymentConfig) string {
	return strings.ToLower(strings.TrimSpace(cfg.Provider))
}

func paymentCurrency(cfg config.PaymentConfig) string {
	if c := strings.ToLower(strings.TrimSpace(cfg.Currency)); c != "" {
		return c
	}
	return "usd"
}

func stripeAPIBase(cfg config.PaymentConfig) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = defaultStripeAPIBase
	}
	return base
}

// stripeFormPost posts application/x-www-form-urlencoded params to the Stripe
// API and decodes the JSON response. Non-2xx responses become errors.
func stripeFormPost(ctx context.Context, cfg config.PaymentConfig, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, stripeAPIBase(cfg)+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.SecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Timeout: 20 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error.Message != "" {
			return fmt.Errorf("stripe: %s", e.Error.Message)
		}
		return fmt.Errorf("stripe: HTTP %d", res.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("stripe: decode response: %w", err)
		}
	}
	return nil
}

type stripeCheckoutSession struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// createStripeCheckout creates a Checkout Session for one order.
func (s *HTTPServer) createStripeCheckout(ctx context.Context, r *http.Request, order *store.BillingOrder) (*stripeCheckoutSession, error) {
	cfg := s.opts.Payment
	base := s.publicBase(r)
	successURL := strings.TrimSpace(cfg.SuccessURL)
	if successURL == "" {
		successURL = base + "/#usage?paid=" + strconv.FormatInt(order.ID, 10)
	}
	cancelURL := strings.TrimSpace(cfg.CancelURL)
	if cancelURL == "" {
		cancelURL = base + "/#team"
	}
	planName := order.Plan
	if p, ok := s.planConfig(order.Plan); ok && p.Name != "" {
		planName = p.Name
	}
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("success_url", successURL)
	form.Set("cancel_url", cancelURL)
	form.Set("client_reference_id", strconv.FormatInt(order.ID, 10))
	form.Set("metadata[order_id]", strconv.FormatInt(order.ID, 10))
	form.Set("metadata[user_id]", strconv.FormatInt(order.UserID, 10))
	form.Set("line_items[0][quantity]", "1")
	form.Set("line_items[0][price_data][currency]", paymentCurrency(cfg))
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(order.AmountCents, 10))
	form.Set("line_items[0][price_data][product_data][name]", "Plan: "+planName)
	var out stripeCheckoutSession
	if err := stripeFormPost(ctx, cfg, "/v1/checkout/sessions", form, &out); err != nil {
		return nil, err
	}
	if out.URL == "" {
		return nil, errors.New("stripe: empty checkout url")
	}
	return &out, nil
}

// startOrderPayment handles POST /api/billing/orders/{id}/pay.
func (s *HTTPServer) startOrderPayment(w http.ResponseWriter, r *http.Request, order *store.BillingOrder) {
	if order.Status != "pending" {
		writeError(w, http.StatusConflict, "order is not pending")
		return
	}
	cfg := s.opts.Payment
	if paymentProvider(cfg) != "stripe" || strings.TrimSpace(cfg.SecretKey) == "" {
		writeError(w, http.StatusNotImplemented, "online payment gateway is not configured")
		return
	}
	session, err := s.createStripeCheckout(r.Context(), r, order)
	if err != nil {
		s.log.Error("create checkout session failed", "order", order.ID, "err", err)
		writeError(w, http.StatusBadGateway, "failed to create payment session")
		return
	}
	if err := s.db.SetBillingOrderPaymentRef(r.Context(), order.ID, "stripe", session.ID); err != nil {
		s.log.Warn("store payment ref failed", "order", order.ID, "err", err)
	}
	s.audit(r, principalFrom(r), "billing.order.pay", "order:"+strconv.FormatInt(order.ID, 10), "session="+session.ID)
	writeJSON(w, http.StatusOK, map[string]any{"checkout_url": session.URL, "session_id": session.ID})
}

// verifyStripeSignature validates the Stripe-Signature header against payload.
func verifyStripeSignature(secret string, payload []byte, header string, now time.Time, tolerance time.Duration) bool {
	if secret == "" || header == "" {
		return false
	}
	var timestamp int64
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			v, err := strconv.ParseInt(kv[1], 10, 64)
			if err == nil {
				timestamp = v
			}
		case "v1":
			sigs = append(sigs, kv[1])
		}
	}
	if timestamp == 0 || len(sigs) == 0 {
		return false
	}
	if tolerance > 0 {
		diff := now.Unix() - timestamp
		if diff < 0 {
			diff = -diff
		}
		if time.Duration(diff)*time.Second > tolerance {
			return false
		}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte("."))
	mac.Write(payload)
	expected := mac.Sum(nil)
	for _, sig := range sigs {
		got, err := hex.DecodeString(sig)
		if err == nil && hmac.Equal(got, expected) {
			return true
		}
	}
	return false
}

type stripeEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object struct {
			ID                string            `json:"id"`
			ClientReferenceID string            `json:"client_reference_id"`
			PaymentIntent     string            `json:"payment_intent"`
			AmountTotal       int64             `json:"amount_total"`
			Currency          string            `json:"currency"`
			PaymentStatus     string            `json:"payment_status"`
			Metadata          map[string]string `json:"metadata"`
		} `json:"object"`
	} `json:"data"`
}

// handlePaymentWebhook receives asynchronous payment notifications from the
// configured provider and settles the matching pending order.
func (s *HTTPServer) handlePaymentWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	cfg := s.opts.Payment
	if paymentProvider(cfg) != "stripe" || strings.TrimSpace(cfg.WebhookSecret) == "" {
		writeError(w, http.StatusNotImplemented, "payment webhook is not configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	if !verifyStripeSignature(cfg.WebhookSecret, body, r.Header.Get("Stripe-Signature"), time.Now(), 5*time.Minute) {
		writeError(w, http.StatusBadRequest, "invalid signature")
		return
	}
	var ev stripeEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		writeError(w, http.StatusBadRequest, "invalid event payload")
		return
	}
	switch ev.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
	default:
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "ignored": true})
		return
	}
	obj := ev.Data.Object
	if obj.PaymentStatus != "" && obj.PaymentStatus != "paid" {
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "ignored": "not paid"})
		return
	}
	orderIDStr := strings.TrimSpace(obj.Metadata["order_id"])
	if orderIDStr == "" {
		orderIDStr = strings.TrimSpace(obj.ClientReferenceID)
	}
	orderID, err := strconv.ParseInt(orderIDStr, 10, 64)
	if err != nil || orderID <= 0 {
		writeError(w, http.StatusBadRequest, "missing order id")
		return
	}
	order, err := s.db.BillingOrderByID(r.Context(), orderID)
	if err != nil {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	if obj.AmountTotal > 0 && order.AmountCents > 0 && obj.AmountTotal != order.AmountCents {
		s.log.Error("payment amount mismatch", "order", order.ID, "expected", order.AmountCents, "got", obj.AmountTotal)
		writeError(w, http.StatusBadRequest, "amount mismatch")
		return
	}
	ref := strings.TrimSpace(obj.PaymentIntent)
	if ref == "" {
		ref = strings.TrimSpace(obj.ID)
	}
	if err := s.settlePaidOrder(r.Context(), order, "stripe", ref); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "order is not pending")
			return
		}
		s.log.Error("settle paid order failed", "order", order.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to settle order")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "order_id": order.ID})
}

// settlePaidOrder applies a successful payment: marks the order paid, upgrades
// the plan and issues an invoice. Repeated calls for an already-paid order are
// idempotent.
func (s *HTTPServer) settlePaidOrder(ctx context.Context, order *store.BillingOrder, provider, ref string) error {
	err := s.db.MarkBillingOrderPaid(ctx, order.ID)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			cur, gerr := s.db.BillingOrderByID(ctx, order.ID)
			if gerr == nil && (cur.Status == "paid" || cur.Status == "refunded") {
				return nil // duplicate webhook / already settled
			}
			return err
		}
		return err
	}
	if err := s.db.SetUserPlan(ctx, order.UserID, order.Plan); err != nil {
		return err
	}
	if ref != "" {
		_ = s.db.SetBillingOrderPaymentRef(ctx, order.ID, provider, ref)
	}
	inv := &store.BillingInvoice{
		OrderID: order.ID, UserID: order.UserID, Plan: order.Plan,
		AmountCents: order.AmountCents, Currency: paymentCurrency(s.opts.Payment),
		Provider: provider, ProviderRef: ref, Status: "paid",
	}
	if err := s.db.CreateInvoice(ctx, inv); err != nil {
		return err
	}
	if s.opts.Notifications != nil {
		s.opts.Notifications.Publish("u"+strconv.FormatInt(order.UserID, 10), notify.Notification{
			Kind:  "billing",
			Title: "支付成功",
			Body:  fmt.Sprintf("套餐 %s 已生效，发票号 %s", order.Plan, inv.Number),
			Link:  "usage",
		})
	}
	return nil
}

// handleInvoices serves GET /api/billing/invoices (list) .
func (s *HTTPServer) handleInvoices(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	userID := int64(0)
	if p != nil && p.UserID > 0 {
		userID = p.UserID
	}
	if p != nil && p.IsAdmin() && r.URL.Query().Get("all") == "1" {
		userID = 0
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	list, err := s.db.ListInvoices(r.Context(), userID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list invoices")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invoices": list})
}

// handleInvoiceByID serves GET /api/billing/invoices/{id} and
// POST /api/billing/invoices/{id}/refund.
func (s *HTTPServer) handleInvoiceByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/billing/invoices/"), "/")
	parts := strings.Split(rest, "/")
	id, ok := parseID(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "invoice not found")
		return
	}
	inv, err := s.db.InvoiceByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "invoice not found")
		return
	}
	p := principalFrom(r)
	if p == nil || (inv.UserID != p.UserID && !p.IsAdmin()) {
		writeError(w, http.StatusForbidden, "not allowed to access this invoice")
		return
	}
	if len(parts) == 2 && parts[1] == "refund" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required to refund")
			return
		}
		s.refundInvoice(w, r, inv)
		return
	}
	if len(parts) != 1 || r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invoice": inv})
}

func (s *HTTPServer) refundInvoice(w http.ResponseWriter, r *http.Request, inv *store.BillingInvoice) {
	if inv.Status != "paid" {
		writeError(w, http.StatusConflict, "invoice is not paid")
		return
	}
	cfg := s.opts.Payment
	if inv.Provider == "stripe" && paymentProvider(cfg) == "stripe" && strings.TrimSpace(cfg.SecretKey) != "" {
		if !strings.HasPrefix(inv.ProviderRef, "pi_") {
			writeError(w, http.StatusBadRequest, "missing Stripe payment reference; refund manually in the Stripe dashboard")
			return
		}
		form := url.Values{}
		form.Set("payment_intent", inv.ProviderRef)
		var out struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := stripeFormPost(r.Context(), cfg, "/v1/refunds", form, &out); err != nil {
			s.log.Error("stripe refund failed", "invoice", inv.ID, "err", err)
			writeError(w, http.StatusBadGateway, "failed to refund via payment provider")
			return
		}
	}
	if err := s.db.MarkInvoiceRefunded(r.Context(), inv.ID); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "invoice is not paid")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to mark invoice refunded")
		return
	}
	_ = s.db.MarkBillingOrderRefunded(r.Context(), inv.OrderID)
	if s.opts.Notifications != nil {
		s.opts.Notifications.Publish("u"+strconv.FormatInt(inv.UserID, 10), notify.Notification{
			Kind:  "billing",
			Title: "退款成功",
			Body:  fmt.Sprintf("发票 %s 已退款", inv.Number),
			Link:  "usage",
		})
	}
	updated, _ := s.db.InvoiceByID(r.Context(), inv.ID)
	s.audit(r, principalFrom(r), "billing.invoice.refund", "invoice:"+inv.Number, "")
	writeJSON(w, http.StatusOK, map[string]any{"invoice": updated})
}
