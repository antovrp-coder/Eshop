// Package service manages shopping carts in Redis and validates coupons against PostgreSQL.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stylehome/eshop/internal/cart/domain"
)

const cartTTL = 30 * 24 * time.Hour

var (
	ErrCartNotFound  = errors.New("cart not found")
	ErrInvalidCoupon = errors.New("invalid or expired coupon code")
	ErrItemNotFound  = errors.New("cart item not found")
)

type Service struct {
	rdb redis.Cmdable
	db  *sql.DB
}

func NewService(rdb redis.Cmdable, db *sql.DB) *Service {
	return &Service{
		rdb: rdb,
		db:  db,
	}
}

func cartRedisKey(identifier string) string {
	return "cart:" + identifier
}

func (s *Service) loadCart(ctx context.Context, identifier string) (*domain.Cart, error) {
	raw, err := s.rdb.Get(ctx, cartRedisKey(identifier)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrCartNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("redis get cart: %w", err)
	}
	var c domain.Cart
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("unmarshal cart: %w", err)
	}
	if c.Items == nil {
		c.Items = make([]*domain.CartItem, 0)
	}
	return &c, nil
}

func (s *Service) saveCart(ctx context.Context, identifier string, c *domain.Cart) error {
	c.Recalculate()
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("marshal cart: %w", err)
	}
	if err := s.rdb.Set(ctx, cartRedisKey(identifier), raw, cartTTL).Err(); err != nil {
		return fmt.Errorf("redis set cart: %w", err)
	}
	return nil
}

// GetOrCreateCart retrieves an active cart from Redis or creates a new one.
func (s *Service) GetOrCreateCart(ctx context.Context, identifier string, isUser bool) (*domain.Cart, error) {
	cart, err := s.loadCart(ctx, identifier)
	if err == nil {
		cart.Recalculate()
		return cart, nil
	}
	if !errors.Is(err, ErrCartNotFound) {
		return nil, err
	}

	cart = &domain.Cart{
		ID:        uuid.NewString(),
		Items:     make([]*domain.CartItem, 0),
		UpdatedAt: time.Now().UTC(),
	}
	if isUser {
		cart.UserID = identifier
	}
	if err := s.saveCart(ctx, identifier, cart); err != nil {
		return nil, err
	}
	return cart, nil
}

// AddItem adds or increments a product variant inside the Redis cart.
func (s *Service) AddItem(ctx context.Context, identifier string, isUser bool, item *domain.CartItem) (*domain.Cart, error) {
	cart, err := s.GetOrCreateCart(ctx, identifier, isUser)
	if err != nil {
		return nil, err
	}

	found := false
	for _, existing := range cart.Items {
		if existing.VariantID == item.VariantID {
			existing.Quantity += item.Quantity
			existing.UpdatedAt = time.Now().UTC()
			found = true
			break
		}
	}

	if !found {
		if item.ID == "" {
			item.ID = uuid.NewString()
		}
		item.UpdatedAt = time.Now().UTC()
		cart.Items = append(cart.Items, item)
	}

	if err := s.saveCart(ctx, identifier, cart); err != nil {
		return nil, err
	}
	return cart, nil
}

// UpdateItemQuantity updates or removes a line item in Redis.
func (s *Service) UpdateItemQuantity(ctx context.Context, identifier string, cartItemID string, quantity int) (*domain.Cart, error) {
	cart, err := s.loadCart(ctx, identifier)
	if err != nil {
		return nil, err
	}

	if quantity <= 0 {
		filtered := make([]*domain.CartItem, 0, len(cart.Items))
		for _, item := range cart.Items {
			if item.ID != cartItemID {
				filtered = append(filtered, item)
			}
		}
		cart.Items = filtered
	} else {
		found := false
		for _, item := range cart.Items {
			if item.ID == cartItemID {
				item.Quantity = quantity
				item.UpdatedAt = time.Now().UTC()
				found = true
				break
			}
		}
		if !found {
			return nil, ErrItemNotFound
		}
	}

	if err := s.saveCart(ctx, identifier, cart); err != nil {
		return nil, err
	}
	return cart, nil
}

// RemoveItem removes a line item from the cart.
func (s *Service) RemoveItem(ctx context.Context, identifier string, cartItemID string) (*domain.Cart, error) {
	return s.UpdateItemQuantity(ctx, identifier, cartItemID, 0)
}

// ApplyCoupon validates a coupon in promotion_schema.coupons and attaches it to the cart.
func (s *Service) ApplyCoupon(ctx context.Context, identifier string, code string) (*domain.Cart, error) {
	cart, err := s.loadCart(ctx, identifier)
	if err != nil {
		return nil, err
	}

	normalized := strings.ToUpper(strings.TrimSpace(code))
	var coupon domain.AppliedCoupon
	var minOrderCents int64
	err = s.db.QueryRowContext(ctx, `
		SELECT code, discount_type, discount_value, COALESCE(min_order_cents, 0)
		FROM promotion_schema.coupons
		WHERE code = $1
		  AND is_active = TRUE
		  AND starts_at <= NOW()
		  AND expires_at >= NOW()
		  AND (usage_limit IS NULL OR usage_count < usage_limit)
	`, normalized).Scan(&coupon.Code, &coupon.DiscountType, &coupon.DiscountValue, &minOrderCents)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCoupon
	}
	if err != nil {
		return nil, fmt.Errorf("lookup coupon: %w", err)
	}

	cart.Recalculate()
	if cart.SubtotalCents < minOrderCents {
		return nil, ErrInvalidCoupon
	}

	cart.Coupon = &coupon
	if err := s.saveCart(ctx, identifier, cart); err != nil {
		return nil, err
	}
	return cart, nil
}

// RemoveCoupon detaches any active coupon from the cart.
func (s *Service) RemoveCoupon(ctx context.Context, identifier string) (*domain.Cart, error) {
	cart, err := s.loadCart(ctx, identifier)
	if err != nil {
		return nil, err
	}
	cart.Coupon = nil
	if err := s.saveCart(ctx, identifier, cart); err != nil {
		return nil, err
	}
	return cart, nil
}

// ClearCart empties the cart after checkout succeeds.
func (s *Service) ClearCart(ctx context.Context, identifier string) error {
	cart, err := s.loadCart(ctx, identifier)
	if errors.Is(err, ErrCartNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cart.Items = make([]*domain.CartItem, 0)
	cart.Coupon = nil
	return s.saveCart(ctx, identifier, cart)
}
