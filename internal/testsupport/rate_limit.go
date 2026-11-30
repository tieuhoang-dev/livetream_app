// Package testsupport provides isolated fixtures for tests, not production wiring.
package testsupport

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// RateLimitRedis stubs script results and session notification Publish only. It does not test Lua or event delivery.
func RateLimitRedis(allow func(string) int64) *redis.Client {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1})
	client.AddHook(rateLimitHook{allow: allow})
	return client
}

type rateLimitHook struct{ allow func(string) int64 }

func (h rateLimitHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h rateLimitHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h rateLimitHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name()=="publish" && len(cmd.Args())==3 && fmt.Sprint(cmd.Args()[1])=="auth:session:revoked" {
			if result,ok:=cmd.(*redis.IntCmd);ok{result.SetVal(0);return nil}
		}
		if cmd.Name() != "evalsha" && cmd.Name() != "eval" {
			return next(ctx, cmd)
		}
		args := cmd.Args()
		result, ok := cmd.(*redis.Cmd)
		if !ok || len(args) < 4 {
			return fmt.Errorf("unexpected rate limit Redis command")
		}
		result.SetVal(h.allow(fmt.Sprint(args[3])))
		return nil
	}
}
