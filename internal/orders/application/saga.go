// Package application coordinates multi-step checkout across inventory, payment, PostgreSQL orders, and outbox.
package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	inventoryService "github.com/stylehome/eshop/internal/inventory/service"
	ordersDomain "github.com/stylehome/eshop/internal/orders/domain"
	paymentDomain "github.com/stylehome/eshop/internal/payment/domain"
	paymentService "github.com/stylehome/eshop/internal/payment/service"
	"github.com/stylehome/eshop/internal/pkg/events"
	"github.com/stylehome/eshop/internal/pkg/outbox"
)

type PlaceOrderCommand struct {
	UserID          string
	IdempotencyKey  string
	Items           []ordersDomain.OrderLineItem
	ShippingAddress ordersDomain.Address
	BillingAddress  ordersDomain.Address
	PaymentMethod   string
	PaymentToken    string
	SubtotalCents   int64
	DiscountCents   int64
	ShippingCents   int64
	TaxCents        int64
	GrandTotalCents int64
}

type OrderSagaOrchestrator struct {
	db           *sql.DB
	inventorySvc *inventoryService.Service
	paymentSvc   *paymentService.Service
}

func NewOrderSagaOrchestrator(
	db *sql.DB,
	inv *inventoryService.Service,
	pay *paymentService.Service,
) *OrderSagaOrchestrator {
	return &OrderSagaOrchestrator{
		db:           db,
		inventorySvc: inv,
		paymentSvc:   pay,
	}
}

