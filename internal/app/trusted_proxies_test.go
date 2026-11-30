package app

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestTrustedProxyClientIP(t *testing.T) {
	cases := []struct {
		name, proxies, remote, forwarded, realIP, want string
	}{
		{name: "direct ignores spoofed headers", remote: "198.51.100.20:1234", forwarded: "203.0.113.9", realIP: "203.0.113.8", want: "198.51.100.20"},
		{name: "direct IPv6", remote: "[2001:db8::2]:1234", forwarded: "203.0.113.9", want: "2001:db8::2"},
		{name: "trusted proxy", proxies: "10.0.0.2", remote: "10.0.0.2:1234", forwarded: "203.0.113.9", want: "203.0.113.9"},
		{name: "untrusted peer", proxies: "10.0.0.2", remote: "198.51.100.20:1234", forwarded: "203.0.113.9", want: "198.51.100.20"},
		{name: "trusted chain ignores injected leftmost", proxies: "10.0.0.0/24, 2001:db8:1::/64", remote: "10.0.0.2:1234", forwarded: "192.0.2.99, 203.0.113.9, 2001:db8:1::2", want: "203.0.113.9"},
		{name: "ignore alternate header", proxies: "10.0.0.2", remote: "10.0.0.2:1234", realIP: "203.0.113.9", want: "10.0.0.2"},
		{name: "malformed forwarded header", proxies: "10.0.0.2", remote: "10.0.0.2:1234", forwarded: "invalid", want: "10.0.0.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			if err := configureTrustedProxies(router, tc.proxies); err != nil {
				t.Fatal(err)
			}
			router.GET("/", func(c *gin.Context) { c.String(200, c.ClientIP()) })
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Forwarded-For", tc.forwarded)
			req.Header.Set("X-Real-IP", tc.realIP)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != 200 || rec.Body.String() != tc.want {
				t.Fatalf("got %d %q, want 200 %q", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestTrustedProxyInvalidConfig(t *testing.T) {
	for _, raw := range []string{"not-an-ip", "0.0.0.0/0", "::/0", "10.0.0.2,", "10.0.0.0/99"} {
		t.Run(raw, func(t *testing.T) {
			if err := configureTrustedProxies(gin.New(), raw); err == nil {
				t.Fatal("invalid trusted proxy configuration accepted")
			}
		})
	}
}
