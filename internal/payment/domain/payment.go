// Package domain defines payment transaction models and monetary values in minor units.
package domain

import (
	"errors"
	"time"
)

var (
	ErrInvalidAmount     = errors.New("amount must be greater than zero")
	ErrTransactionClosed = errors.New("cannot mutate captured/voided transaction")
)

type Status string

const (
	StatusPending    Status = "PENDING"
	StatusAuthorized Status = "AUTHORIZED"
	StatusCaptured   Status = "CAPTURED"
	StatusVoided     Status = "VOIDED"
	StatusRefunded   Status = "REFUNDED"
	StatusFailed     Status = "FAILED"
)

type Money struct {
	AmountInCents int64
	Currency      string
}

type Transaction struct {
	ID                 string
	OrderID            string
	UserID             string
	Amount             Money
	PaymentMethod      string
	GatewayProvider    string
	GatewayReferenceID string
	Status             Status
	IdempotencyKey     string
	FailureReason      string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}
