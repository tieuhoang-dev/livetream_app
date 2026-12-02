package websocket

import (
	"context"
	"net/netip"

	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/ratelimit"
	"livesteam_app/internal/realtime"
)

// Default policy is unchanged; only a separately tagged stress build can substitute it.
var benchmarkMessagePolicy = func(p messagePolicy) messagePolicy { return p }

type messagePolicy struct {
	scope string
	capacity int
	rate float64
}

// Fixed scope names: arbitrary command strings never become Redis keys.
// HTTP and WS equivalents share the same bucket when they represent the same operation.
func commandPolicy(command string) (messagePolicy, bool) {
	switch command {
	case "chat.send":
		return messagePolicy{"ws_chat", 10, 2}, true
	case "comments.send":
		return messagePolicy{"ws_comments", 5, 2}, true
	case "live.create":
		return messagePolicy{"ws_live_create", 2, 0.05}, true
	case "live.media":
		return messagePolicy{"live_media", 5, 1}, true
	case "shipping.quote":
		return messagePolicy{"order_quote", 5, 1}, true
	case "shipping.stations.nearby", "shipping.provinces", "shipping.districts", "shipping.wards":
		return messagePolicy{"ws_shipping", 15, 3}, true
	default:
		return messagePolicy{}, false
	}
}

func messageLimiter(rdb *redis.Client) realtime.MessageLimiter {
	return func(ctx context.Context, ip string, identity realtime.Identity, command string) error {
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return realtime.Fail("service_unavailable", 503)
		}
		ip = addr.Unmap().WithZone("").String()
		check := func(policy messagePolicy, id string) error {
			policy = benchmarkMessagePolicy(policy)
			allowed, err := ratelimit.Allow(ctx, rdb, policy.scope, id, policy.capacity, policy.rate)
			if err != nil {
				return realtime.Fail("service_unavailable", 503)
			}
			if !allowed {
				return realtime.Fail("too_many_requests", 429)
			}
			return nil
		}
		if err := check(messagePolicy{"ws_ip", 120, 30}, ip); err != nil {
			return err
		}
		if command == "authenticate" {
			if err := check(messagePolicy{"ws_auth_ip", 5, 0.2}, ip); err != nil {
				return err
			}
		}
		if identity.ID != "" {
			if err := check(messagePolicy{"ws_user", 40, 10}, identity.ID); err != nil {
				return err
			}
			if policy, ok := commandPolicy(command); ok {
				if err := check(policy, identity.ID); err != nil {
					return err
				}
			}
		}
		return check(messagePolicy{"ws_global", 400, 200}, "all")
	}
}
