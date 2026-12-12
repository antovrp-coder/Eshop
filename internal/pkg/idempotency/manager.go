// Package idempotency deduplicates retried write operations using Redis-backed TTL locks.
package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrDuplicateRequest = errors.New("idempotency key is currently being processed")
	ErrKeyExpired       = errors.New("idempotency key has expired")
)

type ExecutionStatus string

const (
	StatusPending   ExecutionStatus = "PENDING"
	StatusCompleted ExecutionStatus = "COMPLETED"
	StatusFailed    ExecutionStatus = "FAILED"
)

type Record struct {
	Key       string          `json:"key"`
	Status    ExecutionStatus `json:"status"`
	Response  []byte          `json:"response,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	ExpiresAt time.Time       `json:"expires_at"`
}

type Manager struct {
	rdb redis.Cmdable
	ttl time.Duration
}

func NewManager(rdb redis.Cmdable, ttl time.Duration) *Manager {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &Manager{
		rdb: rdb,
		ttl: ttl,
	}
}

func redisKey(key string) string {
	return "idempotency:" + key
}

// LockOrGet atomically claims an idempotency key in Redis or returns an existing completed record.
func (m *Manager) LockOrGet(ctx context.Context, key string) (*Record, error) {
	now := time.Now().UTC()
	pending := &Record{
		Key:       key,
		Status:    StatusPending,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
	}
	payload, err := json.Marshal(pending)
	if err != nil {
		return nil, fmt.Errorf("marshal idempotency record: %w", err)
	}

	acquired, err := m.rdb.SetNX(ctx, redisKey(key), payload, m.ttl).Result()
	if err != nil {
		return nil, fmt.Errorf("redis idempotency lock: %w", err)
	}
	if acquired {
		return nil, nil
	}

	raw, err := m.rdb.Get(ctx, redisKey(key)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrKeyExpired
	}
	if err != nil {
		return nil, fmt.Errorf("redis idempotency get: %w", err)
	}

	var existing Record
	if err := json.Unmarshal(raw, &existing); err != nil {
		return nil, fmt.Errorf("unmarshal idempotency record: %w", err)
	}
	if existing.Status == StatusPending {
		return nil, ErrDuplicateRequest
	}
	return &existing, nil
}

// Complete stores the execution result in Redis for subsequent replay.
func (m *Manager) Complete(ctx context.Context, key string, response []byte) error {
	now := time.Now().UTC()
	rec := &Record{
		Key:       key,
		Status:    StatusCompleted,
		Response:  response,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal completed record: %w", err)
	}
	return m.rdb.Set(ctx, redisKey(key), payload, m.ttl).Err()
}

// Fail removes the lock from Redis so the client can safely retry.
func (m *Manager) Fail(ctx context.Context, key string) error {
	return m.rdb.Del(ctx, redisKey(key)).Err()
}
