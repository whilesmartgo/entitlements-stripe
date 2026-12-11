package stripentitlements

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

type Offer struct {
	PriceID   string
	Units     int64
	Recurring bool
}
type Grant struct {
	Owner, Operation string
	Units            int64
}
type Adapter struct {
	Client        *stripe.Client
	WebhookSecret string
	ReturnURL     string
	Offers        map[string]Offer
}

var ErrOffer = errors.New("unknown billing offer")

func (a Adapter) Checkout(ctx context.Context, owner, offer, key string) (string, error) {
	item, ok := a.Offers[offer]
	if !ok || item.Units <= 0 || item.PriceID == "" {
		return "", ErrOffer
	}
	if owner == "" || key == "" {
		return "", errors.New("owner and idempotency key required")
	}
	mode := "payment"
	meta := map[string]string{"wrapkit_owner": owner, "wrapkit_units": strconv.FormatInt(item.Units, 10)}
	params := &stripe.CheckoutSessionCreateParams{SuccessURL: &a.ReturnURL, CancelURL: &a.ReturnURL, Metadata: meta, ClientReferenceID: &owner, LineItems: []*stripe.CheckoutSessionCreateLineItemParams{{Price: &item.PriceID, Quantity: stripe.Int64(1)}}}
	if item.Recurring {
		mode = "subscription"
		params.SubscriptionData = &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: meta}
	}
	params.Mode = &mode
	digest := sha256.Sum256([]byte(owner + "\x00" + key))
	params.SetIdempotencyKey(hex.EncodeToString(digest[:]))
	session, err := a.Client.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return "", err
	}
	return session.URL, nil
}
func (a Adapter) Payment(payload []byte, signature string) (*Grant, error) {
	event, err := webhook.ConstructEvent(payload, signature, a.WebhookSecret)
	if err != nil {
		return nil, err
	}
	var meta map[string]string
	var op string
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted, stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded:
		var s stripe.CheckoutSession
		if event.Data == nil {
			return nil, errors.New("missing checkout data")
		}
		if err = json.Unmarshal(event.Data.Raw, &s); err != nil {
			return nil, err
		}
		if s.Mode != stripe.CheckoutSessionModePayment || s.PaymentStatus != stripe.CheckoutSessionPaymentStatusPaid {
			return nil, nil
		}
		meta = s.Metadata
		op = s.ID
	case stripe.EventTypeInvoicePaid:
		var invoice stripe.Invoice
		if event.Data == nil {
			return nil, errors.New("missing invoice data")
		}
		if err = json.Unmarshal(event.Data.Raw, &invoice); err != nil {
			return nil, err
		}
		if invoice.Status != stripe.InvoiceStatusPaid || invoice.AmountPaid <= 0 || (invoice.BillingReason != stripe.InvoiceBillingReasonSubscriptionCreate && invoice.BillingReason != stripe.InvoiceBillingReasonSubscriptionCycle) || invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil {
			return nil, nil
		}
		meta = invoice.Parent.SubscriptionDetails.Metadata
		op = invoice.ID
	default:
		return nil, nil
	}
	if meta["wrapkit_owner"] == "" {
		return nil, nil
	}
	units, err := strconv.ParseInt(meta["wrapkit_units"], 10, 64)
	if err != nil || units <= 0 || op == "" {
		return nil, errors.New("invalid purchase metadata")
	}
	return &Grant{Owner: meta["wrapkit_owner"], Operation: "stripe:" + op, Units: units}, nil
}
