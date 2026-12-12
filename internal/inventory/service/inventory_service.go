// Package service manages stock levels and time-bounded checkout reservations in PostgreSQL.
package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/stylehome/eshop/internal/inventory/domain"
)

type ReserveItemRequest struct {
	SKU      string
	Quantity int
}

type ReservationResult struct {
	Success       bool
	ReservationID string
	ExpiresAt     time.Time
	OutSKUs       []string
	Error         string
}

type StockInfo struct {
	SKU       string
	Available int
	Reserved  int
	InStock   bool
}

type Service struct {
	db       *sql.DB
	stopChan chan struct{}
	stopOnce sync.Once
}

func NewService(ctx context.Context, db *sql.DB) *Service {
	s := &Service{
		db:       db,
		stopChan: make(chan struct{}),
	}
	s.startBackgroundReservationReaper(ctx)
	return s
}

func (s *Service) startBackgroundReservationReaper(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)

	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stopChan:
				return
			case <-ticker.C:
				if err := s.reapExpiredReservations(ctx); err != nil {
					log.Printf("[INVENTORY] reap expired reservations failed: %v", err)
				}
			}
		}
	}()
}

func (s *Service) reapExpiredReservations(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, sku, warehouse_id, quantity
		FROM inventory_schema.stock_reservations
		WHERE status = $1 AND expires_at < NOW()
		FOR UPDATE SKIP LOCKED
	`, domain.ReservationHeld)
	if err != nil {
		return err
	}

	type expiredRow struct {
		id, sku, warehouseID string
		qty                  int
	}
	var expired []expiredRow
	for rows.Next() {
		var r expiredRow
		if err := rows.Scan(&r.id, &r.sku, &r.warehouseID, &r.qty); err != nil {
			_ = rows.Close()
			return err
		}
		expired = append(expired, r)
	}
	_ = rows.Close()

	for _, r := range expired {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_levels
			SET reserved = GREATEST(reserved - $1, 0), updated_at = NOW()
			WHERE sku = $2 AND warehouse_id = $3
		`, r.qty, r.sku, r.warehouseID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_reservations
			SET status = $1, updated_at = NOW()
			WHERE id = $2
		`, domain.ReservationExpired, r.id); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// Stop shuts down the background reservation reaper.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopChan)
	})
}

// CheckStock returns live availability from inventory_schema.stock_levels for each requested SKU.
func (s *Service) CheckStock(ctx context.Context, skus []string) (map[string]StockInfo, error) {
	result := make(map[string]StockInfo, len(skus))
	for _, sku := range skus {
		var total, reserved int
		err := s.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(quantity), 0), COALESCE(SUM(reserved), 0)
			FROM inventory_schema.stock_levels
			WHERE sku = $1
		`, sku).Scan(&total, &reserved)
		if err != nil {
			return nil, fmt.Errorf("check stock for %s: %w", sku, err)
		}
		avail := total - reserved
		if avail < 0 {
			avail = 0
		}
		result[sku] = StockInfo{
			SKU:       sku,
			Available: avail,
			Reserved:  reserved,
			InStock:   avail > 0,
		}
	}
	return result, nil
}

