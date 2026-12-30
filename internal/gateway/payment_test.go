package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func stripeTestSignature(secret string, payload []byte, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", ts)
	mac.Write(payload)
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

func TestStripeCheckoutWebhookInvoiceRefund(t *testing.T) {
	var lastForm string
	var refunded bool
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			lastForm = string(body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cs_test_1","url":"https://checkout.stripe.test/cs_test_1"}`))
		case "/v1/refunds":
			refunded = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"re_test_1","status":"succeeded"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripe.Close()

	const webhookSecret = "whsec_test_secret"
	en := newGrokEnv(t, func(opts *HTTPServerOptions) {
		opts.Plans = []config.PlanConfig{
			{ID: "free", Name: "Free", MonthlyTokens: 1000},
			{ID: "pro", Name: "Pro", PriceCents: 2500, MonthlyTokens: 50000},
		}
		opts.Payment = config.PaymentConfig{
			Provider:      "stripe",
			SecretKey:     "sk_test_123",
			WebhookSecret: webhookSecret,
			Currency:      "usd",
			APIBase:       stripe.URL,
		}
	})
	admin := en.admin(t)

	// Create a paid-plan order.
	rec := doRequest(t, en.srv, http.MethodPost, "/api/billing/orders", `{"plan":"pro"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create order = %d %s", rec.Code, rec.Body.String())
	}
	var orderResp struct {
		Order struct {
			ID          int64  `json:"id"`
			Status      string `json:"status"`
			AmountCents int64  `json:"amount_cents"`
		} `json:"order"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &orderResp); err != nil || orderResp.Order.ID == 0 {
		t.Fatalf("decode order: %v %s", err, rec.Body.String())
	}
	if orderResp.Order.AmountCents != 2500 {
		t.Fatalf("order amount = %d", orderResp.Order.AmountCents)
	}
	orderID := orderResp.Order.ID

	// Start checkout: provider receives the right amount & metadata.
	rec = doRequest(t, en.srv, http.MethodPost, fmt.Sprintf("/api/billing/orders/%d/pay", orderID), "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://checkout.stripe.test/cs_test_1") {
		t.Fatalf("pay = %d %s", rec.Code, rec.Body.String())
	}
	for _, want := range []string{"unit_amount%5D=2500", fmt.Sprintf("metadata%%5Border_id%%5D=%d", orderID), "metadata%5Buser_id%5D="} {
		if !strings.Contains(lastForm, want) {
			t.Errorf("stripe form missing %q: %s", want, lastForm)
		}
	}

	payload := []byte(fmt.Sprintf(`{"id":"evt_1","type":"checkout.session.completed","data":{"object":{"id":"cs_test_1","client_reference_id":"%d","payment_intent":"pi_test_1","amount_total":2500,"currency":"usd","payment_status":"paid","metadata":{"order_id":"%d"}}}}`, orderID, orderID))

	// Invalid signature is rejected.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/billing/payment/webhook", string(payload), map[string]string{"Stripe-Signature": "t=1,v1=deadbeef"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad signature = %d %s", rec.Code, rec.Body.String())
	}

	// Valid signature settles the order.
	now := time.Now().Unix()
	sig := stripeTestSignature(webhookSecret, payload, now)
	rec = doRequest(t, en.srv, http.MethodPost, "/api/billing/payment/webhook", string(payload), map[string]string{"Stripe-Signature": sig})
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, fmt.Sprintf("/api/billing/orders/%d", orderID), "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"paid"`) {
		t.Fatalf("order after webhook = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/billing/subscription", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"plan":"pro"`) {
		t.Fatalf("subscription after webhook = %d %s", rec.Code, rec.Body.String())
	}

	// Duplicate webhook is idempotent and does not duplicate the invoice.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/billing/payment/webhook", string(payload), map[string]string{"Stripe-Signature": stripeTestSignature(webhookSecret, payload, now)})
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate webhook = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/billing/invoices", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("invoices = %d %s", rec.Code, rec.Body.String())
	}
	var invResp struct {
		Invoices []struct {
			ID          int64  `json:"id"`
			Number      string `json:"number"`
			Status      string `json:"status"`
			ProviderRef string `json:"provider_ref"`
		} `json:"invoices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &invResp); err != nil {
		t.Fatalf("decode invoices: %v", err)
	}
	if len(invResp.Invoices) != 1 || invResp.Invoices[0].Status != "paid" || !strings.HasPrefix(invResp.Invoices[0].Number, "INV-") {
		t.Fatalf("invoices = %+v (%s)", invResp.Invoices, rec.Body.String())
	}
	invoiceID := invResp.Invoices[0].ID

	// Refund calls the provider and marks invoice + order refunded.
	rec = doRequest(t, en.srv, http.MethodPost, fmt.Sprintf("/api/billing/invoices/%d/refund", invoiceID), "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"refunded"`) {
		t.Fatalf("refund = %d %s", rec.Code, rec.Body.String())
	}
	if !refunded {
		t.Error("stripe refund endpoint was not called")
	}
	rec = doRequest(t, en.srv, http.MethodGet, fmt.Sprintf("/api/billing/orders/%d", orderID), "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"refunded"`) {
		t.Fatalf("order after refund = %d %s", rec.Code, rec.Body.String())
	}
}

func TestStripeWebhookAmountMismatch(t *testing.T) {
	const webhookSecret = "whsec_mismatch"
	en := newGrokEnv(t, func(opts *HTTPServerOptions) {
		opts.Plans = []config.PlanConfig{{ID: "pro", Name: "Pro", PriceCents: 2500, MonthlyTokens: 1000}}
		opts.Payment = config.PaymentConfig{Provider: "stripe", SecretKey: "sk", WebhookSecret: webhookSecret}
	})
	admin := en.admin(t)
	rec := doRequest(t, en.srv, http.MethodPost, "/api/billing/orders", `{"plan":"pro"}`, admin)
	var resp struct {
		Order struct {
			ID int64 `json:"id"`
		} `json:"order"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	payload := []byte(fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"payment_status":"paid","amount_total":1,"metadata":{"order_id":"%d"}}}}`, resp.Order.ID))
	rec = doRequest(t, en.srv, http.MethodPost, "/api/billing/payment/webhook", string(payload), map[string]string{"Stripe-Signature": stripeTestSignature(webhookSecret, payload, time.Now().Unix())})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("amount mismatch = %d %s", rec.Code, rec.Body.String())
	}
}
