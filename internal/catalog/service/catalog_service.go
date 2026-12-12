// Package service provides product and category lookups backed by PostgreSQL.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/stylehome/eshop/internal/catalog/domain"
)

var (
	ErrProductNotFound  = errors.New("product not found")
	ErrCategoryNotFound = errors.New("category not found")
)

type Service struct {
	db *sql.DB
}

func NewService(db *sql.DB) *Service {
	return &Service{db: db}
}

func (s *Service) GetProductByID(ctx context.Context, id string) (*domain.Product, error) {
	return s.getProductWhere(ctx, "p.id = $1", id)
}

func (s *Service) GetProductBySlug(ctx context.Context, slug string) (*domain.Product, error) {
	return s.getProductWhere(ctx, "p.slug = $1", slug)
}

// GetVariantByID loads a single product variant together with its parent product ID and title.
func (s *Service) GetVariantByID(ctx context.Context, variantID string) (*domain.ProductVariant, string, string, error) {
	const query = `
		SELECT
			v.id, v.sku, v.title, v.price_cents, COALESCE(v.compare_at_price_cents, 0),
			p.id, p.title,
			COALESCE((
				SELECT url FROM catalog_schema.product_images img
				WHERE img.variant_id = v.id OR (img.product_id = p.id AND img.is_featured = TRUE)
				ORDER BY (img.variant_id = v.id) DESC, img.sort_order ASC
				LIMIT 1
			), ''),
			COALESCE((
				SELECT SUM(sl.quantity - sl.reserved) > 0
				FROM inventory_schema.stock_levels sl
				WHERE sl.sku = v.sku
			), FALSE)
		FROM catalog_schema.product_variants v
		JOIN catalog_schema.products p ON p.id = v.product_id
		WHERE v.id = $1
	`

	var v domain.ProductVariant
	var productID, productTitle string
	err := s.db.QueryRowContext(ctx, query, variantID).Scan(
		&v.ID, &v.SKU, &v.Title, &v.PriceCents, &v.CompareAtPriceCents,
		&productID, &productTitle, &v.ImageURL, &v.InStock,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", ErrProductNotFound
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("query variant %s: %w", variantID, err)
	}
	return &v, productID, productTitle, nil
}

func (s *Service) ListCategories(ctx context.Context) ([]*domain.Category, error) {
	const query = `
		SELECT id, name, slug, COALESCE(description, ''), COALESCE(parent_id::text, ''), COALESCE(image_url, '')
		FROM catalog_schema.categories
		ORDER BY name ASC
	`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list categories: %w", err)
	}
	defer func() { _ = rows.Close() }()

	categories := make([]*domain.Category, 0)
	for rows.Next() {
		c := &domain.Category{}
		if err := rows.Scan(&c.ID, &c.Name, &c.Slug, &c.Description, &c.ParentID, &c.ImageURL); err != nil {
			return nil, fmt.Errorf("scan category: %w", err)
		}
		categories = append(categories, c)
	}
	return categories, rows.Err()
}

