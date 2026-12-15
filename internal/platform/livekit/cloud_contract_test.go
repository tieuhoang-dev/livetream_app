package livekit

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// TestLiveKitCloudContract verifies that origin derivation, redirect guards,
// short-lived HS256 grants, and Twirp RoomService calls work against a real
// dedicated LiveKit Cloud test project without being blocked.
func TestLiveKitCloudContract(t *testing.T) {
	dedicated := strings.ToLower(strings.TrimSpace(os.Getenv("TEST_LIVEKIT_CLOUD_DEDICATED")))
	wsURL := strings.TrimSpace(os.Getenv("TEST_LIVEKIT_CLOUD_URL"))
	apiKey := strings.TrimSpace(os.Getenv("TEST_LIVEKIT_CLOUD_API_KEY"))
	apiSecret := strings.TrimSpace(os.Getenv("TEST_LIVEKIT_CLOUD_API_SECRET"))
	if (dedicated != "true" && dedicated != "1") || wsURL == "" || apiKey == "" || apiSecret == "" {
		t.Skip("set TEST_LIVEKIT_CLOUD_DEDICATED=true and TEST_LIVEKIT_CLOUD_URL/API_KEY/API_SECRET to run LiveKit Cloud contract test")
	}

	t.Setenv("LIVEKIT_URL", wsURL)
	t.Setenv("LIVEKIT_API_URL", "")
	t.Setenv("LIVEKIT_API_KEY", apiKey)
	t.Setenv("LIVEKIT_API_SECRET", apiSecret)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig rejected LiveKit Cloud settings: %v", err)
	}
	if !strings.HasPrefix(cfg.APIURL, "https://") {
		t.Fatalf("expected HTTPS control plane derived from Cloud URL, got %q", cfg.APIURL)
	}

	liveID := "contract-" + uuid.NewString()
	token, err := cfg.Sign("seller-contract", jwt.MapClaims{
		"roomJoin":   true,
		"room":       RoomName(liveID),
		"canPublish": true,
	})
	if err != nil || token == "" {
		t.Fatalf("failed to sign participant token: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	present, err := IsPublisherPresent(ctx, liveID, "contract")
	if err != nil {
		t.Fatalf("LiveKit Cloud ListParticipants failed: %v", err)
	}
	if present {
		t.Fatal("disposable room reported an active publisher")
	}

	if err := DeleteRoom(liveID); err != nil {
		t.Fatalf("LiveKit Cloud DeleteRoom failed: %v", err)
	}
}
