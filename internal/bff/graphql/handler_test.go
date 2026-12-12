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

func TestParseOperation(t *testing.T) {
	op, err := ParseOperation(`
		# fetch search results
		query SearchProducts($input: SearchProductsInput!) {
			results: searchProducts(input: $input) {
				products
				total_count
			}
		}
	`)
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if op.Type != "query" || op.Name != "SearchProducts" {
		t.Fatalf("got type=%q name=%q, want query/SearchProducts", op.Type, op.Name)
	}
	if len(op.Fields) != 1 || op.Fields[0] != "searchProducts" {
		t.Fatalf("got fields=%v, want [searchProducts]", op.Fields)
	}

	mut, err := ParseOperation(`mutation PlaceOrder($input: PlaceOrderInput!) { placeOrder(input: $input) }`)
	if err != nil {
		t.Fatalf("unexpected mutation parse error: %v", err)
	}
	if mut.Type != "mutation" || len(mut.Fields) != 1 || mut.Fields[0] != "placeOrder" {
		t.Fatalf("unexpected mutation parsed: %+v", mut)
	}

	// Comments mentioning another operation must not confuse field dispatch
	q2, err := ParseOperation(`{ # placeOrder
		categories { slug name }
	}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(q2.Fields) != 1 || q2.Fields[0] != "categories" {
		t.Fatalf("got fields=%v, want [categories]", q2.Fields)
	}

	if _, err := ParseOperation(`query Broken { categories `); err == nil {
		t.Fatal("expected syntax error for unterminated selection set")
	}
}
