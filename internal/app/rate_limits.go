package app

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/transport/http/middleware"
)

type bucketPolicy struct {
	capacity int
	rate     float64
}

func readBucketPolicy(prefix string, defaults bucketPolicy) (bucketPolicy, error) {
	if raw := strings.TrimSpace(os.Getenv(prefix + "_CAPACITY")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000000 {
			return bucketPolicy{}, fmt.Errorf("%s_CAPACITY must be an integer in [1, 1000000]", prefix)
		}
		defaults.capacity = n
	}
	if raw := strings.TrimSpace(os.Getenv(prefix + "_RATE")); raw != "" {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0.001 || n > 1000000 {
			return bucketPolicy{}, fmt.Errorf("%s_RATE must be a finite number in [0.001, 1000000]", prefix)
		}
		defaults.rate = n
	}
	return defaults, nil
}

// apiOnly leaves static files, test tooling and CORS preflights outside API quotas.
func apiOnly(next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if c.Request.Method == "OPTIONS" || (path != "/api" && !strings.HasPrefix(path, "/api/")) {
			c.Next()
			return
		}
		next(c)
	}
}

func installAPIRateLimits(router *gin.Engine, rdb *redis.Client) error {
	ip, err := readBucketPolicy("API_RATE_IP", bucketPolicy{60, 15})
	if err != nil {
		return err
	}
	global, err := readBucketPolicy("API_RATE_GLOBAL", bucketPolicy{200, 100})
	if err != nil {
		return err
	}
	// Reject a noisy IP before it consumes the shared global budget.
	router.Use(
		apiOnly(middleware.RateLimit(rdb, "api_ip", ip.capacity, ip.rate, middleware.IPIdentifier)),
		apiOnly(middleware.RateLimit(rdb, "api_global", global.capacity, global.rate, func(*gin.Context) string { return "all" })),
	)
	return nil
}
