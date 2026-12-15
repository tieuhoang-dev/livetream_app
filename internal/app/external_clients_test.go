package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/testsupport"
)

// External callers that never hit the API quota: a browser frontend on any
// origin doing CORS preflight, image fetches from /uploads, and the embedded
// Test Studio. Even when every Redis bucket rejects, these must still work.
func TestExternalClientsBypassAPIGuards(t *testing.T) {
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join("uploads", "products"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("uploads", "products", "p.png"), []byte("\x89PNG\r\n\x1a\nfixture"), 0644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	oldRedis, oldHub := database.RedisClient, realtime.Bus
	rdb := testsupport.RateLimitRedis(func(key string) int64 {
		calls = append(calls, key)
		return 0 // every bucket is exhausted
	})
	database.RedisClient = rdb
	t.Cleanup(func() {
		if realtime.Bus != nil && realtime.Bus != oldHub {
			realtime.Bus.Close()
		}
		database.RedisClient, realtime.Bus = oldRedis, oldHub
		rdb.Close()
	})
	router, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}

	for _, origin := range []string{"https://livemart.vercel.app", "http://localhost:5173", "capacitor://localhost"} {
		calls = nil
		req := httptest.NewRequest(http.MethodOptions, "/api/orders", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		allowHeaders := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
		if rec.Code >= 300 || rec.Header().Get("Access-Control-Allow-Origin") == "" ||
			!strings.Contains(allowHeaders, "authorization") || !strings.Contains(allowHeaders, "content-type") || len(calls) != 0 {
			t.Fatalf("preflight from %s blocked: %d headers=%v buckets=%v", origin, rec.Code, rec.Header(), calls)
		}
	}

	for _, path := range []string{"/uploads/products/p.png", "/teststudio/"} {
		calls = nil
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || len(calls) != 0 {
			t.Fatalf("%s blocked by API guard: %d buckets=%v", path, rec.Code, calls)
		}
	}

	// Sanity check: the same exhausted buckets do reject real API traffic.
	calls = nil
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/products", nil))
	if rec.Code != http.StatusTooManyRequests || len(calls) == 0 {
		t.Fatalf("API guard not active: %d %v", rec.Code, calls)
	}
}
