package app

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/testsupport"
)

func defaultRateEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{"API_RATE_IP_CAPACITY", "API_RATE_IP_RATE", "API_RATE_GLOBAL_CAPACITY", "API_RATE_GLOBAL_RATE", "TRUSTED_PROXIES"} {
		t.Setenv(key, "")
	}
}

func TestAPIRateLimitCoverage(t *testing.T) {
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	var calls []string
	rejectIP := false
	oldRedis, oldHub := database.RedisClient, realtime.Bus
	rdb := testsupport.RateLimitRedis(func(key string) int64 {
		calls = append(calls, key)
		if strings.HasPrefix(key, "rate_limit:api_ip:") && !rejectIP {
			return 1
		}
		return 0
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
	param := regexp.MustCompile(`:[^/]+`)
	count := 0
	for _, route := range router.Routes() {
		if !strings.HasPrefix(route.Path, "/api/") {
			continue
		}
		count++
		calls = nil
		req := httptest.NewRequest(route.Method, param.ReplaceAllString(route.Path, "00000000-0000-4000-8000-000000000001"), nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 429 || len(calls) != 2 || !strings.HasPrefix(calls[0], "rate_limit:api_ip:") || calls[1] != "rate_limit:api_global:all" {
			t.Fatalf("%s %s: status %d, buckets %v", route.Method, route.Path, rec.Code, calls)
		}
	}
	if count == 0 {
		t.Fatal("no API routes tested")
	}
	rejectIP = true
	calls = nil
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/products", nil))
	if rec.Code != 429 || len(calls) != 1 || !strings.HasPrefix(calls[0], "rate_limit:api_ip:") {
		t.Fatalf("IP rejection should not consume global quota: %d %v", rec.Code, calls)
	}
	calls = nil
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/not-an-api", nil))
	if rec.Code != 404 || len(calls) != 0 {
		t.Fatalf("non-API path: %d %v", rec.Code, calls)
	}
}

func TestAPIRatePolicy(t *testing.T) {
	defaultRateEnvironment(t)
	defaults := bucketPolicy{60, 15}
	got, err := readBucketPolicy("API_RATE_IP", defaults)
	if err != nil || got != defaults {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	t.Setenv("API_RATE_IP_CAPACITY", "90")
	t.Setenv("API_RATE_IP_RATE", "2.5")
	got, err = readBucketPolicy("API_RATE_IP", defaults)
	if err != nil || got != (bucketPolicy{90, 2.5}) {
		t.Fatalf("override: %+v %v", got, err)
	}
	for _, value := range []string{"0", "-1", "NaN", "Inf", "invalid"} {
		t.Setenv("API_RATE_IP_RATE", value)
		if _, err := readBucketPolicy("API_RATE_IP", defaults); err == nil {
			t.Fatalf("accepted rate %q", value)
		}
	}
}
