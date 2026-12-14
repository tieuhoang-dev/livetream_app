package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/testsupport"
)

func TestWSMessageRateLimit(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	rdb := testsupport.RateLimitRedis(func(key string) int64 {
		mu.Lock()
		defer mu.Unlock()
		counts[key]++
		if strings.HasPrefix(key, "rate_limit:ws_chat:") && counts[key] > 1 {
			return 0
		}
		if strings.HasPrefix(key, "rate_limit:ws_auth_ip:") && counts[key] > 3 {
			return 0
		}
		return 1
	})
	defer rdb.Close()
	var dispatched, authenticated atomic.Int64
	hub := realtime.NewWithLimiter(func(ctx context.Context, token string) (realtime.Identity, error) {
		authenticated.Add(1)
		return realtime.Identity{ID: token, ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, messageLimiter(rdb))
	defer hub.Close()
	hub.Register("chat.send", func(context.Context, *realtime.Client, realtime.Request) (any, error) {
		dispatched.Add(1)
		return nil, nil
	})
	server := httptest.NewServer(hub)
	defer server.Close()
	dial := func() *gorilla.Conn {
		t.Helper()
		conn, _, err := gorilla.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	seq := 0
	command := func(conn *gorilla.Conn, kind, token string, want int) {
		t.Helper()
		seq++
		id := fmt.Sprint(seq)
		payload, _ := json.Marshal(map[string]string{"token": token})
		if err := conn.WriteJSON(realtime.Request{Type: kind, RequestID: id, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		var packet realtime.Packet
		if err := conn.ReadJSON(&packet); err != nil {
			t.Fatal(err)
		}
		if packet.RequestID != id || packet.Status != want {
			t.Fatalf("command=%s reply=%+v want status=%d", kind, packet, want)
		}
	}
	first, second, other, guest := dial(), dial(), dial(), dial()
	command(first, "authenticate", "user-one", 0)
	command(second, "authenticate", "user-one", 0)
	command(other, "authenticate", "user-two", 0)
	command(guest, "authenticate", "user-three", 429)
	if authenticated.Load() != 3 {
		t.Fatal("over-quota authenticate reached account authentication")
	}
	command(first, "chat.send", "", 0)
	command(second, "chat.send", "", 429)
	command(other, "chat.send", "", 0)
	command(other, "arbitrary.command", "", 400)
	if dispatched.Load() != 2 {
		t.Fatal("over-quota message reached handler")
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["rate_limit:ws_chat:user-one"] != 2 || counts["rate_limit:ws_chat:user-two"] != 1 {
		t.Fatalf("unexpected user buckets: %v", counts)
	}
	if counts["rate_limit:ws_auth_ip:127.0.0.1"] != 4 {
		t.Fatalf("authentication quota not shared by IP: %v", counts)
	}
	for key := range counts {
		if strings.Contains(key, "arbitrary.command") {
			t.Fatal("untrusted command created a Redis bucket")
		}
	}
}

func TestWSRateLimitUnavailable(t *testing.T) {
	err := messageLimiter(nil)(context.Background(), "127.0.0.1", realtime.Identity{}, "authenticate")
	e, ok := err.(*realtime.Error)
	if !ok || e.Status != 503 {
		t.Fatalf("Redis unavailable must fail closed: %v", err)
	}
}

func TestWSSharedOperationPolicies(t *testing.T) {
	for command, scope := range map[string]string{"live.media": "live_media", "shipping.quote": "order_quote"} {
		p, ok := commandPolicy(command)
		if !ok || p.scope != scope || p.capacity != 5 || p.rate != 1 {
			t.Fatalf("unexpected shared policy for %s: %+v", command, p)
		}
	}
}
