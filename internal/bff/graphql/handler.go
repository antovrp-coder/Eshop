// Package graphql exposes the BFF HTTP handler for catalog, search, cart, and order operations.
package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
	cartDomain "github.com/stylehome/eshop/internal/cart/domain"
	cartService "github.com/stylehome/eshop/internal/cart/service"
	catalogDomain "github.com/stylehome/eshop/internal/catalog/domain"
	catalogService "github.com/stylehome/eshop/internal/catalog/service"
	ordersApplication "github.com/stylehome/eshop/internal/orders/application"
	ordersDomain "github.com/stylehome/eshop/internal/orders/domain"
	ordersService "github.com/stylehome/eshop/internal/orders/service"
	"github.com/stylehome/eshop/internal/pkg/middleware"
	searchService "github.com/stylehome/eshop/internal/search/service"
)

type sessionContextKey struct{}

type GraphQLRequest struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName,omitempty"`
	Variables     map[string]any `json:"variables,omitempty"`
}

type GraphQLResponse struct {
	Data   any            `json:"data,omitempty"`
	Errors []GraphQLError `json:"errors,omitempty"`
}

type GraphQLError struct {
	Message string   `json:"message"`
	Path    []string `json:"path,omitempty"`
}

type Handler struct {
	catalogSvc *catalogService.Service
	searchSvc  *searchService.Service
	cartSvc    *cartService.Service
	ordersSvc  *ordersService.Service
}

