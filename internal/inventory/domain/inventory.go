// Package domain defines inventory stock levels and temporary reservations.
package domain

import (
	"errors"
	"time"
)

var (
	ErrInsufficientStock   = errors.New("insufficient stock for requested SKU")
	ErrReservationNotFound = errors.New("reservation ID not found")
	ErrReservationExpired  = errors.New("reservation has expired")
)

type ReservationStatus string

const (
	ReservationHeld      ReservationStatus = "HELD"
	ReservationCommitted ReservationStatus = "COMMITTED"
	ReservationReleased  ReservationStatus = "RELEASED"
	ReservationExpired   ReservationStatus = "EXPIRED"
)

type StockLevel struct {
	SKU            string
	WarehouseID    string
	TotalQuantity  int
	Reserved       int
	AllowBackorder bool
	UpdatedAt      time.Time
}

func (s *StockLevel) Available() int {
	return s.TotalQuantity - s.Reserved
}

type StockReservation struct {
	ID          string
	OrderID     string
	SKU         string
	WarehouseID string
	Quantity    int
	Status      ReservationStatus
	ExpiresAt   time.Time
	CreatedAt   time.Time
}

func (r *StockReservation) IsActive() bool {
	return r.Status == ReservationHeld && time.Now().Before(r.ExpiresAt)
}
