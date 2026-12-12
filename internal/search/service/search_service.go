// Package service implements product search, faceted aggregations, and autocomplete via Elasticsearch 8.
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	catalogDomain "github.com/stylehome/eshop/internal/catalog/domain"
	catalogService "github.com/stylehome/eshop/internal/catalog/service"
)

const defaultIndexName = "products"

type SearchQueryInput struct {
	Query        string   `json:"query"`
	CategorySlug string   `json:"category_slug"`
	Brands       []string `json:"brands"`
	MinPrice     int64    `json:"min_price"`
	MaxPrice     int64    `json:"max_price"`
	SortBy       string   `json:"sort_by"` // "RELEVANCE", "PRICE_ASC", "PRICE_DESC", "RATING"
	Page         int      `json:"page"`
	Limit        int      `json:"limit"`
}

type FacetBucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type FacetGroup struct {
	Name    string        `json:"name"`
	Field   string        `json:"field"`
	Buckets []FacetBucket `json:"buckets"`
}

type SearchResult struct {
	Products    []*catalogDomain.Product `json:"products"`
	TotalCount  int                      `json:"total_count"`
	Facets      []FacetGroup             `json:"facets"`
	Suggestions []string                 `json:"suggestions"`
	TotalPages  int                      `json:"total_pages"`
	CurrentPage int                      `json:"current_page"`
}

type Service struct {
	baseURL    string
	indexName  string
	httpClient *http.Client
	catalogSvc *catalogService.Service
}

func NewService(esURL string, cat *catalogService.Service) *Service {
	if esURL == "" {
		esURL = os.Getenv("ELASTICSEARCH_URL")
	}
	if esURL == "" {
		esURL = "http://localhost:9200"
	}
	return &Service{
		baseURL:    strings.TrimRight(esURL, "/"),
		indexName:  defaultIndexName,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		catalogSvc: cat,
	}
}

