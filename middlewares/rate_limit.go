package middlewares

import (
	"livesteam_app/internal/audit"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/ratelimit"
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
			audit.Record(audit.DependencyUnavailable,AuditFields(c,scope,503));MarkSecurityAudit(c)
			c.AbortWithStatusJSON(503, gin.H{
				"message": "Service unavailable",
			})
			return
		}

		if !allowed {
			audit.Record(audit.RateLimit,AuditFields(c,scope,429));MarkSecurityAudit(c)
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
