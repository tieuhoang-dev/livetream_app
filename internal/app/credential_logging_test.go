package app

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
)

func TestCredentialLogging(t *testing.T) {
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	oldWriter, oldErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	oldRedis, oldHub := config.RedisClient, config.Realtime
	rdb := testsupport.RateLimitRedis(func(string) int64 { return 1 })
	var logs bytes.Buffer
	gin.DefaultWriter, gin.DefaultErrorWriter = &logs, &logs
	config.RedisClient = rdb
	t.Cleanup(func() {
		if config.Realtime != nil && config.Realtime != oldHub { config.Realtime.Close() }
		config.RedisClient, config.Realtime = oldRedis, oldHub
		gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter
		rdb.Close()
	})
	r, err := newRouter()
	if err != nil { t.Fatal(err) }
	r.GET("/log-test", func(c *gin.Context) { panic("secret-panic-marker") })
	req := httptest.NewRequest("GET", "/log-test?token=secret-query-marker", nil)
	req.Header.Set("Authorization", "Bearer secret-auth-marker")
	req.Header.Set("Cookie", "session=secret-cookie-marker")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 500 { t.Fatalf("recovery returned %d", rec.Code) }
	for _, value := range []string{"secret-query-marker", "secret-auth-marker", "secret-cookie-marker", "secret-panic-marker"} {
		if strings.Contains(logs.String(), value) || strings.Contains(rec.Body.String(), value) {
			t.Fatal("sensitive request or panic content exposed")
		}
	}
}
