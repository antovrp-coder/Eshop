package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stylehome/eshop/internal/payment/domain"
)

func TestStripeHTTPGatewayAuthorizeCaptureRefund(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := r.BasicAuth()
		if !ok || user != "sk_test_123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			return
		}
		paths = append(paths, r.URL.Path)
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/charges":
			if r.FormValue("source") == "tok_declined" {
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"error":{"message":"card declined"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"ch_test_999"}`))
		case "/v1/charges/ch_test_999/capture":
			_, _ = w.Write([]byte(`{"id":"ch_test_999","captured":true}`))
		case "/v1/refunds":
			_, _ = w.Write([]byte(`{"id":"re_test_999"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gw := NewStripeHTTPGateway(srv.URL, "sk_test_123")
	ctx := context.Background()
	amt := domain.Money{AmountInCents: 2500, Currency: "USD"}

	ref, err := gw.Authorize(ctx, amt, "tok_ok")
	if err != nil {
		t.Fatalf("authorize failed: %v", err)
	}
	if ref != "ch_test_999" {
		t.Fatalf("ref = %q, want ch_test_999", ref)
	}

	if err := gw.Capture(ctx, ref, amt); err != nil {
		t.Fatalf("capture failed: %v", err)
	}
	if err := gw.Refund(ctx, ref, amt); err != nil {
		t.Fatalf("refund failed: %v", err)
	}

	if _, err := gw.Authorize(ctx, amt, "tok_declined"); err == nil || err.Error() != "card declined" {
		t.Fatalf("expected 'card declined' error, got %v", err)
	}
	if len(paths) != 4 {
		t.Fatalf("expected 4 gateway calls, got %d (%v)", len(paths), paths)
	}
}
