package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
	"livesteam_app/middlewares"
	"livesteam_app/utils"
)

func TestHTTPBodyLimitRoutes(t *testing.T) {
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	oldRedis, oldHub := config.RedisClient, config.Realtime
	rdb := testsupport.RateLimitRedis(func(string) int64 { return 1 })
	config.RedisClient = rdb
	t.Cleanup(func() {
		if config.Realtime != nil && config.Realtime != oldHub {
			config.Realtime.Close()
		}
		config.RedisClient, config.Realtime = oldRedis, oldHub
		rdb.Close()
	})
	router, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		size int64
		chunked bool
		want int
	}{
		{"json length", "/api/users/login", middlewares.MaxAPIBodyBytes+1, false, 413},
		{"json chunked", "/api/users/login", middlewares.MaxAPIBodyBytes+1, true, 413},
		{"protected JSON chunked", "/api/orders", middlewares.MaxAPIBodyBytes+1, true, 413},
		{"products upload length", "/api/products/images", utils.MaxImageRequestBytes+1, false, 413},
		{"avatar upload length", "/api/users/me/avatar", utils.MaxImageRequestBytes+1, false, 413},
		{"upload quota allows larger body", "/api/products/images", middlewares.MaxAPIBodyBytes+1, false, 401},
		{"normal JSON reaches handler", "/api/users/login", 2, false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Repeat([]byte(" "), int(tc.size))
			if tc.size == 2 {
				data = []byte("{}")
			}
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(data))
			req.Header.Set("Content-Type", "application/json")
			if tc.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d, body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
