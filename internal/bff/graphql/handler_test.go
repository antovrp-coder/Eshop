package graphql

import "testing"

func TestParsePlaceOrderInputValidation(t *testing.T) {
	if _, _, _, _, _, err := ParsePlaceOrderInput(nil); err == nil {
		t.Fatal("expected error when variables are nil")
	}

	// Missing paymentToken
	_, _, _, _, _, err := ParsePlaceOrderInput(map[string]any{
		"input": map[string]any{
			"shippingAddress": map[string]any{
				"fullName":    "Alex Rivera",
				"streetLine1": "100 Main St",
				"city":        "Austin",
				"postalCode":  "78701",
				"countryCode": "US",
			},
		},
	})
	if err == nil {
		t.Fatal("expected error when paymentToken is missing")
	}

	// Valid payload without separate billingAddress falls back to shippingAddress
	ship, bill, method, token, idemp, err := ParsePlaceOrderInput(map[string]any{
		"input": map[string]any{
			"shippingAddress": map[string]any{
				"fullName":      "Alex Rivera",
				"streetLine1":   "100 Main St",
				"city":          "Austin",
				"stateProvince": "TX",
				"postalCode":    "78701",
				"countryCode":   "US",
				"phoneNumber":   "+1 512 555 0100",
			},
			"paymentMethod":  "CREDIT_CARD",
			"paymentToken":   "tok_live_abc",
			"idempotencyKey": "key-123",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ship.FullName != "Alex Rivera" || bill.StreetLine1 != "100 Main St" {
		t.Fatalf("unexpected addresses: ship=%+v bill=%+v", ship, bill)
	}
	if method != "CREDIT_CARD" || token != "tok_live_abc" || idemp != "key-123" {
		t.Fatalf("unexpected payment fields: method=%q token=%q idemp=%q", method, token, idemp)
	}
}
