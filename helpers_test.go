package stripentitlements_test

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/webtest"

	"github.com/whilesmartgo/entitlements"
	stripentitlements "github.com/whilesmartgo/entitlements-stripe"
)

// The JSON in testdata is Stripe's own sample of each object, taken from
// openapi/fixtures3.json in github.com/stripe/openapi at commit
// b24b692a59cb, the API version stripe-go v87.2.0 pins. Tests change field
// values on those samples, never their shape.
func fixture(t testing.TB, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}

	return object
}

type stripeAPI struct {
	mu       sync.Mutex
	requests []url.Values
	keys     []string
	session  map[string]any
}

func (s *stripeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	s.mu.Lock()
	s.requests = append(s.requests, form)
	s.keys = append(s.keys, r.Header.Get("Idempotency-Key"))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.session)
}

type harness struct {
	*laraveltest.Client
	secret string
	api    *stripeAPI
}

var org = entitlements.Owner{Type: "organization", ID: "o1"}

func newApp(t *testing.T, configure ...func(cfg *stripentitlements.Config)) *harness {
	t.Helper()
	session := fixture(t, "checkout-session")
	session["url"] = "https://checkout.stripe.com/c/pay/cs_test_sample"
	api := &stripeAPI{session: session}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{URL: stripe.String(server.URL)})
	secret := "whsec_" + rand.Text()

	configure = append([]func(cfg *stripentitlements.Config){func(cfg *stripentitlements.Config) {
		cfg.WebhookSecret = secret
		cfg.ReturnURL = "https://app.test/billing"
		cfg.Client = stripe.NewClient("sk_test_sample", stripe.WithBackends(backends))
		cfg.Offers = map[string]stripentitlements.Offer{
			"pack":    {PriceID: "price_pack", Meter: "deliveries", Units: 100},
			"monthly": {PriceID: "price_monthly", Meter: "deliveries", Units: 500, Recurring: true},
		}
	}}, configure...)
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		url = "sqlite::memory:"
	}
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
		Packages: []laravel.Package{entitlements.New(), stripentitlements.New(configure...)},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": url}), laraveltest.RefreshDatabase)

	return &harness{Client: client, secret: secret, api: api}
}

// notify posts object to the webhook as a signed Stripe event of type.
func (h *harness) notify(t *testing.T, eventType string, object map[string]any) *webtest.Response {
	t.Helper()
	event := fixture(t, "event")
	event["type"] = eventType
	event["api_version"] = stripe.APIVersion
	event["data"] = map[string]any{"object": object}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: h.secret, Timestamp: time.Now()})

	return h.WithHeader("Stripe-Signature", signed.Header).PostBody("/stripe/webhook", "application/json", payload)
}

func paidCheckout(t *testing.T, meta map[string]any) map[string]any {
	session := fixture(t, "checkout-session")
	session["status"] = "complete"
	session["payment_status"] = "paid"
	session["metadata"] = meta
	session["customer"] = "cus_buyer"

	return session
}

func paidInvoice(t *testing.T, reason string, meta map[string]any) map[string]any {
	invoice := fixture(t, "invoice")
	invoice["status"] = "paid"
	invoice["amount_paid"] = 2000
	invoice["billing_reason"] = reason
	invoice["customer"] = "cus_subscriber"
	invoice["parent"] = map[string]any{
		"type":                 "subscription_details",
		"quote_details":        nil,
		"subscription_details": map[string]any{"metadata": meta, "subscription": "sub_1"},
	}

	return invoice
}

func purchase(units string) map[string]any {
	return map[string]any{
		"entitlements_owner_type": "organization",
		"entitlements_owner_id":   "o1",
		"entitlements_meter":      "deliveries",
		"entitlements_units":      units,
	}
}