func (s *Service) ListAllProducts(ctx context.Context) ([]*domain.Product, error) {
	const query = `
		SELECT
			p.id, p.title, p.slug, p.description, p.brand, c.slug,
			COALESCE(array_to_json(p.tags), '[]'::json)::text,
			p.base_price_cents, p.currency, p.average_rating, p.review_count,
			p.is_featured, p.created_at, p.updated_at
		FROM catalog_schema.products p
		JOIN catalog_schema.categories c ON c.id = p.category_id
		ORDER BY p.created_at DESC
	`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var products []*domain.Product
	for rows.Next() {
		p, err := scanProductRow(rows)
		if err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, p := range products {
		if err := s.hydrateProduct(ctx, p); err != nil {
			return nil, err
		}
	}
	return products, nil
}

func (s *Service) getProductWhere(ctx context.Context, whereClause string, arg any) (*domain.Product, error) {
	query := fmt.Sprintf(`
		SELECT
			p.id, p.title, p.slug, p.description, p.brand, c.slug,
			COALESCE(array_to_json(p.tags), '[]'::json)::text,
			p.base_price_cents, p.currency, p.average_rating, p.review_count,
			p.is_featured, p.created_at, p.updated_at
		FROM catalog_schema.products p
		JOIN catalog_schema.categories c ON c.id = p.category_id
		WHERE %s
	`, whereClause)

	rows, err := s.db.QueryContext(ctx, query, arg)
	if err != nil {
		return nil, fmt.Errorf("query product: %w", err)
	}
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		return nil, ErrProductNotFound
	}
	p, err := scanProductRow(rows)
	if err != nil {
		return nil, err
	}
	_ = rows.Close()

	if err := s.hydrateProduct(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

func scanProductRow(rows *sql.Rows) (*domain.Product, error) {
	p := &domain.Product{}
	var tagsJSON string
	if err := rows.Scan(
		&p.ID, &p.Title, &p.Slug, &p.Description, &p.Brand, &p.CategorySlug,
		&tagsJSON, &p.BasePriceCents, &p.Currency, &p.AverageRating, &p.ReviewCount,
		&p.IsFeatured, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("scan product: %w", err)
	}
	_ = json.Unmarshal([]byte(tagsJSON), &p.Tags)
	if p.Tags == nil {
		p.Tags = []string{}
	}
	return p, nil
}

func (s *Service) hydrateProduct(ctx context.Context, p *domain.Product) error {
	// Images
	imgRows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(variant_id::text, ''), url, is_featured
		FROM catalog_schema.product_images
		WHERE product_id = $1
		ORDER BY is_featured DESC, sort_order ASC
	`, p.ID)
	if err != nil {
		return fmt.Errorf("load product images: %w", err)
	}
	variantImages := make(map[string]string)
	p.Images = []string{}
	for imgRows.Next() {
		var variantID, url string
		var featured bool
		if err := imgRows.Scan(&variantID, &url, &featured); err != nil {
			_ = imgRows.Close()
			return err
		}
		p.Images = append(p.Images, url)
		if featured && p.FeaturedImage == "" {
			p.FeaturedImage = url
		}
		if variantID != "" {
			if _, ok := variantImages[variantID]; !ok {
				variantImages[variantID] = url
			}
		}
	}
	_ = imgRows.Close()
	if p.FeaturedImage == "" && len(p.Images) > 0 {
		p.FeaturedImage = p.Images[0]
	}

	// Variants + live inventory status
	varRows, err := s.db.QueryContext(ctx, `
		SELECT
			v.id, v.sku, v.title, v.price_cents, COALESCE(v.compare_at_price_cents, 0),
			COALESCE((
				SELECT SUM(sl.quantity - sl.reserved) > 0
				FROM inventory_schema.stock_levels sl
				WHERE sl.sku = v.sku
			), FALSE)
		FROM catalog_schema.product_variants v
		WHERE v.product_id = $1
		ORDER BY v.price_cents ASC
	`, p.ID)
	if err != nil {
		return fmt.Errorf("load product variants: %w", err)
	}
	p.Variants = []domain.ProductVariant{}
	for varRows.Next() {
		var v domain.ProductVariant
		if err := varRows.Scan(&v.ID, &v.SKU, &v.Title, &v.PriceCents, &v.CompareAtPriceCents, &v.InStock); err != nil {
			_ = varRows.Close()
			return err
		}
		if img, ok := variantImages[v.ID]; ok {
			v.ImageURL = img
		} else {
			v.ImageURL = p.FeaturedImage
		}
		v.Attributes = []domain.ProductAttribute{}
		p.Variants = append(p.Variants, v)
	}
	_ = varRows.Close()

	// Variant attributes
	for i := range p.Variants {
		attrRows, err := s.db.QueryContext(ctx, `
			SELECT name, value
			FROM catalog_schema.variant_attributes
			WHERE variant_id = $1
			ORDER BY name ASC
		`, p.Variants[i].ID)
		if err != nil {
			return fmt.Errorf("load variant attributes: %w", err)
		}
		for attrRows.Next() {
			var a domain.ProductAttribute
			if err := attrRows.Scan(&a.Name, &a.Value); err != nil {
				_ = attrRows.Close()
				return err
			}
			p.Variants[i].Attributes = append(p.Variants[i].Attributes, a)
		}
		_ = attrRows.Close()
	}

	return nil
}