// Healthy queries Elasticsearch cluster health.
func (s *Service) Healthy(ctx context.Context) bool {
	if s == nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+"/_cluster/health", nil)
	if err != nil {
		return false
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// EnsureIndex creates the products index with edge n-gram autocomplete mapping if it does not exist.
func (s *Service) EnsureIndex(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.baseURL+"/"+s.indexName, nil)
	if err != nil {
		return err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("check elasticsearch index: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}

	mapping := map[string]any{
		"settings": map[string]any{
			"number_of_shards":   1,
			"number_of_replicas": 0,
			"analysis": map[string]any{
				"analyzer": map[string]any{
					"autocomplete_analyzer": map[string]any{
						"type":      "custom",
						"tokenizer": "standard",
						"filter":    []string{"lowercase", "edge_ngram_filter", "asciifolding"},
					},
					"search_analyzer": map[string]any{
						"type":      "custom",
						"tokenizer": "standard",
						"filter":    []string{"lowercase", "asciifolding"},
					},
				},
				"filter": map[string]any{
					"edge_ngram_filter": map[string]any{
						"type":     "edge_ngram",
						"min_gram": 2,
						"max_gram": 20,
					},
				},
			},
		},
		"mappings": map[string]any{
			"properties": map[string]any{
				"id": map[string]any{"type": "keyword"},
				"title": map[string]any{
					"type":            "text",
					"analyzer":        "autocomplete_analyzer",
					"search_analyzer": "search_analyzer",
					"fields": map[string]any{
						"raw": map[string]any{"type": "keyword"},
					},
				},
				"slug":             map[string]any{"type": "keyword"},
				"description":      map[string]any{"type": "text", "analyzer": "search_analyzer"},
				"brand":            map[string]any{"type": "keyword"},
				"category_slug":    map[string]any{"type": "keyword"},
				"tags":             map[string]any{"type": "keyword"},
				"base_price_cents": map[string]any{"type": "long"},
				"average_rating":   map[string]any{"type": "float"},
				"review_count":     map[string]any{"type": "integer"},
				"is_featured":      map[string]any{"type": "boolean"},
			},
		},
	}

	body, _ := json.Marshal(mapping)
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, s.baseURL+"/"+s.indexName, bytes.NewReader(body))
	if err != nil {
		return err
	}
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := s.httpClient.Do(putReq)
	if err != nil {
		return fmt.Errorf("create elasticsearch index: %w", err)
	}
	defer func() { _ = putResp.Body.Close() }()
	if putResp.StatusCode >= 300 {
		raw, _ := io.ReadAll(putResp.Body)
		return fmt.Errorf("create index failed (%d): %s", putResp.StatusCode, string(raw))
	}
	return nil
}

// SyncCatalog bulk-indexes all PostgreSQL catalog products into Elasticsearch.
func (s *Service) SyncCatalog(ctx context.Context) error {
	products, err := s.catalogSvc.ListAllProducts(ctx)
	if err != nil {
		return fmt.Errorf("load catalog for indexing: %w", err)
	}
	if len(products) == 0 {
		return nil
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, p := range products {
		_ = enc.Encode(map[string]any{
			"index": map[string]any{"_index": s.indexName, "_id": p.ID},
		})
		_ = enc.Encode(p)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/_bulk?refresh=true", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("elasticsearch bulk sync: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("elasticsearch bulk sync failed (%d): %s", resp.StatusCode, string(raw))
	}
	return nil
}

// Search executes a multi-match, filtered, faceted query against Elasticsearch.
func (s *Service) Search(ctx context.Context, input SearchQueryInput) (*SearchResult, error) {
	page := input.Page
	if page <= 0 {
		page = 1
	}
	limit := input.Limit
	if limit <= 0 {
		limit = 12
	}

	must := []any{}
	if q := strings.TrimSpace(input.Query); q != "" {
		must = append(must, map[string]any{
			"multi_match": map[string]any{
				"query":  q,
				"fields": []string{"title^3", "brand^2", "tags^2", "description"},
			},
		})
	} else {
		must = append(must, map[string]any{"match_all": map[string]any{}})
	}

	filters := []any{}
	if input.CategorySlug != "" {
		filters = append(filters, map[string]any{
			"term": map[string]any{"category_slug": input.CategorySlug},
		})
	}
	if len(input.Brands) > 0 {
		filters = append(filters, map[string]any{
			"terms": map[string]any{"brand": input.Brands},
		})
	}
	if input.MinPrice > 0 || input.MaxPrice > 0 {
		priceRange := map[string]any{}
		if input.MinPrice > 0 {
			priceRange["gte"] = input.MinPrice
		}
		if input.MaxPrice > 0 {
			priceRange["lte"] = input.MaxPrice
		}
		filters = append(filters, map[string]any{
			"range": map[string]any{"base_price_cents": priceRange},
		})
	}

	sortClause := []any{}
	switch input.SortBy {
	case "PRICE_ASC":
		sortClause = append(sortClause, map[string]any{"base_price_cents": "asc"})
	case "PRICE_DESC":
		sortClause = append(sortClause, map[string]any{"base_price_cents": "desc"})
	case "RATING":
		sortClause = append(sortClause, map[string]any{"average_rating": "desc"})
	default:
		sortClause = append(sortClause, "_score")
	}

	esQuery := map[string]any{
		"from": (page - 1) * limit,
		"size": limit,
		"query": map[string]any{
			"bool": map[string]any{
				"must":   must,
				"filter": filters,
			},
		},
		"sort": sortClause,
		"aggs": map[string]any{
			"brands":     map[string]any{"terms": map[string]any{"field": "brand", "size": 50}},
			"categories": map[string]any{"terms": map[string]any{"field": "category_slug", "size": 50}},
		},
	}

	rawResp, err := s.doSearch(ctx, esQuery)
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Hits struct {
			Total struct {
				Value int `json:"value"`
			} `json:"total"`
			Hits []struct {
				Source catalogDomain.Product `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
		Aggregations struct {
			Brands struct {
				Buckets []struct {
					Key      string `json:"key"`
					DocCount int    `json:"doc_count"`
				} `json:"buckets"`
			} `json:"brands"`
			Categories struct {
				Buckets []struct {
					Key      string `json:"key"`
					DocCount int    `json:"doc_count"`
				} `json:"buckets"`
			} `json:"categories"`
		} `json:"aggregations"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, fmt.Errorf("decode elasticsearch response: %w", err)
	}

	products := make([]*catalogDomain.Product, 0, len(parsed.Hits.Hits))
	for i := range parsed.Hits.Hits {
		p := parsed.Hits.Hits[i].Source
		products = append(products, &p)
	}

	brandBuckets := make([]FacetBucket, 0, len(parsed.Aggregations.Brands.Buckets))
	for _, b := range parsed.Aggregations.Brands.Buckets {
		brandBuckets = append(brandBuckets, FacetBucket{Key: b.Key, Count: b.DocCount})
	}
	catBuckets := make([]FacetBucket, 0, len(parsed.Aggregations.Categories.Buckets))
	for _, b := range parsed.Aggregations.Categories.Buckets {
		catBuckets = append(catBuckets, FacetBucket{Key: b.Key, Count: b.DocCount})
	}

	total := parsed.Hits.Total.Value
	totalPages := (total + limit - 1) / limit
	if totalPages == 0 {
		totalPages = 1
	}

	suggestions, _ := s.Autocomplete(ctx, input.Query)

	return &SearchResult{
		Products:   products,
		TotalCount: total,
		Facets: []FacetGroup{
			{Name: "Brands", Field: "brand", Buckets: brandBuckets},
			{Name: "Categories", Field: "category_slug", Buckets: catBuckets},
		},
		Suggestions: suggestions,
		TotalPages:  totalPages,
		CurrentPage: page,
	}, nil
}

// Autocomplete queries the Elasticsearch edge n-gram title field for live search suggestions.
func (s *Service) Autocomplete(ctx context.Context, prefix string) ([]string, error) {
	prefix = strings.TrimSpace(prefix)
	var queryClause map[string]any
	if prefix == "" {
		queryClause = map[string]any{"match_all": map[string]any{}}
	} else {
		queryClause = map[string]any{
			"match": map[string]any{
				"title": map[string]any{
					"query":    prefix,
					"operator": "and",
				},
			},
		}
	}

	esQuery := map[string]any{
		"size":    8,
		"_source": []string{"title"},
		"query":   queryClause,
	}

	rawResp, err := s.doSearch(ctx, esQuery)
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Hits struct {
			Hits []struct {
				Source struct {
					Title string `json:"title"`
				} `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, fmt.Errorf("decode autocomplete response: %w", err)
	}

	suggestions := make([]string, 0, len(parsed.Hits.Hits))
	seen := make(map[string]struct{})
	for _, h := range parsed.Hits.Hits {
		if h.Source.Title != "" {
			if _, dup := seen[h.Source.Title]; !dup {
				seen[h.Source.Title] = struct{}{}
				suggestions = append(suggestions, h.Source.Title)
			}
		}
	}
	return suggestions, nil
}

func (s *Service) doSearch(ctx context.Context, query map[string]any) ([]byte, error) {
	body, err := json.Marshal(query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/"+s.indexName+"/_search", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("elasticsearch search request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("elasticsearch search failed (%d): %s", resp.StatusCode, string(raw))
	}
	return raw, nil
}
