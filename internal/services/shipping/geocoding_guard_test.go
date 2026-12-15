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
	if got := ReverseProvince("Hà Nội 02", "Test - Alert - Tỉnh - 001"); got != "" {
		t.Fatalf("carrier test province with digits should be ignored, got %q", got)
	}
}

type post2025MockProvider struct{}

func (*post2025MockProvider) Environment() string { return "staging" }
func (*post2025MockProvider) Provinces(context.Context) ([]carrier.Province, error) {
	return []carrier.Province{
		{ID: 2002, Name: "Hà Nội 02"},
		{ID: 201, Name: "Hà Nội"},
		{ID: 202, Name: "Hồ Chí Minh"},
		{ID: 205, Name: "Bình Dương"},
		{ID: 203, Name: "Đà Nẵng"},
	}, nil
}
func (*post2025MockProvider) Districts(_ context.Context, province int) ([]carrier.District, error) {
	switch province {
	case 201:
		return []carrier.District{
			{ID: 1489, Name: "Quận Hoàn Kiếm", SupportType: 3},
			{ID: 1485, Name: "Quận Cầu Giấy", SupportType: 3},
		}, nil
	case 202:
		return []carrier.District{
			{ID: 1442, Name: "Quận 1", SupportType: 3},
			{ID: 1443, Name: "Quận 2", SupportType: 3},
			{ID: 1463, Name: "Quận Thủ Đức", SupportType: 3},
			{ID: 3695, Name: "Thành Phố Thủ Đức", SupportType: 3},
		}, nil
	case 205:
		return []carrier.District{
			{ID: 1540, Name: "Thành phố Dĩ An", SupportType: 3},
		}, nil
	case 203:
		return []carrier.District{
			{ID: 1526, Name: "Quận Hải Châu", SupportType: 3},
		}, nil
	}
	return nil, nil
}
func (*post2025MockProvider) Wards(_ context.Context, district int) ([]carrier.Ward, error) {
	switch district {
	case 1489:
		return []carrier.Ward{
			{Code: "1A0213", Name: "Phường Hàng Trống", SupportType: 3},
			{Code: "1A0218", Name: "Phường Tràng Tiền", SupportType: 3},
		}, nil
	case 1485:
		return []carrier.Ward{
			{Code: "1A0606", Name: "Phường Quan Hoa", SupportType: 3},
			{Code: "1A0608", Name: "Phường Yên Hoà", SupportType: 3},
		}, nil
	case 1442:
		return []carrier.Ward{
			{Code: "20101", Name: "Phường Bến Nghé", SupportType: 3},
			{Code: "20110", Name: "Phường Tân Định", SupportType: 3},
		}, nil
	case 1443:
		// Legacy Quận 2 duplicates Phường An Khánh with unified Thành Phố Thủ Đức.
		return []carrier.Ward{{Code: "20201", Name: "Phường An Khánh", SupportType: 3}}, nil
	case 3695:
		return []carrier.Ward{{Code: "90768", Name: "Phường An Khánh", SupportType: 3}}, nil
	case 1540:
		return []carrier.Ward{
			{Code: "440504", Name: "Phường Dĩ An", SupportType: 3},
			{Code: "440505", Name: "Phường Đông Hòa", SupportType: 3},
		}, nil
	case 1526:
		return []carrier.Ward{
			{Code: "40101", Name: "Phường Hải Châu I", SupportType: 3},
			{Code: "40102", Name: "Phường Hải Châu II", SupportType: 3},
		}, nil
	}
	return nil, nil
}
func (*post2025MockProvider) Stations(context.Context, int) (carrier.StationList, error) {
	return carrier.StationList{}, nil
}
func (*post2025MockProvider) Quote(context.Context, carrier.QuoteRequest) (carrier.Fee, error) {
	return carrier.Fee{}, nil
}

