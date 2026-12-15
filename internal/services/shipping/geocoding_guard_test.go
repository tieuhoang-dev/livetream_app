package shipping

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"livesteam_app/internal/models"
	carrier "livesteam_app/internal/platform/shipping"
)

// Real Nominatim responses for Vietnam often omit "state"/"city" for the new
// 34-province catalog and only carry ISO3166-2-lvl4 or "municipality". Those
// responses must resolve instead of being rejected as location_not_supported.
func TestReverseGeocoderAcceptsProviderVariants(t *testing.T) {
	for _, tc := range []struct {
		name    string
		address map[string]string
		want    string
	}{
		{"iso only Hanoi", map[string]string{"country_code": "vn", "ISO3166-2-lvl4": "VN-HN", "road": "Tràng Tiền"}, "1"},
		{"iso merged province", map[string]string{"country_code": "VN", "ISO3166-2-lvl4": "VN-57", "road": "Đại lộ Bình Dương"}, "79"},
		{"municipality field", map[string]string{"country_code": "vn", "municipality": "Thành phố Đà Nẵng", "road": "Bạch Đằng"}, "48"},
		{"TP abbreviation", map[string]string{"country_code": "vn", "city": "TP. Hồ Chí Minh", "road": "Lê Lợi"}, "79"},
		{"legacy spelling", map[string]string{"country_code": "vn", "state": "Đắc Lắc"}, "66"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]interface{}{"display_name": "fixture", "address": tc.address})
			}))
			defer server.Close()
			g := &reverseGeocoder{client: server.Client(), endpoint: server.URL, gate: make(chan struct{}, 1), cache: make(map[string]cachedLocation)}
			address, err := g.lookup(context.Background(), 16.06, 108.22)
			if err != nil || address.ProvinceCode != tc.want {
				t.Fatalf("want province %s, got %+v %v", tc.want, address.DeliveryAddress, err)
			}
		})
	}
}

func TestReverseGeocoderEndpointFromEnvIsTrimmed(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/reverse" || r.URL.Query().Get("format") != "jsonv2" || r.URL.Query().Get("key") != "abc" {
			t.Errorf("wrong request: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		w.Write([]byte(`{"address":{"country_code":"vn","city":"Hà Nội"}}`))
	}))
	defer server.Close()
	// Hosted Nominatim-compatible providers often need an API key in the query string.
	t.Setenv("GEOCODING_REVERSE_URL", "  "+server.URL+"/reverse?key=abc \r\n")
	g := &reverseGeocoder{client: server.Client(), gate: make(chan struct{}, 1), cache: make(map[string]cachedLocation)}
	if _, err := g.lookup(context.Background(), 21.03, 105.85); err != nil || calls != 1 {
		t.Fatalf("configured provider was blocked: %v calls=%d", err, calls)
	}
}

// GHN staging really returns a junk "Hà Nội 02" (no districts) next to "Hà Nội".
type duplicateProvinceProvider struct{ stationProvider }

func (*duplicateProvinceProvider) Provinces(context.Context) ([]carrier.Province, error) {
	return []carrier.Province{{ID: 2002, Name: "Hà Nội 02"}, {ID: 201, Name: "Hà Nội"}}, nil
}
func (*duplicateProvinceProvider) Districts(_ context.Context, province int) ([]carrier.District, error) {
	if province != 201 {
		return nil, nil
	}
	return []carrier.District{{ID: 1488, Name: "Quận Hoàn Kiếm", SupportType: 3}}, nil
}

func TestGPSAreaIgnoresCarrierTestProvinces(t *testing.T) {
	p := &duplicateProvinceProvider{stationProvider{wards: []carrier.Ward{{Code: "1A0101", Name: "Phường Hàng Bạc", SupportType: 3}}}}
	old := carrier.OverrideProvider
	carrier.OverrideProvider = p
	t.Cleanup(func() { carrier.OverrideProvider = old })
	location := geocodedLocation{
		DeliveryAddress: models.DeliveryAddress{ProvinceCode: "1", Ward: "Phường Hàng Bạc"},
		provinceHints:   []string{"", "", "Thành phố Hà Nội", ""},
		districtHints:   []string{"Quận Hoàn Kiếm"},
	}
	address := matchGeocodedArea(context.Background(), location)
	if address.CarrierProvinceID != 201 || address.CarrierDistrictID != 1488 || address.CarrierWardCode != "1A0101" {
		t.Fatalf("duplicate carrier province blocked GPS area: %+v", address)
	}
}

func TestReverseProvinceISOCodesCoverCatalog(t *testing.T) {
	seen := map[string]bool{}
	for iso, code := range isoProvinceCodes {
		if ProvinceName(code) == "" {
			t.Errorf("%s maps to unknown province code %s", iso, code)
		}
		seen[code] = true
	}
	for code := range provinceNames {
		if !seen[code] {
			t.Errorf("province %s (%s) has no ISO subdivision", code, ProvinceName(code))
		}
	}
	if len(isoProvinceCodes) != 63 {
		t.Fatalf("expected 63 pre-2025 ISO subdivisions, got %d", len(isoProvinceCodes))
	}
}
