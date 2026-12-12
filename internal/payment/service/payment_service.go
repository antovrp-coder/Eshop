// Package service handles idempotent payment authorization and capture backed by PostgreSQL, Redis, and Stripe HTTP API.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/stylehome/eshop/internal/payment/domain"
	"github.com/stylehome/eshop/internal/pkg/events"
	"github.com/stylehome/eshop/internal/pkg/idempotency"
	"github.com/stylehome/eshop/internal/pkg/outbox"
)

type GatewayAdapter interface {
	Authorize(ctx context.Context, amount domain.Money, token string) (gatewayRef string, err error)
	Capture(ctx context.Context, gatewayRef string, amount domain.Money) error
	Refund(ctx context.Context, gatewayRef string, amount domain.Money) error
}

// StripeHTTPGateway calls the Stripe Charges/Refunds REST API over HTTPS.
type StripeHTTPGateway struct {
	baseURL    string
	secretKey  string
	httpClient *http.Client
}

func NewStripeHTTPGateway(baseURL, secretKey string) *StripeHTTPGateway {
	if baseURL == "" {
		baseURL = os.Getenv("STRIPE_API_URL")
	}
	if baseURL == "" {
		baseURL = "https://api.stripe.com"
	}
	if secretKey == "" {
		secretKey = os.Getenv("STRIPE_SECRET_KEY")
	}
	return &StripeHTTPGateway{
		baseURL:    strings.TrimRight(baseURL, "/"),
		secretKey:  secretKey,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func (g *StripeHTTPGateway) Authorize(ctx context.Context, amount domain.Money, token string) (string, error) {
	if token == "" {
		return "", errors.New("payment token is required")
	}
	if g.secretKey == "" {
		return "", errors.New("STRIPE_SECRET_KEY is not configured")
	}

	form := url.Values{}
	form.Set("amount", strconv.FormatInt(amount.AmountInCents, 10))
	form.Set("currency", strings.ToLower(amount.Currency))
	form.Set("source", token)
	form.Set("capture", "false")

	body, err := g.postForm(ctx, "/v1/charges", form)
	if err != nil {
		return "", err
	}

	var parsed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.ID == "" {
		return "", errors.New("invalid charge response from payment gateway")
	}
	return parsed.ID, nil
}

func (g *StripeHTTPGateway) Capture(ctx context.Context, gatewayRef string, amount domain.Money) error {
	if g.secretKey == "" {
		return errors.New("STRIPE_SECRET_KEY is not configured")
	}
	form := url.Values{}
	form.Set("amount", strconv.FormatInt(amount.AmountInCents, 10))
	_, err := g.postForm(ctx, "/v1/charges/"+url.PathEscape(gatewayRef)+"/capture", form)
	return err
}

func (g *StripeHTTPGateway) Refund(ctx context.Context, gatewayRef string, amount domain.Money) error {
	if g.secretKey == "" {
		return errors.New("STRIPE_SECRET_KEY is not configured")
	}
	form := url.Values{}
	form.Set("charge", gatewayRef)
	form.Set("amount", strconv.FormatInt(amount.AmountInCents, 10))
	_, err := g.postForm(ctx, "/v1/refunds", form)
	return err
}

func (g *StripeHTTPGateway) postForm(ctx context.Context, path string, form url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(g.secretKey, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("payment gateway request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		var apiErr struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error.Message != "" {
			return nil, errors.New(apiErr.Error.Message)
		}
		return nil, fmt.Errorf("payment gateway returned HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

type Service struct {
	db          *sql.DB
	idempotency *idempotency.Manager
	gateway     GatewayAdapter
}

func NewService(db *sql.DB, idempotencyMgr *idempotency.Manager, gateway GatewayAdapter) *Service {
	if gateway == nil {
		gateway = NewStripeHTTPGateway("", "")
	}
	return &Service{
		db:          db,
		idempotency: idempotencyMgr,
		gateway:     gateway,
	}
}

type AuthRequest struct {
	OrderID        string
	UserID         string
	Amount         domain.Money
	PaymentMethod  string
	PaymentToken   string
	IdempotencyKey string
}

type AuthResponse struct {
	Success       bool          `json:"success"`
	TransactionID string        `json:"transaction_id"`
	Status        domain.Status `json:"status"`
	FailureReason string        `json:"failure_reason,omitempty"`
}

// Authorize processes funds hold with Redis idempotency protection and persists to payment_schema.transactions.
func (s *Service) Authorize(ctx context.Context, req AuthRequest) (*AuthResponse, error) {
	if req.Amount.AmountInCents <= 0 {
		return nil, domain.ErrInvalidAmount
	}

	if req.IdempotencyKey != "" {
		cached, err := s.idempotency.LockOrGet(ctx, req.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		if cached != nil {
			var replay AuthResponse
			if err := json.Unmarshal(cached.Response, &replay); err == nil && replay.TransactionID != "" {
				return &replay, nil
			}
			var txID, status, failMsg string
			err := s.db.QueryRowContext(ctx, `
				SELECT id, status, COALESCE(failure_message, '')
				FROM payment_schema.transactions
				WHERE idempotency_key = $1
			`, req.IdempotencyKey).Scan(&txID, &status, &failMsg)
			if err == nil {
				return &AuthResponse{
					Success:       domain.Status(status) == domain.StatusAuthorized || domain.Status(status) == domain.StatusCaptured,
					TransactionID: txID,
					Status:        domain.Status(status),
					FailureReason: failMsg,
				}, nil
			}
		}
	}

	gatewayRef, gwErr := s.gateway.Authorize(ctx, req.Amount, req.PaymentToken)
	txID := uuid.NewString()
	idempKey := req.IdempotencyKey
	if idempKey == "" {
		idempKey = "idemp_" + txID
	}

	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		if req.IdempotencyKey != "" {
			_ = s.idempotency.Fail(ctx, req.IdempotencyKey)
		}
		return nil, fmt.Errorf("begin payment tx: %w", err)
	}
	defer func() { _ = sqlTx.Rollback() }()

	status := domain.StatusAuthorized
	failureReason := ""
	eventType := events.TypePaymentCaptured
	if gwErr != nil {
		status = domain.StatusFailed
		failureReason = gwErr.Error()
		eventType = events.TypePaymentFailed
	}

	_, err = sqlTx.ExecContext(ctx, `
		INSERT INTO payment_schema.transactions (
			id, order_id, user_id, amount_cents, currency, payment_method,
			gateway_provider, gateway_transaction_id, status, idempotency_key, failure_message
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`,
		txID, req.OrderID, req.UserID, req.Amount.AmountInCents, req.Amount.Currency,
		req.PaymentMethod, "STRIPE", gatewayRef, status, idempKey, failureReason,
	)
	if err != nil {
		if req.IdempotencyKey != "" {
			_ = s.idempotency.Fail(ctx, req.IdempotencyKey)
		}
		return nil, fmt.Errorf("insert payment transaction: %w", err)
	}

	evtPayload, _ := json.Marshal(events.PaymentCapturedEvent{
		BaseEvent: events.BaseEvent{
			EventID:       uuid.NewString(),
			EventType:     eventType,
			AggregateID:   txID,
			AggregateType: "PAYMENT",
			Timestamp:     time.Now().UTC(),
			Version:       1,
		},
		TransactionID:    txID,
		OrderID:          req.OrderID,
		AmountCents:      req.Amount.AmountInCents,
		Currency:         req.Amount.Currency,
		PaymentMethod:    req.PaymentMethod,
		GatewayReference: gatewayRef,
	})
	if err := outbox.StageTx(ctx, sqlTx, "payment_schema.outbox_events", outbox.OutboxRecord{
		AggregateType: "PAYMENT",
		AggregateID:   txID,
		EventType:     eventType,
		Payload:       evtPayload,
	}); err != nil {
		if req.IdempotencyKey != "" {
			_ = s.idempotency.Fail(ctx, req.IdempotencyKey)
		}
		return nil, fmt.Errorf("stage payment outbox event: %w", err)
	}

	if err := sqlTx.Commit(); err != nil {
		if req.IdempotencyKey != "" {
			_ = s.idempotency.Fail(ctx, req.IdempotencyKey)
		}
		return nil, fmt.Errorf("commit payment tx: %w", err)
	}

	resp := &AuthResponse{
		Success:       gwErr == nil,
		TransactionID: txID,
		Status:        status,
		FailureReason: failureReason,
	}

	if req.IdempotencyKey != "" {
		if gwErr != nil {
			_ = s.idempotency.Fail(ctx, req.IdempotencyKey)
		} else {
			encoded, _ := json.Marshal(resp)
			_ = s.idempotency.Complete(ctx, req.IdempotencyKey, encoded)
		}
	}

	return resp, nil
}

// Capture settles an authorized transaction in payment_schema.transactions.
func (s *Service) Capture(ctx context.Context, txID string) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = sqlTx.Rollback() }()

	var status, gatewayRef, currency string
	var amountCents int64
	err = sqlTx.QueryRowContext(ctx, `
		SELECT status, COALESCE(gateway_transaction_id, ''), amount_cents, currency
		FROM payment_schema.transactions
		WHERE id = $1
		FOR UPDATE
	`, txID).Scan(&status, &gatewayRef, &amountCents, &currency)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("transaction %s not found", txID)
	}
	if err != nil {
		return err
	}

	if domain.Status(status) != domain.StatusAuthorized {
		return domain.ErrTransactionClosed
	}

	if err := s.gateway.Capture(ctx, gatewayRef, domain.Money{AmountInCents: amountCents, Currency: currency}); err != nil {
		return err
	}

	if _, err := sqlTx.ExecContext(ctx, `
		UPDATE payment_schema.transactions
		SET status = $1, updated_at = NOW()
		WHERE id = $2
	`, domain.StatusCaptured, txID); err != nil {
		return err
	}

	return sqlTx.Commit()
}
