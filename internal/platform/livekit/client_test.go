package livekit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestPublisherPresence(t *testing.T) {
	for _, tc := range []struct {
		name, response   string
		status           int
		present, failure bool
	}{
		{"camera", `{"participants":[{"identity":"seller-owner","state":"ACTIVE","tracks":[{"source":"CAMERA","muted":true}]}]}`, 200, true, false},
		{"microphone numeric enum", `{"participants":[{"identity":"seller-owner","state":2,"tracks":[{"source":2}]}]}`, 200, true, false},
		{"viewer cannot renew", `{"participants":[{"identity":"viewer-owner","state":"ACTIVE","tracks":[{"source":"CAMERA"}]}]}`, 200, false, false},
		{"unpublished", `{"participants":[{"identity":"seller-owner","state":"ACTIVE","tracks":[]}]}`, 200, false, false},
		{"joining", `{"participants":[{"identity":"seller-owner","state":"JOINING","tracks":[{"source":"CAMERA"}]}]}`, 200, false, false},
		{"unsupported screen", `{"participants":[{"identity":"seller-owner","state":"ACTIVE","tracks":[{"source":"SCREEN_SHARE"}]}]}`, 200, false, false},
		{"missing room", `{}`, 404, false, false},
		{"outage", `{}`, 503, false, true},
		{"invalid payload", `oops`, 200, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/twirp/livekit.RoomService/ListParticipants" {
					t.Error("unexpected control request")
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.response))
			}))
			defer server.Close()
			t.Setenv("LIVEKIT_URL", "wss://fixture.invalid")
			t.Setenv("LIVEKIT_API_URL", server.URL)
			t.Setenv("LIVEKIT_API_KEY", "test-key")
			t.Setenv("LIVEKIT_API_SECRET", "test-secret")
			present, err := IsPublisherPresent(context.Background(), "live", "owner")
			if present != tc.present || (err != nil) != tc.failure {
				t.Fatalf("present=%v err=%v", present, err)
			}
		})
	}
}

func TestLoadConfigAllowsValidCloudOriginsAndBlocksUnsafeURLs(t *testing.T) {
	for _, tc := range []struct {
		name, wsURL, apiURL, key, secret string
		wantWS, wantAPI                  string
		ok                               bool
	}{
		{
			name:   "cloud wss derives https",
			wsURL:  "wss://demo-project.livekit.cloud",
			key:    "APIkey123",
			secret: "secret-456",
			wantWS: "wss://demo-project.livekit.cloud", wantAPI: "https://demo-project.livekit.cloud",
			ok: true,
		},
		{
			name:   "dotenv whitespace trailing slash and uppercase scheme are normalized",
			wsURL:  "  WSS://demo-project.livekit.cloud/ \r\n",
			key:    " APIkey123 \r",
			secret: " secret-456 \n",
			wantWS: "wss://demo-project.livekit.cloud", wantAPI: "https://demo-project.livekit.cloud",
			ok: true,
		},
		{
			name:   "plain ws with custom port derives http",
			wsURL:  "ws://127.0.0.1:7880/",
			key:    "devkey",
			secret: "secret",
			wantWS: "ws://127.0.0.1:7880", wantAPI: "http://127.0.0.1:7880",
			ok: true,
		},
		{
			name:   "explicit control plane API origin",
			wsURL:  "wss://edge.livekit.cloud",
			apiURL: " https://api.livekit.cloud/ ",
			key:    "APIkey123",
			secret: "secret-456",
			wantWS: "wss://edge.livekit.cloud", wantAPI: "https://api.livekit.cloud",
			ok: true,
		},
		{name: "rejects http scheme in LIVEKIT_URL", wsURL: "https://demo.livekit.cloud", key: "k", secret: "s"},
		{name: "rejects path in LIVEKIT_URL", wsURL: "wss://demo.livekit.cloud/twirp", key: "k", secret: "s"},
		{name: "rejects query in LIVEKIT_URL", wsURL: "wss://demo.livekit.cloud?room=1", key: "k", secret: "s"},
		{name: "rejects fragment in LIVEKIT_URL", wsURL: "wss://demo.livekit.cloud#frag", key: "k", secret: "s"},
		{name: "rejects userinfo credentials in URL", wsURL: "wss://user:pass@demo.livekit.cloud", key: "k", secret: "s"},
		{name: "rejects non-http LIVEKIT_API_URL", wsURL: "wss://demo.livekit.cloud", apiURL: "wss://demo.livekit.cloud", key: "k", secret: "s"},
		{name: "rejects path in LIVEKIT_API_URL", wsURL: "wss://demo.livekit.cloud", apiURL: "https://demo.livekit.cloud/v1", key: "k", secret: "s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LIVEKIT_URL", tc.wsURL)
			t.Setenv("LIVEKIT_API_URL", tc.apiURL)
			t.Setenv("LIVEKIT_API_KEY", tc.key)
			t.Setenv("LIVEKIT_API_SECRET", tc.secret)
			cfg, err := LoadConfig()
			if tc.ok {
				if err != nil || cfg.URL != tc.wantWS || cfg.APIURL != tc.wantAPI || cfg.Key != strings.TrimSpace(tc.key) || cfg.Secret != strings.TrimSpace(tc.secret) {
					t.Fatalf("unexpected settings: %+v err=%v", cfg, err)
				}
			} else if err == nil {
				t.Fatalf("expected invalid origin error, got %+v", cfg)
			}
		})
	}

	t.Setenv("LIVEKIT_URL", "   ")
	t.Setenv("LIVEKIT_API_URL", "\r\n")
	t.Setenv("LIVEKIT_API_KEY", "")
	t.Setenv("LIVEKIT_API_SECRET", "  ")
	if !IsUnconfigured() {
		t.Fatal("whitespace-only LiveKit env must be treated as unconfigured")
	}
	if err := DeleteRoom("live-unconfigured"); err != nil {
		t.Fatalf("unconfigured DeleteRoom must no-op, got %v", err)
	}
}

