package shipping

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"livesteam_app/internal/models"
	carrier "livesteam_app/internal/platform/shipping"
)

// TestNominatimContract performs real reverse-geocode lookups (respecting the
// 1 req/s rate gate and identified User-Agent) and, when TEST_GHN_TOKEN /
// TEST_GHN_SHOP_ID are also provided, verifies that every GPS-resolved address
// maps to a valid GHN route and produces a real GHN shipping fee quote.
func TestNominatimContract(t *testing.T) {
	if os.Getenv("TEST_GEOCODING_LIVE") != "1" {
		t.Skip("set TEST_GEOCODING_LIVE=1 to call the real reverse geocoder")
	}

	ghnToken := strings.TrimSpace(os.Getenv("TEST_GHN_TOKEN"))
	ghnShop := strings.TrimSpace(os.Getenv("TEST_GHN_SHOP_ID"))
	ghnConfigured := ghnToken != "" && ghnShop != ""
	if ghnConfigured {
		t.Setenv("GHN_TOKEN", ghnToken)
		t.Setenv("GHN_SHOP_ID", ghnShop)
		env := strings.TrimSpace(os.Getenv("TEST_GHN_ENV"))
		if env == "" {
			env = "staging"
		}
		t.Setenv("GHN_ENV", env)
	}

	g := &reverseGeocoder{client: &http.Client{Timeout: 15 * time.Second}, gate: make(chan struct{}, 1), cache: make(map[string]cachedLocation)}
	points := []struct {
		name     string
		lat, lon float64
		wantProv string
	}{
		{"Hoan Kiem HN", 21.028511, 105.852180, "1"},
		{"Cau Giay HN", 21.036237, 105.790583, "1"},
		{"Phuong Sai Gon Q1 HCMC", 10.776889, 106.700806, "79"},
		{"An Khanh Thu Duc HCMC", 10.804200, 106.731700, "79"},
		{"Di An Binh Duong -> HCMC", 10.906800, 106.769400, "79"},
		{"Hai Chau Da Nang", 16.067800, 108.220800, "48"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	var resolved []models.DeliveryAddress
	for _, pt := range points {
		loc, err := g.lookup(ctx, pt.lat, pt.lon)
		if err != nil {
			t.Fatalf("%s lookup failed: %v", pt.name, err)
		}
		addr := matchGeocodedArea(ctx, loc)
		if addr.ProvinceCode != pt.wantProv || addr.Ward == "" || addr.AddressLine == "" {
			t.Fatalf("%s incomplete human address: %+v", pt.name, addr)
		}
		t.Logf("[%s] province=%s (%s) ward=%q line=%q carrier=(%d, %d, %q)",
			pt.name, addr.ProvinceName, addr.ProvinceCode, addr.Ward, addr.AddressLine,
			addr.CarrierProvinceID, addr.CarrierDistrictID, addr.CarrierWardCode)

		if ghnConfigured {
			if addr.CarrierProvinceID <= 0 || addr.CarrierDistrictID <= 0 || addr.CarrierWardCode == "" {
				t.Fatalf("%s missing GHN carrier route fields: %+v", pt.name, addr)
			}
			provider, err := carrier.Default()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := CarrierRoute(ctx, provider, addr, false); err != nil {
				t.Fatalf("%s rejected by CarrierRoute: %v (%+v)", pt.name, err, addr)
			}
		}
		resolved = append(resolved, addr)
	}

	if ghnConfigured && len(resolved) >= 3 {
		provider, err := carrier.Default()
		if err != nil {
			t.Fatal(err)
		}
		from, err := CarrierRoute(ctx, provider, resolved[0], true)
		if err != nil {
			t.Fatalf("pickup GPS route failed: %v", err)
		}
		to, err := CarrierRoute(ctx, provider, resolved[2], false)
		if err != nil {
			t.Fatalf("delivery GPS route failed: %v", err)
		}
		fee, err := provider.Quote(ctx, carrier.QuoteRequest{
			From:          from,
			To:            to,
			Parcel:        carrier.Parcel{WeightGrams: 500, LengthCM: 20, WidthCM: 15, HeightCM: 10},
			DeclaredValue: 250000,
		})
		if err != nil || fee.Total <= 0 {
			t.Fatalf("GHN quote from GPS origin to GPS destination failed: fee=%+v err=%v", fee, err)
		}
		t.Logf("End-to-end GPS->GHN quote (%s -> %s): total=%d VND", resolved[0].Ward, resolved[2].Ward, fee.Total)
	}
}