// Execute runs inventory reservation, payment authorization, atomic order+outbox persistence, and stock commit.
func (s *OrderSagaOrchestrator) Execute(ctx context.Context, cmd PlaceOrderCommand) (*ordersDomain.Order, error) {
	orderID := uuid.NewString()
	orderNumber := fmt.Sprintf("SH-%d-%s", time.Now().Unix()%100000, orderID[:4])

	// Step 1: Reserve inventory in PostgreSQL
	reserveItems := make([]inventoryService.ReserveItemRequest, 0, len(cmd.Items))
	for _, it := range cmd.Items {
		reserveItems = append(reserveItems, inventoryService.ReserveItemRequest{
			SKU:      it.SKU,
			Quantity: it.Quantity,
		})
	}

	resResult, err := s.inventorySvc.ReserveStock(ctx, orderID, reserveItems, 900)
	if err != nil {
		return nil, fmt.Errorf("inventory reservation error: %w", err)
	}
	if !resResult.Success {
		return nil, fmt.Errorf("inventory out of stock: %s", resResult.Error)
	}

	// Step 2: Authorize payment with Redis idempotency and PostgreSQL ledger
	authResp, err := s.paymentSvc.Authorize(ctx, paymentService.AuthRequest{
		OrderID:        orderID,
		UserID:         cmd.UserID,
		Amount:         paymentDomain.Money{AmountInCents: cmd.GrandTotalCents, Currency: "USD"},
		PaymentMethod:  cmd.PaymentMethod,
		PaymentToken:   cmd.PaymentToken,
		IdempotencyKey: cmd.IdempotencyKey,
	})
	if err != nil || !authResp.Success {
		_ = s.inventorySvc.ReleaseReservation(ctx, resResult.ReservationID)
		if err != nil {
			return nil, fmt.Errorf("payment gateway error: %w", err)
		}
		return nil, fmt.Errorf("payment authorization failed: %s", authResp.FailureReason)
	}

	// Step 3: Atomically persist order, order items, and OrderPlaced outbox event in PostgreSQL
	now := time.Now().UTC()
	order := &ordersDomain.Order{
		ID:              orderID,
		OrderNumber:     orderNumber,
		UserID:          cmd.UserID,
		Status:          ordersDomain.StatusPaymentConfirmed,
		Items:           cmd.Items,
		ShippingAddress: cmd.ShippingAddress,
		BillingAddress:  cmd.BillingAddress,
		SubtotalCents:   cmd.SubtotalCents,
		DiscountCents:   cmd.DiscountCents,
		ShippingCents:   cmd.ShippingCents,
		TaxCents:        cmd.TaxCents,
		GrandTotalCents: cmd.GrandTotalCents,
		Currency:        "USD",
		PaymentMethod:   cmd.PaymentMethod,
		ReservationID:   resResult.ReservationID,
		TransactionID:   authResp.TransactionID,
		IdempotencyKey:  cmd.IdempotencyKey,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := s.persistOrderWithOutbox(ctx, order); err != nil {
		_ = s.inventorySvc.ReleaseReservation(ctx, resResult.ReservationID)
		return nil, fmt.Errorf("persist order: %w", err)
	}

	// Step 4: Commit inventory reservation
	if err := s.inventorySvc.CommitReservation(ctx, resResult.ReservationID); err != nil {
		return nil, fmt.Errorf("commit inventory reservation: %w", err)
	}

	return order, nil
}

func (s *OrderSagaOrchestrator) persistOrderWithOutbox(ctx context.Context, order *ordersDomain.Order) error {
	shippingJSON, err := json.Marshal(order.ShippingAddress)
	if err != nil {
		return err
	}
	billingJSON, err := json.Marshal(order.BillingAddress)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO order_schema.orders (
			id, order_number, user_id, status,
			subtotal_cents, discount_cents, shipping_cents, tax_cents, grand_total_cents,
			currency, shipping_address, billing_address, payment_method,
			reservation_id, transaction_id, idempotency_key, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8, $9,
			$10, $11::jsonb, $12::jsonb, $13,
			$14, $15, $16, $17, $18
		)
	`,
		order.ID, order.OrderNumber, order.UserID, order.Status,
		order.SubtotalCents, order.DiscountCents, order.ShippingCents, order.TaxCents, order.GrandTotalCents,
		order.Currency, string(shippingJSON), string(billingJSON), order.PaymentMethod,
		order.ReservationID, order.TransactionID, order.IdempotencyKey, order.CreatedAt, order.UpdatedAt,
	)
	if err != nil {
		return err
	}

	eventItems := make([]events.OrderItemData, 0, len(order.Items))
	for i := range order.Items {
		if order.Items[i].ID == "" {
			order.Items[i].ID = uuid.NewString()
		}
		it := order.Items[i]
		_, err = tx.ExecContext(ctx, `
			INSERT INTO order_schema.order_items (
				id, order_id, product_id, variant_id, sku, title, variant_title,
				unit_price_cents, total_price_cents, quantity, image_url
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`,
			it.ID, order.ID, it.ProductID, it.VariantID, it.SKU, it.ProductTitle, it.VariantTitle,
			it.UnitPriceCents, it.TotalPriceCents, it.Quantity, it.ImageURL,
		)
		if err != nil {
			return err
		}
		eventItems = append(eventItems, events.OrderItemData{
			SKU:            it.SKU,
			ProductID:      it.ProductID,
			Quantity:       it.Quantity,
			UnitPriceCents: it.UnitPriceCents,
		})
	}

	eventPayload, err := json.Marshal(events.OrderPlacedEvent{
		BaseEvent: events.BaseEvent{
			EventID:       uuid.NewString(),
			EventType:     events.TypeOrderPlaced,
			AggregateID:   order.ID,
			AggregateType: "ORDER",
			Timestamp:     order.CreatedAt,
			Version:       1,
		},
		OrderID:         order.ID,
		OrderNumber:     order.OrderNumber,
		UserID:          order.UserID,
		GrandTotalCents: order.GrandTotalCents,
		Currency:        order.Currency,
		Items:           eventItems,
	})
	if err != nil {
		return err
	}

	if err := outbox.StageTx(ctx, tx, "order_schema.outbox_events", outbox.OutboxRecord{
		AggregateType: "ORDER",
		AggregateID:   order.ID,
		EventType:     events.TypeOrderPlaced,
		Payload:       eventPayload,
	}); err != nil {
		return err
	}

	return tx.Commit()
}
