package shipping

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

// GHN may return `"data": null` for an empty catalog page (e.g. the page after
// exactly 100 stations). Read-only catalog calls must treat that as an empty
// list instead of blocking the whole lookup as "shipping_unavailable".
func TestCatalogNullDataIsEmptyListButQuoteNullFails(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case stationPath:
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset >= 100 {
				w.Write([]byte(`{"code":200,"message":"Success","data":null}`))
				return
			}
			rows := make([]Station, 100)
			for i := range rows {
				rows[i] = Station{ID: i + 1, Name: "Bưu cục"}
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"code": 200, "data": rows})
		case wardPath:
			w.Write([]byte(`{"code":200,"data": null }`))
		case feePath:
			w.Write([]byte(`{"code":200,"data":null}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := newClient(Config{Token: "fixture", ShopID: 1, Environment: "staging"}, server.URL, server.Client().Transport)

	stations, err := client.Stations(context.Background(), 1444)
	if err != nil || len(stations.Data) != 100 || !stations.Complete {
		t.Fatalf("exactly-100 station district was blocked: %+v %v", stations, err)
	}
	wards, err := client.Wards(context.Background(), 1444)
	if err != nil || wards == nil || len(wards) != 0 {
		t.Fatalf("null ward catalog must be an empty list: %#v %v", wards, err)
	}
	if _, err := client.Quote(context.Background(), testRequest()); err == nil || err.Error() != "shipping_unavailable" {
		t.Fatalf("null fee payload must not produce a quote: %v", err)
	}
}

func TestConfigFromEnvToleratesDotenvWhitespace(t *testing.T) {
	t.Setenv("GHN_ENV", " staging \r")
	t.Setenv("GHN_TOKEN", " token-value \r\n")
	t.Setenv("GHN_SHOP_ID", " 885123 \r")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.ShopID != 885123 || cfg.Token != "token-value" || cfg.Environment != "staging" {
		t.Fatalf("whitespace in .env blocked GHN config: %+v %v", cfg, err)
	}
	t.Setenv("GHN_ENV", "production")
	cfg, err = ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(cfg)
	if err != nil || client.base != "https://online-gateway.ghn.vn" {
		t.Fatalf("production gateway not selected: %v", err)
	}
	for _, shop := range []string{"0", "-1", "abc", ""} {
		t.Setenv("GHN_SHOP_ID", shop)
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatalf("accepted invalid shop id %q", shop)
		}
	}
}

// Every read-only GHN endpoint the app uses must pass the quote-only transport,
// including query strings; only mutations, other hosts and credentials are blocked.
func TestQuoteOnlyTransportAllowsEveryReadEndpoint(t *testing.T) {
	var reached atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Write([]byte(`{"code":200,"data":[]}`))
	}))
	defer server.Close()
	client := newClient(Config{Token: "fixture", ShopID: 1}, server.URL, server.Client().Transport)
	allowed := []struct{ method, path string }{
		{"GET", provincePath}, {"GET", districtPath + "?province_id=201"}, {"GET", wardPath + "?district_id=1444"},
		{"GET", stationPath + "?district_id=1444&offset=0&limit=100"}, {"POST", feePath},
	}
	for _, item := range allowed {
		req, _ := http.NewRequest(item.method, server.URL+item.path, nil)
		response, err := client.http.Do(req)
		if err != nil {
			t.Fatalf("read-only %s %s was blocked: %v", item.method, item.path, err)
		}
		response.Body.Close()
	}
	blocked := []struct{ method, url string }{
		{"DELETE", server.URL + provincePath},
		{"POST", server.URL + "/shiip/public-api/v2/shipping-order/create"},
		{"POST", server.URL + "/shiip/public-api/v2/switch-status/cancel"},
		{"GET", server.URL + "/shiip/public-api/v2/shipping-order/detail"},
		{"POST", "http://user:pass@" + server.Listener.Addr().String() + feePath},
		{"POST", "https://evil.example.invalid" + feePath},
	}
	for _, item := range blocked {
		req, _ := http.NewRequest(item.method, item.url, nil)
		if _, err := client.http.Do(req); err == nil {
			t.Fatalf("mutation/foreign request allowed: %s %s", item.method, item.url)
		}
	}
	if reached.Load() != int32(len(allowed)) {
		t.Fatalf("blocked request reached network: %d", reached.Load())
	}
}
