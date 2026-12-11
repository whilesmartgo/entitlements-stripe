package stripentitlements

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	stripe "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	"github.com/whilesmartgo/apicontract"
	"github.com/whilesmartgo/entitlements"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

const metadataPrefix = "entitlements"

// ErrOffer is a checkout for an offer the application didn't configure.
var ErrOffer = errors.New("stripentitlements: unknown offer")

// Grant is the credit a paid checkout or invoice gives.
type Grant struct {
	Owner     entitlements.Owner
	Meter     string
	Operation string
	Units     int64
	// Customer is the Stripe customer who paid, when Stripe names one.
	Customer string
}

// Checkout starts a Stripe-hosted purchase of offer for owner and returns
// the page to send the buyer to. key makes retries of the same purchase
// return the same session; derive it from the request, such as an
// Idempotency-Key header. An owner who bought before pays as the same Stripe
// customer.
func (b *Billing) Checkout(ctx context.Context, owner entitlements.Owner, offer, key string) (string, error) {
	item, ok := b.cfg.Offers[offer]
	if !ok {
		return "", ErrOffer
	}
	if owner.Type == "" || owner.ID == "" || key == "" {
		return "", errors.New("stripentitlements: an owner and an idempotency key are required")
	}
	customer, err := b.Customer(ctx, owner)
	if err != nil {
		return "", err
	}
	meta := map[string]string{
		metadataPrefix + "_owner_type": owner.Type,
		metadataPrefix + "_owner_id":   owner.ID,
		metadataPrefix + "_meter":      item.Meter,
		metadataPrefix + "_units":      strconv.FormatInt(item.Units, 10),
	}
	params := &stripe.CheckoutSessionCreateParams{
		SuccessURL:        &b.cfg.ReturnURL,
		CancelURL:         &b.cfg.ReturnURL,
		ClientReferenceID: stripe.String(owner.Type + ":" + owner.ID),
		Metadata:          meta,
		LineItems:         []*stripe.CheckoutSessionCreateLineItemParams{{Price: &item.PriceID, Quantity: stripe.Int64(1)}},
		Mode:              stripe.String(string(stripe.CheckoutSessionModePayment)),
	}
	if item.Recurring {
		params.Mode = stripe.String(string(stripe.CheckoutSessionModeSubscription))
		params.SubscriptionData = &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: meta}
	}
	switch {
	case customer != "":
		params.Customer = &customer
	case !item.Recurring:
		params.CustomerCreation = stripe.String("always")
	}
	digest := sha256.Sum256([]byte(owner.Type + "\x00" + owner.ID + "\x00" + key))
	params.SetIdempotencyKey(hex.EncodeToString(digest[:]))
	session, err := b.client.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return "", err
	}

	return session.URL, nil
}

// Customer returns the Stripe customer that paid for owner before, or "".
func (b *Billing) Customer(ctx context.Context, owner entitlements.Owner) (string, error) {
	customer, err := db.Table("entitlement_stripe_customers").
		Where("owner_type", "=", owner.Type).
		Where("owner_id", "=", owner.ID).
		Value[string](ctx, "customer_id")
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return customer, err
}

// Payment verifies a Stripe notification and returns the credit it grants,
// or nil for notifications that grant nothing: unpaid checkouts,
// subscription checkouts (their invoices grant), invoices that aren't a
// subscription's first or renewal payment, and other event types. The
// package's webhook route calls it; applications with their own route may
// too.
func (b *Billing) Payment(payload []byte, signature string) (*Grant, error) {
	event, err := webhook.ConstructEvent(payload, signature, b.cfg.WebhookSecret)
	if err != nil {
		return nil, err
	}
	if event.Data == nil {
		return nil, nil
	}
	var meta map[string]string
	var operation, customer string
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted, stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded:
		var session stripe.CheckoutSession
		if err := json.Unmarshal(event.Data.Raw, &session); err != nil {
			return nil, err
		}
		if session.Mode != stripe.CheckoutSessionModePayment || session.PaymentStatus != stripe.CheckoutSessionPaymentStatusPaid {
			return nil, nil
		}
		meta, operation = session.Metadata, session.ID
		if session.Customer != nil {
			customer = session.Customer.ID
		}
	case stripe.EventTypeInvoicePaid:
		var invoice stripe.Invoice
		if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
			return nil, err
		}
		renewal := invoice.BillingReason == stripe.InvoiceBillingReasonSubscriptionCreate ||
			invoice.BillingReason == stripe.InvoiceBillingReasonSubscriptionCycle
		if invoice.Status != stripe.InvoiceStatusPaid || invoice.AmountPaid <= 0 || !renewal ||
			invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil {
			return nil, nil
		}
		meta, operation = invoice.Parent.SubscriptionDetails.Metadata, invoice.ID
		if invoice.Customer != nil {
			customer = invoice.Customer.ID
		}
	default:
		return nil, nil
	}
	grant, ok, err := b.grantOf(meta)
	if !ok || err != nil || operation == "" {
		return nil, err
	}
	grant.Operation, grant.Customer = "stripe:"+operation, customer

	return grant, nil
}

func (b *Billing) grantOf(meta map[string]string) (*Grant, bool, error) {
	if owner := meta[metadataPrefix+"_owner_id"]; owner != "" {
		units, err := strconv.ParseInt(meta[metadataPrefix+"_units"], 10, 64)
		grant := &Grant{
			Owner: entitlements.Owner{Type: meta[metadataPrefix+"_owner_type"], ID: owner},
			Meter: meta[metadataPrefix+"_meter"],
			Units: units,
		}
		if err != nil || units <= 0 || grant.Owner.Type == "" || grant.Meter == "" {
			return nil, false, errors.New("stripentitlements: the purchase metadata is incomplete")
		}

		return grant, true, nil
	}
	l := b.cfg.Legacy
	if l == nil || meta[l.Prefix+"_owner"] == "" {
		return nil, false, nil
	}
	units, err := strconv.ParseInt(meta[l.Prefix+"_units"], 10, 64)
	if err != nil || units <= 0 {
		return nil, false, errors.New("stripentitlements: the legacy purchase metadata is incomplete")
	}

	return &Grant{Owner: entitlements.Owner{Type: l.OwnerType, ID: meta[l.Prefix+"_owner"]}, Meter: l.Meter, Units: units}, true, nil
}

const maxPayload = 1 << 20

func (b *Billing) webhook(r *web.Request) *web.Response {
	payload, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxPayload))
	if err != nil {
		return problem(http.StatusRequestEntityTooLarge, apicontract.CodeBodyTooLarge, "")
	}
	grant, err := b.Payment(payload, r.Header.Get("Stripe-Signature"))
	if err != nil {
		return problem(http.StatusBadRequest, "invalid_notification", "The notification could not be verified or read.")
	}
	if grant == nil {
		return web.NoContent()
	}
	err = db.Transaction(r, func(ctx context.Context) error {
		if grant.Customer != "" {
			now := date.Now(ctx)
			_, err := db.Table("entitlement_stripe_customers").InsertOrIgnore(ctx, db.Values{
				"customer_id": grant.Customer, "owner_type": grant.Owner.Type, "owner_id": grant.Owner.ID,
				"created_at": now, "updated_at": now,
			})
			if err != nil {
				return err
			}
		}

		return entitlements.From(ctx).Grant(ctx, grant.Owner, grant.Meter, grant.Operation, grant.Units)
	})
	if err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

func problem(status int, code, detail string) *web.Response {
	return web.JSON(apicontract.NewProblem(status, code, detail)).
		WithStatus(status).
		WithHeader("Content-Type", apicontract.ProblemContentType)
}
