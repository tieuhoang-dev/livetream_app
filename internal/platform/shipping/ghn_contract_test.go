package shipping

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestGHNStagingContract calls the real GHN gateway through the same
// quote-only transport used in production. It only reads master data and a
// fee quote; no shipment is ever created.
func TestGHNStagingContract(t *testing.T) {
	token := strings.TrimSpace(os.Getenv("TEST_GHN_TOKEN"))
	shop := strings.TrimSpace(os.Getenv("TEST_GHN_SHOP_ID"))
	env := strings.TrimSpace(os.Getenv("TEST_GHN_ENV"))
	if token == "" || shop == "" {
		t.Skip("set TEST_GHN_TOKEN and TEST_GHN_SHOP_ID (staging) to run the GHN contract test")
	}
	if env == "" {
		env = "staging"
	}
	t.Setenv("GHN_TOKEN", token)
	t.Setenv("GHN_SHOP_ID", shop)
	t.Setenv("GHN_ENV", env)
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatalf("config rejected: %v", err)
	}
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	provinces, err := client.Provinces(ctx)
	if err != nil || len(provinces) == 0 {
		t.Fatalf("provinces blocked: %d %v", len(provinces), err)
	}
	// Staging also contains test/duplicate provinces; use the first Hà Nội
	// candidate that actually has districts.
	var districts []District
	for _, p := range provinces {
		if !strings.Contains(strings.ToLower(p.Name), "hà nội") {
			continue
		}
		rows, err := client.Districts(ctx, p.ID)
		if err != nil {
			t.Fatalf("districts blocked for %q (%d): %v", p.Name, p.ID, err)
		}
		t.Logf("province candidate %q id=%d districts=%d", p.Name, p.ID, len(rows))
		if len(rows) > 0 {
			districts = rows
			break
		}
	}
	if len(districts) == 0 {
		t.Fatal("no Hà Nội province with districts in GHN catalog")
	}
	var routes []Route
	for _, d := range districts {
		if len(routes) == 2 {
			break
		}
		if d.SupportType != 3 {
			continue
		}
		wards, err := client.Wards(ctx, d.ID)
		if err != nil {
			t.Fatalf("wards blocked for district %d: %v", d.ID, err)
		}
		for _, w := range wards {
			if w.SupportType == 3 && w.Code != "" {
				routes = append(routes, Route{DistrictID: d.ID, WardCode: w.Code})
				break
			}
		}
	}
	if len(routes) < 2 {
		t.Fatal("could not find two fully supported routes")
	}
	stations, err := client.Stations(ctx, routes[0].DistrictID)
	if err != nil && err.Error() != "shipping_stations_access_required" {
		t.Fatalf("stations blocked: %v", err)
	}
	t.Logf("stations in district %d: %d (complete=%v, err=%v)", routes[0].DistrictID, len(stations.Data), stations.Complete, err)

	fee, err := client.Quote(ctx, QuoteRequest{From: routes[0], To: routes[1], Parcel: Parcel{WeightGrams: 500, LengthCM: 20, WidthCM: 15, HeightCM: 10}, DeclaredValue: 200000})
	if err != nil || fee.Total <= 0 {
		t.Fatalf("quote blocked: %+v %v", fee, err)
	}
	t.Logf("GHN %s quote: total=%d service=%d", env, fee.Total, fee.ServiceFee)
}
