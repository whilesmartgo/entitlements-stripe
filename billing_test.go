package stripentitlements_test

import (
	"errors"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	laravel "go.laravel.com"

	"github.com/whilesmartgo/entitlements"
	stripentitlements "github.com/whilesmartgo/entitlements-stripe"
)

func balance(t *testing.T, h *harness) int64 {
	t.Helper()
	units, err := entitlements.From(h.Context()).Balance(h.Context(), org, "deliveries")
	if err != nil {
		t.Fatal(err)
	}

	return units
}

func TestAPaidCheckoutGrantsOnceAndRemembersTheCustomer(t *testing.T) {
	h := newApp(t)
	session := paidCheckout(t, purchase("100"))

	h.notify(t, "checkout.session.completed", session).AssertNoContent()
	h.notify(t, "checkout.session.completed", session).AssertNoContent()

	if got := balance(t, h); got != 100 {
		t.Fatalf("balance %d, want 100", got)
	}
	customer, err := stripentitlements.From(h.Context()).Customer(h.Context(), org)
	if err != nil || customer != "cus_buyer" {
		t.Fatalf("customer %q, %v", customer, err)
	}
}

func TestPaidRenewalsGrantEachInvoice(t *testing.T) {
	h := newApp(t)
	first := paidInvoice(t, "subscription_create", purchase("500"))
	renewal := paidInvoice(t, "subscription_cycle", purchase("500"))
	renewal["id"] = "in_renewal"

	h.notify(t, "invoice.paid", first).AssertNoContent()
	h.notify(t, "invoice.paid", renewal).AssertNoContent()
	h.notify(t, "invoice.paid", renewal).AssertNoContent()

	if got := balance(t, h); got != 1000 {
		t.Fatalf("balance %d, want 1000", got)
	}
}

func TestNotificationsThatPayNothingGrantNothing(t *testing.T) {
	h := newApp(t)
	unpaid := fixture(t, "checkout-session")
	unpaid["metadata"] = purchase("100")
	subscriptionCheckout := paidCheckout(t, purchase("100"))
	subscriptionCheckout["mode"] = "subscription"
	manualInvoice := paidInvoice(t, "manual", purchase("500"))
	free := paidInvoice(t, "subscription_cycle", purchase("500"))
	free["amount_paid"] = 0
	foreign := paidCheckout(t, map[string]any{"order": "42"})

	for name, notice := range map[string]struct {
		typ    string
		object map[string]any
	}{
		"unpaid checkout":       {"checkout.session.completed", unpaid},
		"subscription checkout": {"checkout.session.completed", subscriptionCheckout},
		"manual invoice":        {"invoice.paid", manualInvoice},
		"free renewal":          {"invoice.paid", free},
		"other sale":            {"checkout.session.completed", foreign},
		"other event":           {"customer.created", fixture(t, "checkout-session")},
	} {
		t.Run(name, func(t *testing.T) {
			h.notify(t, notice.typ, notice.object).AssertNoContent()
		})
	}
	if got := balance(t, h); got != 0 {
		t.Fatalf("balance %d, want 0", got)
	}
}

func TestUnsignedOrForgedNotificationsAreRefused(t *testing.T) {
	h := newApp(t)
	payload := []byte(`{"id":"evt_1","object":"event","type":"checkout.session.completed"}`)

	h.PostBody("/stripe/webhook", "application/json", payload).AssertStatus(400).
		AssertJSONPath("code", "invalid_notification")
	h.WithHeader("Stripe-Signature", "t=1,v1=deadbeef").PostBody("/stripe/webhook", "application/json", payload).
		AssertStatus(400)
	if got := balance(t, h); got != 0 {
		t.Fatalf("balance %d, want 0", got)
	}
}

func TestLegacyMetadataStillGrants(t *testing.T) {
	h := newApp(t, func(cfg *stripentitlements.Config) {
		cfg.Legacy = &stripentitlements.Legacy{Prefix: "wrapkit", OwnerType: "organization", Meter: "deliveries"}
	})

	h.notify(t, "invoice.paid", paidInvoice(t, "subscription_cycle", map[string]any{"wrapkit_owner": "o1", "wrapkit_units": "25"})).
		AssertNoContent()

	if got := balance(t, h); got != 25 {
		t.Fatalf("balance %d, want 25", got)
	}
}

func TestCheckoutSendsTheOwnerAndReusesTheirCustomer(t *testing.T) {
	h := newApp(t)
	ctx := h.Context()
	billing := stripentitlements.From(ctx)

	link, err := billing.Checkout(ctx, org, "pack", "attempt-1")
	if err != nil || link != "https://checkout.stripe.com/c/pay/cs_test_sample" {
		t.Fatalf("checkout %q, %v", link, err)
	}
	first := h.api.requests[0]
	for field, want := range map[string]string{
		"mode":                              "payment",
		"customer_creation":                 "always",
		"line_items[0][price]":              "price_pack",
		"metadata[entitlements_owner_type]": "organization",
		"metadata[entitlements_owner_id]":   "o1",
		"metadata[entitlements_meter]":      "deliveries",
		"metadata[entitlements_units]":      "100",
		"success_url":                       "https://app.test/billing",
	} {
		if got := first.Get(field); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}

	h.notify(t, "checkout.session.completed", paidCheckout(t, purchase("100"))).AssertNoContent()
	if _, err := billing.Checkout(ctx, org, "monthly", "attempt-2"); err != nil {
		t.Fatal(err)
	}
	second := h.api.requests[1]
	if second.Get("customer") != "cus_buyer" || second.Get("mode") != "subscription" ||
		second.Get("subscription_data[metadata][entitlements_units]") != "500" {
		t.Fatalf("renewing checkout sent %v", second)
	}
	if h.api.keys[0] == "" || h.api.keys[0] == h.api.keys[1] {
		t.Fatalf("idempotency keys %q", h.api.keys)
	}

	if _, err := billing.Checkout(ctx, org, "gold", "attempt-3"); !errors.Is(err, stripentitlements.ErrOffer) {
		t.Fatalf("unknown offer: %v", err)
	}
}

func TestMissingSettingsStopTheApplication(t *testing.T) {
	_, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(nil),
		Packages: []laravel.Package{entitlements.New(), stripentitlements.New()},
	})
	if err == nil || !strings.Contains(err.Error(), "STRIPE_WEBHOOK_SECRET is required") {
		t.Fatalf("got %v", err)
	}
}
