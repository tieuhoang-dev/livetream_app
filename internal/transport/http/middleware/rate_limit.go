package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/platform/ratelimit"
)

func RateLimit(
	rdb *redis.Client,
	scope string,
	capacity int,
	rate float64,
	identifier func(*gin.Context) string,
) gin.HandlerFunc {
	if !ratelimit.Valid(capacity, rate) {
		panic("Invalid rate limit configuration")
	}

	return func(c *gin.Context) {
		id := identifier(c)
		if id == "" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}

		allowed, err := ratelimit.Allow(c.Request.Context(), rdb, scope, id, capacity, rate)
		if err != nil {
			c.AbortWithStatusJSON(503, gin.H{
				"message": "Service unavailable",
			})
			return
		}

		if !allowed {
			c.AbortWithStatusJSON(429, gin.H{
				"message": "Too many requests",
			})
			return
		}

		c.Next()
	}
}

// IPIdentifier uses the Gin engine trusted-proxy configuration.
func IPIdentifier(c *gin.Context) string { return c.ClientIP() }
