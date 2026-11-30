package middlewares

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestRedisTokenBucket(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set disposable TEST_REDIS_ADDR")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	scope := "test_" + uuid.NewString()
	key := "rate_limit:" + scope + ":one"
	defer rdb.Del(context.Background(), key)
	r := gin.New()
	r.GET("/", RateLimit(rdb, scope, 2, 0.5, func(*gin.Context) string { return "one" }), func(c *gin.Context) { c.Status(204) })
	send := func() int {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		return rec.Code
	}
	for _, want := range []int{204, 204, 429} {
		if got := send(); got != want {
			t.Fatalf("status %d, want %d", got, want)
		}
	}
	if ttl, err := rdb.PTTL(ctx, key).Result(); err != nil || ttl <= 0 || ttl > 4*time.Second {
		t.Fatalf("unexpected TTL %v, %v", ttl, err)
	}
	time.Sleep(2100 * time.Millisecond)
	if got := send(); got != 204 {
		t.Fatalf("refill status %d, want 204", got)
	}
}
