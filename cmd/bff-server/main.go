package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/stylehome/eshop/internal/bff/graphql"
	cartService "github.com/stylehome/eshop/internal/cart/service"
	catalogService "github.com/stylehome/eshop/internal/catalog/service"
	inventoryService "github.com/stylehome/eshop/internal/inventory/service"
	ordersApplication "github.com/stylehome/eshop/internal/orders/application"
	ordersService "github.com/stylehome/eshop/internal/orders/service"
	paymentService "github.com/stylehome/eshop/internal/payment/service"
	"github.com/stylehome/eshop/internal/pkg/cache"
	"github.com/stylehome/eshop/internal/pkg/database"
	"github.com/stylehome/eshop/internal/pkg/idempotency"
	"github.com/stylehome/eshop/internal/pkg/kafka"
	"github.com/stylehome/eshop/internal/pkg/middleware"
	"github.com/stylehome/eshop/internal/pkg/outbox"
	searchService "github.com/stylehome/eshop/internal/search/service"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Connect PostgreSQL
	dbPool, err := database.Connect(ctx, database.DefaultConfig())
	if err != nil {
		log.Fatalf("postgres connection required: %v", err)
	}
	defer func() { _ = dbPool.Close() }()

	if os.Getenv("AUTO_MIGRATE") == "true" {
		if err := dbPool.ExecSQLFile(ctx, "schema/migrations/001_initial_eshop_schema.sql"); err != nil {
			log.Fatalf("apply schema migration: %v", err)
		}
		if err := dbPool.ExecSQLFile(ctx, "schema/migrations/002_seed_eshop_data.sql"); err != nil {
			log.Fatalf("apply seed migration: %v", err)
		}
	}

	// 2. Connect Redis
	redisClient, err := cache.Connect(ctx, cache.DefaultConfig())
	if err != nil {
		log.Fatalf("redis connection required: %v", err)
	}
	defer func() { _ = redisClient.Close() }()

	// 3. Initialize Kafka producer and transactional outbox worker
	kafkaProducer := kafka.NewProducer(kafka.DefaultConfig())
	defer func() { _ = kafkaProducer.Close() }()

	outboxWorker := outbox.NewWorker(dbPool.DB, kafkaProducer)
	outboxWorker.Start(ctx)

	// 4. Initialize services backed by PostgreSQL, Redis, and Elasticsearch
	idempMgr := idempotency.NewManager(redisClient.Client, 24*time.Hour)
	invSvc := inventoryService.NewService(ctx, dbPool.DB)
	paySvc := paymentService.NewService(dbPool.DB, idempMgr, nil)
	catSvc := catalogService.NewService(dbPool.DB)
	srcSvc := searchService.NewService(os.Getenv("ELASTICSEARCH_URL"), catSvc)
	crtSvc := cartService.NewService(redisClient.Client, dbPool.DB)

	if err := srcSvc.EnsureIndex(ctx); err != nil {
		log.Printf("[ELASTICSEARCH] ensure index warning: %v", err)
	} else if err := srcSvc.SyncCatalog(ctx); err != nil {
		log.Printf("[ELASTICSEARCH] catalog sync warning: %v", err)
	}

	sagaOrchestrator := ordersApplication.NewOrderSagaOrchestrator(dbPool.DB, invSvc, paySvc)
	ordSvc := ordersService.NewService(dbPool.DB, sagaOrchestrator)

	gqlHandler := graphql.NewHandler(catSvc, srcSvc, crtSvc, ordSvc)

	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		reqCtx := r.Context()
		pgOK := dbPool.Healthy(reqCtx)
		redisOK := redisClient.Healthy(reqCtx)
		esOK := srcSvc.Healthy(reqCtx)
		kafkaOK := kafkaProducer.Healthy(reqCtx)

		statusStr := func(ok bool) string {
			if ok {
				return "connected"
			}
			return "unavailable"
		}

		overall := "ok"
		code := http.StatusOK
		if !pgOK || !redisOK || !esOK || !kafkaOK {
			overall = "degraded"
			code = http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":        overall,
			"database":      statusStr(pgOK),
			"redis":         statusStr(redisOK),
			"elasticsearch": statusStr(esOK),
			"kafka":         statusStr(kafkaOK),
			"time":          time.Now().UTC().Format(time.RFC3339),
		})
	})

	mux.Handle("/graphql", gqlHandler)

	mux.HandleFunc("/api/webhooks/payment", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		log.Printf("[WEBHOOK] payment signature=%s", r.Header.Get("Stripe-Signature"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"received": true}`))
	})

	jwtSecret := os.Getenv("JWT_SECRET")
	pipeline := middleware.Chain(
		middleware.RequestID(),
		middleware.Logger(),
		middleware.Recovery(),
		middleware.CORS([]string{"*"}),
		middleware.RateLimiter(redisClient.Client, 600),
		middleware.AuthContextExtract(jwtSecret),
	)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      pipeline(mux),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Printf("listening on http://localhost:%s (graphql=/graphql, health=/healthz)", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server listen error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("shutting down server...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	invSvc.Stop()
	outboxWorker.Stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
	log.Println("server stopped")
}
