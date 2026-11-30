// Package ratelimit implements the shared Redis token bucket.
package ratelimit

import (
	"context"
	"errors"
	"math"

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

func Valid(capacity int, rate float64) bool {
	return capacity >= 1 && rate > 0 && !math.IsNaN(rate) && !math.IsInf(rate, 0)
}

// Allow uses the same key format for HTTP and WebSocket buckets.
func Allow(ctx context.Context, rdb *redis.Client, scope, id string, capacity int, rate float64) (bool, error) {
	if rdb == nil || scope == "" || id == "" || !Valid(capacity, rate) {
		return false, errors.New("rate limiter unavailable or invalid configuration")
	}
	key := "rate_limit:" + scope + ":" + id
	result, err := bucketScript.Run(ctx, rdb, []string{key}, capacity, rate).Int()
	return result == 1, err
}
