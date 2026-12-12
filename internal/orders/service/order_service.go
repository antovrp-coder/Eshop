// Package service handles order creation, cancellation, and queries against PostgreSQL.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/stylehome/eshop/internal/orders/application"
	"github.com/stylehome/eshop/internal/orders/domain"
)

var (
	ErrOrderNotFound = errors.New("order not found")
)

type Service struct {
	db           *sql.DB
	orchestrator *application.OrderSagaOrchestrator
}

func NewService(db *sql.DB, orchestrator *application.OrderSagaOrchestrator) *Service {
	return &Service{
		db:           db,
		orchestrator: orchestrator,
	}
}

// PlaceOrder runs the checkout saga and persists the resulting order in PostgreSQL.
func (s *Service) PlaceOrder(ctx context.Context, cmd application.PlaceOrderCommand) (*domain.Order, error) {
	return s.orchestrator.Execute(ctx, cmd)
}

// CancelOrder validates ownership and state transition, then updates order_schema.orders.
func (s *Service) CancelOrder(ctx context.Context, orderID string, userID string, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var ownerID, status string
	err = tx.QueryRowContext(ctx, `
		SELECT user_id, status
		FROM order_schema.orders
		WHERE id = $1
		FOR UPDATE
	`, orderID).Scan(&ownerID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOrderNotFound
	}
	if err != nil {
		return err
	}
	if ownerID != userID {
		return errors.New("unauthorized to cancel this order")
	}

	order := &domain.Order{ID: orderID, Status: domain.OrderStatus(status)}
	if err := order.TransitionTo(domain.StatusCancelled); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE order_schema.orders
		SET status = $1, updated_at = NOW()
		WHERE id = $2
	`, order.Status, orderID); err != nil {
		return err
	}

	return tx.Commit()
}

// GetOrderByID returns an order and its line items from PostgreSQL.
func (s *Service) GetOrderByID(ctx context.Context, orderID string) (*domain.Order, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, order_number, user_id, status,
			subtotal_cents, discount_cents, shipping_cents, tax_cents, grand_total_cents,
			currency, shipping_address::text, billing_address::text, payment_method,
			COALESCE(reservation_id::text, ''), COALESCE(transaction_id::text, ''),
			COALESCE(tracking_number, ''), COALESCE(carrier, ''), COALESCE(idempotency_key, ''),
			created_at, updated_at
		FROM order_schema.orders
		WHERE id = $1
	`, orderID)
	if err != nil {
		return nil, fmt.Errorf("query order: %w", err)
	}
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		return nil, ErrOrderNotFound
	}
	order, err := scanOrderRow(rows)
	if err != nil {
		return nil, err
	}
	_ = rows.Close()

	if err := s.loadOrderItems(ctx, order); err != nil {
		return nil, err
	}
	return order, nil
}

// ListOrdersByUser returns a user's orders from PostgreSQL, newest first.
func (s *Service) ListOrdersByUser(ctx context.Context, userID string) ([]*domain.Order, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, order_number, user_id, status,
			subtotal_cents, discount_cents, shipping_cents, tax_cents, grand_total_cents,
			currency, shipping_address::text, billing_address::text, payment_method,
			COALESCE(reservation_id::text, ''), COALESCE(transaction_id::text, ''),
			COALESCE(tracking_number, ''), COALESCE(carrier, ''), COALESCE(idempotency_key, ''),
			created_at, updated_at
		FROM order_schema.orders
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	defer func() { _ = rows.Close() }()

	orders := make([]*domain.Order, 0)
	for rows.Next() {
		ord, err := scanOrderRow(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, ord)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, ord := range orders {
		if err := s.loadOrderItems(ctx, ord); err != nil {
			return nil, err
		}
	}
	return orders, nil
}

func scanOrderRow(rows *sql.Rows) (*domain.Order, error) {
	o := &domain.Order{}
	var status, shipJSON, billJSON string
	if err := rows.Scan(
		&o.ID, &o.OrderNumber, &o.UserID, &status,
		&o.SubtotalCents, &o.DiscountCents, &o.ShippingCents, &o.TaxCents, &o.GrandTotalCents,
		&o.Currency, &shipJSON, &billJSON, &o.PaymentMethod,
		&o.ReservationID, &o.TransactionID,
		&o.TrackingNumber, &o.Carrier, &o.IdempotencyKey,
		&o.CreatedAt, &o.UpdatedAt,
	); err != nil {
		return nil, err
	}
	o.Status = domain.OrderStatus(status)
	_ = json.Unmarshal([]byte(shipJSON), &o.ShippingAddress)
	_ = json.Unmarshal([]byte(billJSON), &o.BillingAddress)
	return o, nil
}

func (s *Service) loadOrderItems(ctx context.Context, o *domain.Order) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, product_id, variant_id, sku, title, COALESCE(variant_title, ''),
		       unit_price_cents, total_price_cents, quantity, COALESCE(image_url, '')
		FROM order_schema.order_items
		WHERE order_id = $1
	`, o.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	o.Items = make([]domain.OrderLineItem, 0)
	for rows.Next() {
		var it domain.OrderLineItem
		if err := rows.Scan(
			&it.ID, &it.ProductID, &it.VariantID, &it.SKU, &it.ProductTitle, &it.VariantTitle,
			&it.UnitPriceCents, &it.TotalPriceCents, &it.Quantity, &it.ImageURL,
		); err != nil {
			return err
		}
		o.Items = append(o.Items, it)
	}
	return rows.Err()
}
