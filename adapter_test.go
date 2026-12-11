package stripentitlements_test

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"testing"

	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	adapter "github.com/whilesmartgo/entitlements-stripe"
)

func TestOpenCheckoutCannotGrantCredits(t *testing.T) {
	raw, err := os.ReadFile("testdata/open-checkout.json")
	if err != nil {
		t.Fatal(err)
	}
	event := stripe.Event{ID: "evt_test_webhook", Object: "event", APIVersion: stripe.APIVersion, Type: stripe.EventTypeCheckoutSessionCompleted, Data: &stripe.EventData{Raw: raw}}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	secret := rand.Text()
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret})
	a := adapter.Adapter{WebhookSecret: secret}
	grant, err := a.Payment(payload, signed.Header)
	if err != nil || grant != nil {
		t.Fatalf("unpaid checkout: %v, %v", grant, err)
	}
	if _, err = a.Payment(payload, ""); err == nil {
		t.Fatal("accepted unsigned notification")
	}
}
