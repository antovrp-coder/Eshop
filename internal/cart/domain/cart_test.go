package domain

import "testing"

func TestCartRecalculate(t *testing.T) {
	c := &Cart{
		Items: []*CartItem{
			{UnitPriceCents: 4000, Quantity: 2}, // 8000 cents ($80)
		},
	}
	c.Recalculate()

	if c.SubtotalCents != 8000 {
		t.Fatalf("subtotal = %d, want 8000", c.SubtotalCents)
	}
	if c.ShippingCents != 1000 {
		t.Fatalf("shipping = %d, want 1000 for subtotal <= $100", c.ShippingCents)
	}
	if c.TaxCents != 640 {
		t.Fatalf("tax = %d, want 640", c.TaxCents)
	}
	if c.GrandTotalCents != 9640 {
		t.Fatalf("grand total = %d, want 9640", c.GrandTotalCents)
	}

	// Percentage coupon and free shipping over $100
	c.Items = append(c.Items, &CartItem{UnitPriceCents: 12000, Quantity: 1}) // subtotal = 20000
	c.Coupon = &AppliedCoupon{Code: "WELCOME10", DiscountType: "PERCENTAGE", DiscountValue: 10}
	c.Recalculate()

	if c.DiscountCents != 2000 {
		t.Fatalf("discount = %d, want 2000", c.DiscountCents)
	}
	if c.ShippingCents != 0 {
		t.Fatalf("shipping = %d, want 0 for taxable > $100", c.ShippingCents)
	}
	if c.TaxCents != 1440 {
		t.Fatalf("tax = %d, want 1440", c.TaxCents)
	}
	if c.GrandTotalCents != 19440 {
		t.Fatalf("grand total = %d, want 19440", c.GrandTotalCents)
	}
}