// ReserveStock locks matching stock rows in PostgreSQL and records HELD reservations with a TTL.
func (s *Service) ReserveStock(ctx context.Context, orderID string, items []ReserveItemRequest, holdSeconds int) (*ReservationResult, error) {
	if holdSeconds <= 0 {
		holdSeconds = 900
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin inventory reservation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	type lockedStock struct {
		sku         string
		warehouseID string
		qty         int
	}
	var outSKUs []string
	var locked []lockedStock

	for _, item := range items {
		var warehouseID string
		var total, reserved int
		var allowBackorder bool
		err := tx.QueryRowContext(ctx, `
			SELECT warehouse_id, quantity, reserved, allow_backorder
			FROM inventory_schema.stock_levels
			WHERE sku = $1
			ORDER BY (quantity - reserved) DESC
			LIMIT 1
			FOR UPDATE
		`, item.SKU).Scan(&warehouseID, &total, &reserved, &allowBackorder)
		if errors.Is(err, sql.ErrNoRows) {
			outSKUs = append(outSKUs, item.SKU)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("lock stock row %s: %w", item.SKU, err)
		}
		if !allowBackorder && (total-reserved) < item.Quantity {
			outSKUs = append(outSKUs, item.SKU)
			continue
		}
		locked = append(locked, lockedStock{sku: item.SKU, warehouseID: warehouseID, qty: item.Quantity})
	}

	if len(outSKUs) > 0 {
		return &ReservationResult{
			Success: false,
			OutSKUs: outSKUs,
			Error:   "One or more items are out of stock",
		}, nil
	}

	expiresAt := time.Now().UTC().Add(time.Duration(holdSeconds) * time.Second)
	for _, entry := range locked {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_levels
			SET reserved = reserved + $1, updated_at = NOW()
			WHERE sku = $2 AND warehouse_id = $3
		`, entry.qty, entry.sku, entry.warehouseID); err != nil {
			return nil, fmt.Errorf("reserve stock %s: %w", entry.sku, err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO inventory_schema.stock_reservations (id, order_id, sku, warehouse_id, quantity, status, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
		`, uuid.NewString(), orderID, entry.sku, entry.warehouseID, entry.qty, domain.ReservationHeld, expiresAt); err != nil {
			return nil, fmt.Errorf("insert reservation %s: %w", entry.sku, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit reservation tx: %w", err)
	}

	return &ReservationResult{
		Success:       true,
		ReservationID: orderID,
		ExpiresAt:     expiresAt,
	}, nil
}

// CommitReservation deducts held stock in PostgreSQL once payment succeeds.
func (s *Service) CommitReservation(ctx context.Context, reservationID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, sku, warehouse_id, quantity
		FROM inventory_schema.stock_reservations
		WHERE (id = $1 OR order_id = $1) AND status = $2
		FOR UPDATE
	`, reservationID, domain.ReservationHeld)
	if err != nil {
		return err
	}

	type heldRow struct {
		id, sku, warehouseID string
		qty                  int
	}
	var held []heldRow
	for rows.Next() {
		var r heldRow
		if err := rows.Scan(&r.id, &r.sku, &r.warehouseID, &r.qty); err != nil {
			_ = rows.Close()
			return err
		}
		held = append(held, r)
	}
	_ = rows.Close()

	if len(held) == 0 {
		return domain.ErrReservationNotFound
	}

	for _, r := range held {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_levels
			SET quantity = GREATEST(quantity - $1, 0),
			    reserved = GREATEST(reserved - $1, 0),
			    updated_at = NOW()
			WHERE sku = $2 AND warehouse_id = $3
		`, r.qty, r.sku, r.warehouseID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_reservations
			SET status = $1, updated_at = NOW()
			WHERE id = $2
		`, domain.ReservationCommitted, r.id); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ReleaseReservation returns held stock to available inventory when checkout fails.
func (s *Service) ReleaseReservation(ctx context.Context, reservationID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, sku, warehouse_id, quantity
		FROM inventory_schema.stock_reservations
		WHERE (id = $1 OR order_id = $1) AND status = $2
		FOR UPDATE
	`, reservationID, domain.ReservationHeld)
	if err != nil {
		return err
	}

	type heldRow struct {
		id, sku, warehouseID string
		qty                  int
	}
	var held []heldRow
	for rows.Next() {
		var r heldRow
		if err := rows.Scan(&r.id, &r.sku, &r.warehouseID, &r.qty); err != nil {
			_ = rows.Close()
			return err
		}
		held = append(held, r)
	}
	_ = rows.Close()

	for _, r := range held {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_levels
			SET reserved = GREATEST(reserved - $1, 0), updated_at = NOW()
			WHERE sku = $2 AND warehouse_id = $3
		`, r.qty, r.sku, r.warehouseID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE inventory_schema.stock_reservations
			SET status = $1, updated_at = NOW()
			WHERE id = $2
		`, domain.ReservationReleased, r.id); err != nil {
			return err
		}
	}

	return tx.Commit()
}
