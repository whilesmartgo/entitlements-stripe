# Stripe entitlements

Sells [entitlement](https://github.com/whilesmartgo/entitlements) credits through Stripe Checkout in a [Laravel for Go](https://laravel.com/go/docs) application, and grants them into the ledger when Stripe reports a payment.

## Install

```shell
go get github.com/whilesmartgo/entitlements-stripe
```

List it after the ledger in `bootstrap/app.go`:

```go
Packages: []laravel.Package{
	entitlements.New(),
	stripentitlements.New(func(cfg *stripentitlements.Config) {
		cfg.Offers = map[string]stripentitlements.Offer{
			"pack":    {PriceID: "price_...", Meter: "deliveries", Units: 100},
			"monthly": {PriceID: "price_...", Meter: "deliveries", Units: 500, Recurring: true},
		}
	}),
},
```

| Variable | Meaning |
| --- | --- |
| `STRIPE_SECRET` | The Stripe API key |
| `STRIPE_WEBHOOK_SECRET` | The signing secret of the webhook endpoint |
| `STRIPE_RETURN_URL` | Where Checkout sends the buyer back |
| `STRIPE_WEBHOOK_PATH` | The webhook route, `/stripe/webhook` by default |

The application refuses to start without the first three or with an incomplete offer.

## Selling

```go
link, err := stripentitlements.From(r).Checkout(r, owner, "pack", idempotencyKey)
```

`Checkout` returns the Stripe page to send the buyer to. The key makes a retried request return the same session. An owner who paid before checks out as the same Stripe customer, and `Customer(ctx, owner)` returns that customer for the billing portal.

## Granting

Point a Stripe webhook endpoint at `STRIPE_WEBHOOK_PATH` with the API version of the installed `stripe-go`, and send it `checkout.session.completed`, `checkout.session.async_payment_succeeded` and `invoice.paid`. The route verifies the signature and then:

- grants a one-time offer once per paid Checkout Session;
- grants a recurring offer once per paid first or renewal invoice;
- remembers the paying customer for the owner;
- ignores unpaid sessions, other invoices and other events.

Replayed notifications grant nothing more, because each grant's operation is the Checkout Session or invoice ID.

Applications that handle the webhook themselves can call `Payment(payload, signature)`, which returns the grant without writing it.

### Purchases made with older metadata

Checkout writes `entitlements_owner_type`, `entitlements_owner_id`, `entitlements_meter` and `entitlements_units` to the session and subscription. To keep granting renewals of subscriptions that carry an older `<prefix>_owner` and `<prefix>_units`, set `Config.Legacy` with that prefix, the owner type and the meter.

## Tests

`go test ./...` runs on SQLite in memory against Stripe's own sample objects. `make test` runs the suite on SQLite, PostgreSQL 17 and MySQL 8.4 in Docker.
