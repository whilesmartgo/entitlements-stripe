// Package migrations creates the table that links owners to Stripe customers.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All lists the package's migrations in the order they run.
var All = []db.Migration{
	{Name: "2026_12_11_110000_create_entitlement_stripe_customers_table", Run: createCustomers},
}

func createCustomers(ctx context.Context) error {
	return schema.Create(ctx, "entitlement_stripe_customers", func(table *schema.Blueprint) {
		table.String("customer_id").Length(255).Primary()
		table.String("owner_type").Length(64)
		table.String("owner_id").Length(128)
		table.Timestamps()
		table.Unique("owner_type", "owner_id")
	})
}