func NewHandler(
	cat *catalogService.Service,
	src *searchService.Service,
	crt *cartService.Service,
	ord *ordersService.Service,
) *Handler {
	return &Handler{
		catalogSvc: cat,
		searchSvc:  src,
		cartSvc:    crt,
		ordersSvc:  ord,
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "GraphQL queries must use POST", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req GraphQLRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "Invalid JSON payload", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	if sessionHdr := strings.TrimSpace(r.Header.Get("X-Session-ID")); sessionHdr != "" {
		ctx = context.WithValue(ctx, sessionContextKey{}, sessionHdr)
	}

	res := h.Execute(ctx, req)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// resolveActorID returns a canonical UUID for the authenticated user or guest session.
func resolveActorID(ctx context.Context) (string, bool) {
	if userID, ok := ctx.Value(middleware.UserIDKey).(string); ok && userID != "" {
		return normalizeUUID(userID), true
	}
	if sessID, ok := ctx.Value(sessionContextKey{}).(string); ok && sessID != "" {
		return normalizeUUID(sessID), false
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("anonymous-session")).String(), false
}

func normalizeUUID(raw string) string {
	if parsed, err := uuid.Parse(raw); err == nil {
		return parsed.String()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(raw)).String()
}

// ParsePlaceOrderInput validates and extracts checkout fields from GraphQL mutation variables.
func ParsePlaceOrderInput(vars map[string]any) (ordersDomain.Address, ordersDomain.Address, string, string, string, error) {
	if vars == nil {
		return ordersDomain.Address{}, ordersDomain.Address{}, "", "", "", errors.New("checkout input is required")
	}
	input, ok := vars["input"].(map[string]any)
	if !ok {
		return ordersDomain.Address{}, ordersDomain.Address{}, "", "", "", errors.New("checkout input object is required")
	}

	shipMap, ok := input["shippingAddress"].(map[string]any)
	if !ok {
		return ordersDomain.Address{}, ordersDomain.Address{}, "", "", "", errors.New("shippingAddress is required")
	}
	shipping := parseAddress(shipMap)
	if shipping.FullName == "" || shipping.StreetLine1 == "" || shipping.City == "" || shipping.PostalCode == "" || shipping.CountryCode == "" {
		return ordersDomain.Address{}, ordersDomain.Address{}, "", "", "", errors.New("shippingAddress must include fullName, streetLine1, city, postalCode, and countryCode")
	}

	billing := shipping
	if billMap, ok := input["billingAddress"].(map[string]any); ok {
		billing = parseAddress(billMap)
	}

	paymentMethod := stringField(input, "paymentMethod")
	if paymentMethod == "" {
		paymentMethod = "CREDIT_CARD"
	}
	paymentToken := stringField(input, "paymentToken")
	if paymentToken == "" {
		return ordersDomain.Address{}, ordersDomain.Address{}, "", "", "", errors.New("paymentToken is required")
	}
	idempKey := stringField(input, "idempotencyKey")

	return shipping, billing, paymentMethod, paymentToken, idempKey, nil
}

func parseAddress(m map[string]any) ordersDomain.Address {
	return ordersDomain.Address{
		FullName:      stringField(m, "fullName"),
		StreetLine1:   stringField(m, "streetLine1"),
		StreetLine2:   stringField(m, "streetLine2"),
		City:          stringField(m, "city"),
		StateProvince: stringField(m, "stateProvince"),
		PostalCode:    stringField(m, "postalCode"),
		CountryCode:   stringField(m, "countryCode"),
		PhoneNumber:   stringField(m, "phoneNumber"),
	}
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

// Execute parses the GraphQL operation and resolves root fields against backing services.
func (h *Handler) Execute(ctx context.Context, req GraphQLRequest) GraphQLResponse {
	op, err := ParseOperation(req.Query)
	if err != nil {
		return GraphQLResponse{Errors: []GraphQLError{{Message: fmt.Sprintf("invalid GraphQL query: %v", err)}}}
	}

	actorID, isUser := resolveActorID(ctx)
	hasField := func(name string) bool {
		for _, f := range op.Fields {
			if f == name {
				return true
			}
		}
		return false
	}

	if op.Type == "mutation" {
		switch op.Fields[0] {
		case "addToCart":
			var variantID string
			qty := 1
			if req.Variables != nil {
				if input, ok := req.Variables["input"].(map[string]any); ok {
					if v, ok := input["variantId"].(string); ok {
						variantID = strings.TrimSpace(v)
					}
					if qNum, ok := input["quantity"].(float64); ok && int(qNum) > 0 {
						qty = int(qNum)
					}
				}
			}
			if variantID == "" {
				return GraphQLResponse{Errors: []GraphQLError{{Message: "variantId is required"}}}
			}

			v, productID, productTitle, err := h.catalogSvc.GetVariantByID(ctx, variantID)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}

			item := &cartDomain.CartItem{
				ProductID:      productID,
				VariantID:      v.ID,
				SKU:            v.SKU,
				ProductTitle:   productTitle,
				VariantTitle:   v.Title,
				UnitPriceCents: v.PriceCents,
				Quantity:       qty,
				ImageURL:       v.ImageURL,
			}

			cart, err := h.cartSvc.AddItem(ctx, actorID, isUser, item)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}
			return GraphQLResponse{Data: map[string]any{"addToCart": cart}}

		case "updateCartItemQuantity":
			var itemID string
			var qty int
			if req.Variables != nil {
				if input, ok := req.Variables["input"].(map[string]any); ok {
					if id, ok := input["cartItemId"].(string); ok {
						itemID = id
					}
					if qNum, ok := input["quantity"].(float64); ok {
						qty = int(qNum)
					}
				}
			}
			cart, err := h.cartSvc.UpdateItemQuantity(ctx, actorID, itemID, qty)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}
			return GraphQLResponse{Data: map[string]any{"updateCartItemQuantity": cart}}

		case "applyCoupon":
			var code string
			if req.Variables != nil {
				if c, ok := req.Variables["code"].(string); ok {
					code = c
				}
			}
			cart, err := h.cartSvc.ApplyCoupon(ctx, actorID, code)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}
			return GraphQLResponse{Data: map[string]any{"applyCoupon": cart}}

		case "placeOrder":
			shipping, billing, paymentMethod, paymentToken, idempKey, err := ParsePlaceOrderInput(req.Variables)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}

			cart, err := h.cartSvc.GetOrCreateCart(ctx, actorID, isUser)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}
			if len(cart.Items) == 0 {
				return GraphQLResponse{Errors: []GraphQLError{{Message: "Cart is empty"}}}
			}

			if idempKey == "" {
				idempKey = fmt.Sprintf("order_%s_%d", actorID, cart.UpdatedAt.UnixNano())
			}

			lineItems := make([]ordersDomain.OrderLineItem, 0, len(cart.Items))
			for _, it := range cart.Items {
				lineItems = append(lineItems, ordersDomain.OrderLineItem{
					ProductID:       it.ProductID,
					VariantID:       it.VariantID,
					SKU:             it.SKU,
					ProductTitle:    it.ProductTitle,
					VariantTitle:    it.VariantTitle,
					UnitPriceCents:  it.UnitPriceCents,
					TotalPriceCents: it.TotalPriceCents(),
					Quantity:        it.Quantity,
					ImageURL:        it.ImageURL,
				})
			}

			cmd := ordersApplication.PlaceOrderCommand{
				UserID:          actorID,
				IdempotencyKey:  idempKey,
				Items:           lineItems,
				ShippingAddress: shipping,
				BillingAddress:  billing,
				PaymentMethod:   paymentMethod,
				PaymentToken:    paymentToken,
				SubtotalCents:   cart.SubtotalCents,
				DiscountCents:   cart.DiscountCents,
				ShippingCents:   cart.ShippingCents,
				TaxCents:        cart.TaxCents,
				GrandTotalCents: cart.GrandTotalCents,
			}

			order, err := h.ordersSvc.PlaceOrder(ctx, cmd)
			if err != nil {
				return GraphQLResponse{Data: map[string]any{
					"placeOrder": map[string]any{
						"success":      false,
						"errorMessage": err.Error(),
					},
				}}
			}

			_ = h.cartSvc.ClearCart(ctx, actorID)

			return GraphQLResponse{Data: map[string]any{
				"placeOrder": map[string]any{
					"success":       true,
					"order":         order,
					"transactionId": order.TransactionID,
				},
			}}

		default:
			return GraphQLResponse{Errors: []GraphQLError{{Message: fmt.Sprintf("unknown mutation field %q", op.Fields[0])}}}
		}
	}

	// Queries: support parallel execution when multiple root fields are selected.
	if op.Name == "HomeAggregate" || (hasField("products") && len(op.Fields) > 1) {
		var wg sync.WaitGroup
		var prods []*catalogDomain.Product
		var cats []*catalogDomain.Category
		var cart *cartDomain.Cart
		var prodErr, catErr, cartErr error

		wg.Add(3)
		go func() {
			defer wg.Done()
			prods, prodErr = h.catalogSvc.ListAllProducts(ctx)
		}()
		go func() {
			defer wg.Done()
			cats, catErr = h.catalogSvc.ListCategories(ctx)
		}()
		go func() {
			defer wg.Done()
			cart, cartErr = h.cartSvc.GetOrCreateCart(ctx, actorID, isUser)
		}()
		wg.Wait()

		for _, err := range []error{prodErr, catErr, cartErr} {
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error()}}}
			}
		}

		return GraphQLResponse{Data: map[string]any{
			"products":   prods,
			"categories": cats,
			"cart":       cart,
		}}
	}

	data := make(map[string]any, len(op.Fields))
	for _, field := range op.Fields {
		switch field {
		case "searchProducts":
			var input searchService.SearchQueryInput
			if req.Variables != nil {
				if rawInput, ok := req.Variables["input"].(map[string]any); ok {
					if queryStr, ok := rawInput["query"].(string); ok {
						input.Query = queryStr
					}
					if cat, ok := rawInput["categorySlug"].(string); ok {
						input.CategorySlug = cat
					}
					if sort, ok := rawInput["sortBy"].(string); ok {
						input.SortBy = sort
					}
					if brands, ok := rawInput["brands"].([]any); ok {
						for _, b := range brands {
							if bs, ok := b.(string); ok {
								input.Brands = append(input.Brands, bs)
							}
						}
					}
					if minP, ok := rawInput["minPrice"].(float64); ok {
						input.MinPrice = int64(minP)
					}
					if maxP, ok := rawInput["maxPrice"].(float64); ok {
						input.MaxPrice = int64(maxP)
					}
					if pg, ok := rawInput["page"].(float64); ok {
						input.Page = int(pg)
					}
					if lim, ok := rawInput["limit"].(float64); ok {
						input.Limit = int(lim)
					}
				}
			}
			res, err := h.searchSvc.Search(ctx, input)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = res

		case "searchSuggestions":
			prefix := ""
			if req.Variables != nil {
				if p, ok := req.Variables["prefix"].(string); ok {
					prefix = p
				}
			}
			suggestions, err := h.searchSvc.Autocomplete(ctx, prefix)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = suggestions

		case "productBySlug":
			var slug string
			if req.Variables != nil {
				if s, ok := req.Variables["slug"].(string); ok {
					slug = s
				}
			}
			p, err := h.catalogSvc.GetProductBySlug(ctx, slug)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = p

		case "categories":
			cats, err := h.catalogSvc.ListCategories(ctx)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = cats

		case "cart":
			cart, err := h.cartSvc.GetOrCreateCart(ctx, actorID, isUser)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = cart

		case "myOrders":
			orders, err := h.ordersSvc.ListOrdersByUser(ctx, actorID)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = map[string]any{
				"orders": orders,
				"pageInfo": map[string]any{
					"totalItems": len(orders),
				},
			}

		case "products":
			prods, err := h.catalogSvc.ListAllProducts(ctx)
			if err != nil {
				return GraphQLResponse{Errors: []GraphQLError{{Message: err.Error(), Path: []string{field}}}}
			}
			data[field] = prods

		default:
			return GraphQLResponse{Errors: []GraphQLError{{Message: fmt.Sprintf("unknown query field %q", field), Path: []string{field}}}}
		}
	}

	return GraphQLResponse{Data: data}
}
