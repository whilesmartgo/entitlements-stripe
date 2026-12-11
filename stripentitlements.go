// Package stripentitlements sells entitlement credits through Stripe
// Checkout and grants them into the entitlements ledger when Stripe reports
// a payment.
package stripentitlements

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	stripe "github.com/stripe/stripe-go/v87"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"

	"github.com/whilesmartgo/entitlements-stripe/migrations"
)

// Offer is something the application sells: a Stripe price that grants
// units on a meter, once or on every paid renewal.
type Offer struct {
	PriceID   string
	Meter     string
	Units     int64
	Recurring bool
}

// Legacy reads purchases whose metadata uses an older key prefix, such as
// subscriptions created before the application adopted this package. Their
// metadata holds <Prefix>_owner and <Prefix>_units, so the owner type and
// meter come from here.
type Legacy struct {
	Prefix    string
	OwnerType string
	Meter     string
}

// Config is the package's settings.
type Config struct {
	// SecretKey is the Stripe API key. STRIPE_SECRET sets it.
	SecretKey string
	// WebhookSecret verifies Stripe's notifications. STRIPE_WEBHOOK_SECRET
	// sets it.
	WebhookSecret string
	// ReturnURL is where Checkout sends the buyer back.
	// STRIPE_RETURN_URL sets it.
	ReturnURL string
	// WebhookPath is the bare route Stripe posts notifications to.
	// STRIPE_WEBHOOK_PATH sets it; the default is /stripe/webhook.
	WebhookPath string
	// Offers are keyed by the code the application's checkout passes.
	Offers map[string]Offer
	// Legacy, when set, also reads purchases made with older metadata keys.
	Legacy *Legacy
	// Client replaces the Stripe client built from SecretKey.
	Client *stripe.Client
}

// Billing is the package. Install it with laravel.Options.Packages after
// entitlements.New().
type Billing struct {
	configure []func(cfg *Config)
	cfg       Config
	client    *stripe.Client
}

// New returns the package. Each configure function changes the settings
// read from the environment.
func New(configure ...func(cfg *Config)) *Billing {
	return &Billing{configure: configure}
}

var prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// Register installs the package in an application.
func (b *Billing) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		SecretKey:     env.String("STRIPE_SECRET", ""),
		WebhookSecret: env.String("STRIPE_WEBHOOK_SECRET", ""),
		ReturnURL:     env.String("STRIPE_RETURN_URL", ""),
		WebhookPath:   env.String("STRIPE_WEBHOOK_PATH", "/stripe/webhook"),
	}
	for _, change := range b.configure {
		change(&cfg)
	}
	if err := check(cfg); err != nil {
		return err
	}
	b.cfg, b.client = cfg, cfg.Client
	if b.client == nil {
		b.client = stripe.NewClient(cfg.SecretKey)
	}
	app.Services(b)
	app.Migrations(migrations.All...)
	app.Bare(func(route *routing.Router, _ *config.Config) {
		route.Post(cfg.WebhookPath, b.webhook).Name("stripentitlements.webhook")
	})

	return nil
}

// From returns the Billing that ctx's application installed.
func From(ctx context.Context) *Billing {
	return laravel.ServicesOf[*Billing](ctx)
}

func check(cfg Config) error {
	var problems []string
	if cfg.WebhookSecret == "" {
		problems = append(problems, "STRIPE_WEBHOOK_SECRET is required")
	}
	if cfg.SecretKey == "" && cfg.Client == nil {
		problems = append(problems, "STRIPE_SECRET is required")
	}
	if cfg.ReturnURL == "" {
		problems = append(problems, "STRIPE_RETURN_URL is required")
	}
	if !strings.HasPrefix(cfg.WebhookPath, "/") {
		problems = append(problems, "STRIPE_WEBHOOK_PATH must start with /")
	}
	for _, code := range slices.Sorted(maps.Keys(cfg.Offers)) {
		offer := cfg.Offers[code]
		if offer.PriceID == "" || offer.Meter == "" || offer.Units <= 0 {
			problems = append(problems, fmt.Sprintf("offer %q needs a price, a meter and positive units", code))
		}
	}
	if l := cfg.Legacy; l != nil && (!prefixPattern.MatchString(l.Prefix) || l.Prefix == metadataPrefix || l.OwnerType == "" || l.Meter == "") {
		problems = append(problems, "the legacy metadata settings need a lowercase prefix other than entitlements, an owner type and a meter")
	}
	if len(problems) > 0 {
		return errors.New("stripentitlements: " + strings.Join(problems, "; "))
	}

	return nil
}
