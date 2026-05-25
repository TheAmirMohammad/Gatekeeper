package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/accounting"
	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/breaker"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func setupAdminTest() (*gin.Engine, *Server, *auth.MemoryRepository, *accounting.AsyncLedger) {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	repo := auth.NewMemoryRepository()
	ledger := accounting.NewAsyncLedger(nil, nil, 100, 10, 50*time.Millisecond)
	cb := breaker.NewMemoryBreaker(3, time.Minute)
	providers := map[string]provider.Provider{
		"mock": mock.New("mock"),
	}

	adminSrv := NewServer("secret-admin-token", repo, ledger, cb, providers)
	adminGroup := r.Group("/admin")
	adminSrv.RegisterRoutes(adminGroup)

	return r, adminSrv, repo, ledger
}

func TestAdminCreateTenantAndKey(t *testing.T) {
	r, _, _, _ := setupAdminTest()

	// 1. Create tenant
	createReq := createTenantReq{Name: "Beta Corp"}
	body, _ := json.Marshal(createReq)

	req := httptest.NewRequest(http.MethodPost, "/admin/tenants", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret-admin-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", w.Code, w.Body.String())
	}

	var tenant auth.Tenant
	_ = json.Unmarshal(w.Body.Bytes(), &tenant)
	if tenant.Name != "Beta Corp" || tenant.ID == uuid.Nil {
		t.Fatalf("unexpected tenant: %+v", tenant)
	}

	// 2. Issue API key
	keyReq := createKeyReq{Prefix: "prod", Label: "api-prod"}
	kBody, _ := json.Marshal(keyReq)

	req2 := httptest.NewRequest(http.MethodPost, "/admin/tenants/"+tenant.ID.String()+"/keys", bytes.NewReader(kBody))
	req2.Header.Set("Authorization", "Bearer secret-admin-token")
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)

	if w2.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", w2.Code, w2.Body.String())
	}

	var keyResp map[string]interface{}
	_ = json.Unmarshal(w2.Body.Bytes(), &keyResp)
	apiKey, ok := keyResp["api_key"].(string)
	if !ok || len(apiKey) < 20 {
		t.Fatalf("expected plaintext api_key in response, got %+v", keyResp)
	}
}

func TestAdminUnauthorizedAccess(t *testing.T) {
	r, _, _, _ := setupAdminTest()

	req := httptest.NewRequest(http.MethodGet, "/admin/providers", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", w.Code)
	}
}

func TestAdminGetUsage(t *testing.T) {
	r, _, _, ledger := setupAdminTest()
	tenantID := uuid.New()

	ledger.Record(context.Background(), accounting.UsageEvent{
		TenantID:     tenantID,
		Provider:     "mock",
		Model:        "mock-echo",
		InputTokens:  100,
		OutputTokens: 200,
		CostMicros:   500,
	})

	req := httptest.NewRequest(http.MethodGet, "/admin/usage?tenant_id="+tenantID.String(), nil)
	req.Header.Set("Authorization", "Bearer secret-admin-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["total_requests"].(float64) < 1 {
		t.Fatalf("expected total_requests >= 1, got %+v", resp)
	}
}
