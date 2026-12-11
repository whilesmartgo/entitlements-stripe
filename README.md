# Stripe entitlements

Checkout creates a Stripe-hosted purchase for a configured offer. A one-time payment grants credit once per paid Checkout Session. A subscription grants credit once per paid initial or renewal invoice. The host persists grants using their operation IDs.

Payment verifies the raw webhook body and Stripe-Signature header before returning a grant. Configure the webhook endpoint with the API version of the installed Stripe SDK.
