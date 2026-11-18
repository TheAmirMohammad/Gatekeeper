package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/accounting"
	"github.com/gatekeeper/gatekeeper/internal/admin"
	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/breaker"
	"github.com/gatekeeper/gatekeeper/internal/budget"
	"github.com/gatekeeper/gatekeeper/internal/cache"
	"github.com/gatekeeper/gatekeeper/internal/filters"
	"github.com/gatekeeper/gatekeeper/internal/gateway"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/anthropic"
	"github.com/gatekeeper/gatekeeper/internal/provider/gemini"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
	"github.com/gatekeeper/gatekeeper/internal/provider/ollama"
	"github.com/gatekeeper/gatekeeper/internal/provider/openaicompat"
	"github.com/gatekeeper/gatekeeper/internal/ratelimit"
	"github.com/gatekeeper/gatekeeper/internal/router"
	"github.com/gatekeeper/gatekeeper/web"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	adminToken := os.Getenv("ADMIN_TOKEN")
	if adminToken == "" {
		log.Fatal("ADMIN_TOKEN must be set")
	}

	dbURL := os.Getenv("DATABASE_URL")
	redisURL := os.Getenv("REDIS_URL")
	mockURL := os.Getenv("MOCK_URL")
	if mockURL == "" {
		mockURL = "http://localhost:8081"
	}

	log.Printf("[Gatekeeper] Starting LLM Gateway on port %s...", port)

	// 1. Connect Postgres
	var pool *pgxpool.Pool
	var authRepo auth.Repository
	if dbURL != "" {
		var err error
		pool, err = pgxpool.New(context.Background(), dbURL)
		if err != nil {
			log.Printf("[Gatekeeper] Warning: Postgres connection failed (%v). Using memory repository.", err)
			authRepo = auth.NewMemoryRepository()
		} else {
			log.Println("[Gatekeeper] Connected to PostgreSQL.")
			authRepo = auth.NewPostgresRepository(pool)
		}
	} else {
		log.Println("[Gatekeeper] DATABASE_URL unset. Using memory repository.")
		authRepo = auth.NewMemoryRepository()
	}

	// Bootstrap default demo tenant
	demoTenantID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	demoTenant := &auth.Tenant{
		ID:        demoTenantID,
		Name:      "Default Demo Tenant",
		Status:    "active",
		CreatedAt: time.Now(),
		Policy:    auth.DefaultPolicy(),
	}
	_ = authRepo.CreateTenant(context.Background(), demoTenant)
	demoKey := &auth.APIKey{
		ID:        uuid.MustParse("00000000-0000-0000-0000-000000000002"),
		TenantID:  demoTenantID,
		Prefix:    "mock",
		KeyHash:   auth.HashKey("gk_mock_testkey1234567890"),
		Label:     "Demo Key",
		CreatedAt: time.Now(),
	}
	_ = authRepo.CreateAPIKey(context.Background(), demoKey)

	// 2. Connect Redis
	var rdb *redis.Client
	var cb breaker.CircuitBreaker
	var limiter ratelimit.Limiter
	var budgetMgr budget.Manager
	var cCache cache.Cache

	if redisURL != "" {
		opt, err := redis.ParseURL(redisURL)
		if err == nil {
			rdb = redis.NewClient(opt)
			if err := rdb.Ping(context.Background()).Err(); err == nil {
				log.Println("[Gatekeeper] Connected to Redis cluster.")
				cb = breaker.NewRedisBreaker(rdb, 3, 15*time.Second)
				limiter = ratelimit.NewRedisLimiter(rdb)
				budgetMgr = budget.NewRedisManager(rdb)
				cCache = cache.NewRedisCache(rdb)
			}
		}
	}

	if rdb == nil {
		log.Println("[Gatekeeper] REDIS_URL unset or unreachable. Using in-memory state managers.")
		cb = breaker.NewMemoryBreaker(3, 15*time.Second)
		limiter = ratelimit.NewMemoryLimiter()
		budgetMgr = budget.NewMemoryManager()
		cCache = cache.NewMemoryCache()
	}

	// 3. Register upstream providers
	httpClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 20,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	mockP := openaicompat.New("mock", mockURL, "", httpClient)
	inMemMock := mock.New("mock-internal")
	anthropicP := anthropic.New("anthropic", os.Getenv("ANTHROPIC_BASE_URL"), os.Getenv("ANTHROPIC_API_KEY"), httpClient)
	geminiP := gemini.New("gemini", os.Getenv("GEMINI_BASE_URL"), os.Getenv("GEMINI_API_KEY"), httpClient)
	ollamaP := ollama.New("ollama", os.Getenv("OLLAMA_BASE_URL"), httpClient)

	providers := map[string]provider.Provider{
		"mock":          mockP,
		"mock-internal": inMemMock,
		"anthropic":     anthropicP,
		"gemini":        geminiP,
		"ollama":        ollamaP,
	}

	// 4. Initialize Router & Accounting Ledger
	rEngine := router.NewRouter(providers, cb)
	ledger := accounting.NewAsyncLedger(pool, rdb, 2000, 50, 200*time.Millisecond)
	authCache := auth.NewCache(60 * time.Second)
	pricing := accounting.NewPricingTable()

	// 5. Initialize Server with Dependency Inversion (SOLID)
	deps := gateway.Dependencies{
		Router:         rEngine,
		Limiter:        limiter,
		Budget:         budgetMgr,
		Cache:          cCache,
		Ledger:         ledger,
		Pricing:        pricing,
		AuthMiddleware: auth.Middleware(authRepo, authCache),
		RequestFilters: []filters.RequestFilter{
			filters.NewBlocklistFilter([]string{"malicious_drop_table"}),
		},
	}
	srv := gateway.NewServerWithDeps(gateway.Config{MaxBodyBytes: 4 << 20}, deps, providers, mockP)
	engine := srv.Engine()

	// Mount Metrics
	engine.GET("/metrics", gin.WrapH(promhttp.Handler()))

	// Mount Dashboard
	htmlBytes, _ := web.DistFS.ReadFile("index.html")
	engine.GET("/", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", htmlBytes)
	})
	engine.GET("/dashboard", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", htmlBytes)
	})

	// Mount Admin API
	adminSrv := admin.NewServer(adminToken, authRepo, ledger, cb, providers)
	adminGroup := engine.Group("/admin")
	adminSrv.RegisterRoutes(adminGroup)

	httpServer := &http.Server{
		Addr:         ":" + port,
		Handler:      engine,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // No write timeout for streaming SSE connections!
	}

	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[Gatekeeper] Server error: %v", err)
		}
	}()

	log.Printf("[Gatekeeper] Gateway ready and accepting requests at http://localhost:%s", port)

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("[Gatekeeper] Shutting down gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_ = httpServer.Shutdown(ctx)
	_ = ledger.Close()
	if pool != nil {
		pool.Close()
	}
	log.Println("[Gatekeeper] Server stopped.")
}
