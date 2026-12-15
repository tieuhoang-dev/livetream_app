package shipping

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestNominatimContract performs one real reverse-geocode request (within the
// public Nominatim usage policy: identified User-Agent, single request).
func TestNominatimContract(t *testing.T) {
	if os.Getenv("TEST_GEOCODING_LIVE") != "1" {
		t.Skip("set TEST_GEOCODING_LIVE=1 to call the real reverse geocoder")
	}
	g := &reverseGeocoder{client: &http.Client{Timeout: 15 * time.Second}, gate: make(chan struct{}, 1), cache: make(map[string]cachedLocation)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Hồ Hoàn Kiếm, Hà Nội.
	address, err := g.lookup(ctx, 21.028511, 105.852180)
	if err != nil {
		t.Fatalf("real geocoder response was rejected: %v", err)
	}
	if address.ProvinceCode != "1" {
		t.Fatalf("expected Hà Nội, got %+v", address.DeliveryAddress)
	}
	t.Logf("resolved: province=%s ward=%q line=%q districtHints=%v", address.ProvinceName, address.Ward, address.AddressLine, address.districtHints)
}