func TestPost2025DistrictlessGPSResolvesGHNArea(t *testing.T) {
	old := carrier.OverrideProvider
	carrier.OverrideProvider = &post2025MockProvider{}
	t.Cleanup(func() { carrier.OverrideProvider = old })

	cases := []struct {
		name                             string
		address                          map[string]string
		wantProvCode, wantWard           string
		wantCarrierProv, wantCarrierDist int
		wantCarrierWard                  string
	}{
		{
			name: "Hoan Kiem district-eponym ward resolves Hang Trong via neighbourhood",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-HN", "city": "Hà Nội",
				"suburb": "Phường Hoàn Kiếm", "neighbourhood": "Tổ dân phố Hàng Trống 1",
				"road": "Phố Lê Thái Tổ", "postcode": "11024",
			},
			wantProvCode: "1", wantWard: "Phường Hoàn Kiếm",
			wantCarrierProv: 201, wantCarrierDist: 1489, wantCarrierWard: "1A0213",
		},
		{
			name: "Cau Giay district-eponym ward resolves representative full-service ward",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-HN", "city": "Hà Nội",
				"suburb": "Phường Cầu Giấy", "neighbourhood": "Tổ dân phố 5",
				"road": "Đường Cầu Giấy", "postcode": "11314",
			},
			wantProvCode: "1", wantWard: "Phường Cầu Giấy",
			wantCarrierProv: 201, wantCarrierDist: 1485, wantCarrierWard: "1A0606",
		},
		{
			name: "Phuong Sai Gon post-2025 renamed ward resolves Quan 1 Ben Nghe",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-SG", "city": "Thành phố Hồ Chí Minh",
				"suburb": "Phường Sài Gòn", "neighbourhood": "Khu phố 3",
				"house_number": "63", "road": "Đường Lý Tự Trọng", "postcode": "71016",
			},
			wantProvCode: "79", wantWard: "Phường Sài Gòn",
			wantCarrierProv: 202, wantCarrierDist: 1442, wantCarrierWard: "20101",
		},
		{
			name: "An Khanh resolves unified Thu Duc City instead of colliding with legacy Quan 2",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-SG", "city": "Thành phố Hồ Chí Minh",
				"suburb": "Phường An Khánh", "road": "Quốc Hương", "postcode": "71108",
			},
			wantProvCode: "79", wantWard: "Phường An Khánh",
			wantCarrierProv: 202, wantCarrierDist: 3695, wantCarrierWard: "90768",
		},
		{
			name: "Di An merged into HCMC ignores sub-ward quarter Dong B and resolves Binh Duong GHN",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-SG", "city": "Thành phố Hồ Chí Minh",
				"quarter": "Đông B", "suburb": "Phường Dĩ An", "neighbourhood": "Khu phố Bình Minh",
				"road": "Trần Hưng Đạo", "postcode": "75308",
			},
			wantProvCode: "79", wantWard: "Phường Dĩ An",
			wantCarrierProv: 205, wantCarrierDist: 1540, wantCarrierWard: "440504",
		},
		{
			name: "Da Nang city_district Phuong Hai Chau beats To dan pho suburb and resolves Hai Chau I",
			address: map[string]string{
				"country_code": "vn", "ISO3166-2-lvl4": "VN-DN", "city": "Thành phố Đà Nẵng",
				"city_district": "Phường Hải Châu", "suburb": "Tổ dân phố 32 Hải Châu",
				"house_number": "144", "road": "Đường Nguyễn Chí Thanh", "postcode": "50206",
			},
			wantProvCode: "48", wantWard: "Phường Hải Châu",
			wantCarrierProv: 203, wantCarrierDist: 1526, wantCarrierWard: "40101",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"display_name": "fixture", "address": tc.address})
			}))
			defer server.Close()
			g := &reverseGeocoder{client: server.Client(), endpoint: server.URL, gate: make(chan struct{}, 1), cache: make(map[string]cachedLocation)}
			loc, err := g.lookup(context.Background(), 10.77, 106.70)
			if err != nil {
				t.Fatalf("lookup failed: %v", err)
			}
			got := matchGeocodedArea(context.Background(), loc)
			if got.ProvinceCode != tc.wantProvCode || got.Ward != tc.wantWard ||
				got.CarrierProvinceID != tc.wantCarrierProv || got.CarrierDistrictID != tc.wantCarrierDist || got.CarrierWardCode != tc.wantCarrierWard {
				t.Fatalf("got %+v, want prov=%s ward=%q carrier=(%d,%d,%q)",
					got, tc.wantProvCode, tc.wantWard, tc.wantCarrierProv, tc.wantCarrierDist, tc.wantCarrierWard)
			}
			// Verify the resolved GPS address satisfies CarrierRoute for both pickup and delivery.
			if _, err := CarrierRoute(context.Background(), carrier.OverrideProvider, got, true); err != nil {
				t.Fatalf("CarrierRoute pickup rejected GPS address: %v", err)
			}
			if _, err := CarrierRoute(context.Background(), carrier.OverrideProvider, got, false); err != nil {
				t.Fatalf("CarrierRoute delivery rejected GPS address: %v", err)
			}
		})
	}
}