func TestDeleteRoomTwirpJWTAndRedirectGuard(t *testing.T) {
	const (
		apiKey    = "APItestKey99"
		apiSecret = "super-secret-livekit-signing-key"
	)

	t.Run("200 and lazy-room 404 succeed with valid HS256 roomCreate grant", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusNotFound} {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/twirp/livekit.RoomService/DeleteRoom" {
					t.Errorf("unexpected path/method: %s %s", r.Method, r.URL.Path)
				}
				if ct := r.Header.Get("Content-Type"); ct != "application/json" {
					t.Errorf("unexpected Content-Type: %s", ct)
				}
				authHeader := r.Header.Get("Authorization")
				if !strings.HasPrefix(authHeader, "Bearer ") {
					t.Fatalf("missing Bearer token: %q", authHeader)
				}
				claims := jwt.MapClaims{}
				parsed, err := jwt.ParseWithClaims(strings.TrimPrefix(authHeader, "Bearer "), claims, func(tok *jwt.Token) (any, error) {
					if tok.Method != jwt.SigningMethodHS256 {
						t.Fatalf("unexpected signing method: %v", tok.Header["alg"])
					}
					return []byte(apiSecret), nil
				})
				if err != nil || !parsed.Valid || claims["iss"] != apiKey {
					t.Fatalf("invalid LiveKit JWT: valid=%v iss=%v err=%v", parsed != nil && parsed.Valid, claims["iss"], err)
				}
				video, _ := claims["video"].(map[string]any)
				if video["roomCreate"] != true {
					t.Fatalf("missing roomCreate grant: %+v", video)
				}
				var payload map[string]string
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["room"] != "livemart-room-42" {
					t.Fatalf("wrong room payload: %+v err=%v", payload, err)
				}
				w.WriteHeader(status)
				w.Write([]byte(`{}`))
			}))
			defer server.Close()

			t.Setenv("LIVEKIT_URL", " wss://cloud.fixture.invalid/ ")
			t.Setenv("LIVEKIT_API_URL", server.URL)
			t.Setenv("LIVEKIT_API_KEY", " "+apiKey+" ")
			t.Setenv("LIVEKIT_API_SECRET", " "+apiSecret+"\r")
			if err := DeleteRoom("room-42"); err != nil {
				t.Fatalf("status %d should succeed, got %v", status, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected 1 call, got %d", calls.Load())
			}
		}
	})

	t.Run("redirect guard refuses to follow 307 or leak bearer token", func(t *testing.T) {
		var redirected atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirected.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/twirp/livekit.RoomService/DeleteRoom", http.StatusTemporaryRedirect)
		}))
		defer redirector.Close()

		t.Setenv("LIVEKIT_URL", "wss://cloud.fixture.invalid")
		t.Setenv("LIVEKIT_API_URL", redirector.URL)
		t.Setenv("LIVEKIT_API_KEY", apiKey)
		t.Setenv("LIVEKIT_API_SECRET", apiSecret)

		if err := DeleteRoom("room-redirect"); err == nil {
			t.Fatal("expected redirect response to fail rather than follow")
		}
		if redirected.Load() != 0 {
			t.Fatal("httpClient followed redirect and leaked control request")
		}
	})
}
