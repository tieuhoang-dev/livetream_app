package middlewares

import (
	"math"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

var bucketScript = redis.NewScript(`
    local capacity = tonumber(ARGV[1])
    local rate = tonumber(ARGV[2])

    local time = redis.call("TIME")
    local now = time[1] * 1000 + math.floor(time[2] / 1000)

    local data = redis.call(
        "HMGET", KEYS[1], "tokens", "last_refill"
    )

    local tokens = tonumber(data[1]) or capacity
    local last = tonumber(data[2]) or now

    local elapsed = math.max(0, now - last) / 1000

    tokens = math.min(capacity, tokens + elapsed * rate)

    local allowed = 0

    if tokens >= 1 then
        tokens = tokens - 1
        allowed = 1
    end

    redis.call("HSET", KEYS[1],
        "tokens", tokens,
        "last_refill", now
    )

    redis.call("PEXPIRE", KEYS[1],
        math.ceil(capacity / rate * 1000)
    )

    return allowed
`)

func RateLimit(
	rdb *redis.Client,
	scope string,
	capacity int,
	rate float64,
	identifier func(*gin.Context) string,
) gin.HandlerFunc {

	if capacity < 1 || rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		panic("Invalid rate limit configuration")
	}

	return func(c *gin.Context) {
		id := identifier(c)

		if id == "" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}

		if rdb == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"message": "Service unavailable"})
			return
		}

		key := "rate_limit:" + scope + ":" + id

		allowed, err := bucketScript.Run(
			c.Request.Context(),
			rdb,
			[]string{key},
			capacity,
			rate,
		).Int()

		if err != nil {
			c.AbortWithStatusJSON(503, gin.H{
				"message": "Service unavailable",
			})
			return
		}

		if allowed == 0 {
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
