// Package outbox polls PostgreSQL transactional outbox tables and publishes events to Kafka.
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/stylehome/eshop/internal/pkg/concurrency"
	"github.com/stylehome/eshop/internal/pkg/events"
)

type OutboxRecord struct {
	ID            string          `json:"id"`
	AggregateType string          `json:"aggregate_type"`
	AggregateID   string          `json:"aggregate_id"`
	EventType     string          `json:"event_type"`
	Payload       json.RawMessage `json:"payload"`
	Published     bool            `json:"published"`
	CreatedAt     time.Time       `json:"created_at"`
}

type EventPublisher interface {
	Publish(ctx context.Context, topic string, key string, payload []byte) error
}

// StageTx inserts an outbox record inside an existing PostgreSQL transaction.
func StageTx(ctx context.Context, tx *sql.Tx, table string, rec OutboxRecord) error {
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	query := fmt.Sprintf(`
		INSERT INTO %s (id, aggregate_type, aggregate_id, event_type, payload, published)
		VALUES ($1, $2, $3, $4, $5::jsonb, FALSE)
	`, table)
	_, err := tx.ExecContext(ctx, query, rec.ID, rec.AggregateType, rec.AggregateID, rec.EventType, string(rec.Payload))
	return err
}

type Worker struct {
	db        *sql.DB
	publisher EventPublisher
	pool      *concurrency.Pool
	stopChan  chan struct{}
	stopOnce  sync.Once
}

func NewWorker(db *sql.DB, pub EventPublisher) *Worker {
	return &Worker{
		db:        db,
		publisher: pub,
		stopChan:  make(chan struct{}),
	}
}

// Start polls unpublished rows from order_schema.outbox_events and payment_schema.outbox_events.
func (w *Worker) Start(ctx context.Context) {
	w.pool = concurrency.NewPool(ctx, 10, 1000)
	ticker := time.NewTicker(500 * time.Millisecond)

	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				w.flushTable(ctx, "order_schema.outbox_events", events.TopicOrderEvents)
				w.flushTable(ctx, "payment_schema.outbox_events", events.TopicPaymentEvents)
			case <-w.stopChan:
				if w.pool != nil {
					w.pool.Stop()
				}
				return
			case <-ctx.Done():
				if w.pool != nil {
					w.pool.Stop()
				}
				return
			}
		}
	}()
}

// Stop halts the polling loop and drains active workers.
func (w *Worker) Stop() {
	w.stopOnce.Do(func() {
		close(w.stopChan)
	})
}

func (w *Worker) flushTable(ctx context.Context, table, topic string) {
	if w.db == nil || w.publisher == nil {
		return
	}

	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()

	query := fmt.Sprintf(`
		SELECT id, aggregate_type, aggregate_id, event_type, payload, created_at
		FROM %s
		WHERE published = FALSE
		ORDER BY created_at ASC
		LIMIT 50
		FOR UPDATE SKIP LOCKED
	`, table)

	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return
	}

	var batch []OutboxRecord
	for rows.Next() {
		var rec OutboxRecord
		var payloadBytes []byte
		if err := rows.Scan(&rec.ID, &rec.AggregateType, &rec.AggregateID, &rec.EventType, &payloadBytes, &rec.CreatedAt); err != nil {
			continue
		}
		rec.Payload = payloadBytes
		batch = append(batch, rec)
	}
	_ = rows.Close()

	for _, rec := range batch {
		if err := w.publisher.Publish(ctx, topic, rec.AggregateID, rec.Payload); err != nil {
			log.Printf("[OUTBOX] kafka publish failed table=%s id=%s: %v", table, rec.ID, err)
			continue
		}
		updateQuery := fmt.Sprintf(`UPDATE %s SET published = TRUE WHERE id = $1`, table)
		if _, err := tx.ExecContext(ctx, updateQuery, rec.ID); err != nil {
			log.Printf("[OUTBOX] mark published failed table=%s id=%s: %v", table, rec.ID, err)
		}
	}

	_ = tx.Commit()
}
