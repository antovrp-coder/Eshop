// Package service handles idempotent payment authorization and capture backed by PostgreSQL and Redis.
package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// SimulatedGateway is a deterministic test gateway adapter for tokenized authorizations.
type SimulatedGateway struct{}

func (g *SimulatedGateway) Authorize(ctx context.Context, amount domain.Money, token string) (string, error) {
	if token == "" {
		return "", errors.New("payment token is required")
	}
	if token == "tok_fail" {
		return "", errors.New("insufficient funds or card declined")
	}
	bytes := make([]byte, 10)
	_, _ = rand.Read(bytes)
	return "ch_gw_" + hex.EncodeToString(bytes), nil
}

func (g *SimulatedGateway) Capture(ctx context.Context, gatewayRef string, amount domain.Money) error {
	return nil
}

func (g *SimulatedGateway) Refund(ctx context.Context, gatewayRef string, amount domain.Money) error {
	return nil
}

type Service struct {
	db          *sql.DB
	idempotency *idempotency.Manager
	gateway     GatewayAdapter
}

func NewService(db *sql.DB, idempotencyMgr *idempotency.Manager, gateway GatewayAdapter) *Service {
	if gateway == nil {
		gateway = &SimulatedGateway{}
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
			// Fallback to PostgreSQL lookup by idempotency key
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
