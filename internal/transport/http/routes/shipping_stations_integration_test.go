package routes_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/shipping"
)

func TestConnectedShippingAndStations(t *testing.T) {
	h := newAPIHarness(t)
	db, carrier, seller, buyer, other, deliveryFixture := h.db, h.carrier, h.seller, h.buyer, h.other, h.deliveryFixture
	call, stock, product, rpc := h.call, h.stock, h.product, h.rpc

	t.Run("station drop-off quotes canonical origin without creating a shipment", func(t *testing.T) {
		lookup := gin.H{"latitude": 21.028511, "longitude": 105.804817, "carrier_province_id": 1, "carrier_district_id": 100}
		rpc(t, "", "shipping.stations.nearby", lookup, 401)
		rpc(t, seller.ID, "shipping.stations.nearby", gin.H{"latitude": 91, "longitude": 105}, 400)
		nearby := rpc(t, seller.ID, "shipping.stations.nearby", lookup, 200)
		if nearby["quote_only"] != true || len(nearby["data"].([]interface{})) != 1 {
			t.Fatal("missing station results", nearby)
		}
		live := models.Livestream{ID: uuid.NewString(), SellerID: seller.ID, Title: "Station origin", Status: "start", StartedAt: time.Now()}
		if err := db.Create(&live).Error; err != nil {
			t.Fatal(err)
		}
		path := "/api/livestreams/" + live.ID
		p := product(t, seller.ID, 10)
		call(t, seller.ID, "POST", path+"/products", gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 3}, 201)
		pickup := gin.H{"station_id": 1888, "station_name": "Forged", "name": "Shop contact", "phone": "0901234567", "carrier_province_id": 1, "carrier_district_id": 100, "address_line": "Forged address"}
		saved := call(t, seller.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 200)
		canonical := saved["pickup_address"].(map[string]interface{})
		if canonical["address_line"] != "10 Đường bưu cục" || canonical["station_name"] != "Bưu cục thử nghiệm" || canonical["carrier_ward_code"] != "ward-100" {
			t.Fatal("station data trusted the browser", canonical)
		}
		call(t, buyer.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 403)
		pickup["station_id"] = 9999
		call(t, seller.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 400)
		input := gin.H{"product_id": p.ID, "quantity": 1, "livestream_id": live.ID, "payment_method": "cod", "delivery": deliveryFixture, "request_id": uuid.NewString()}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		meta := quote["shipping"].(map[string]interface{})
		if meta["origin_type"] != "station_dropoff" || meta["station_id"] != float64(1888) || carrier.lastQuote.Load().From.WardCode != "ward-100" {
			t.Fatal("quote did not use the canonical station route", quote)
		}
		input["expected_total"] = quote["total_amount"]
		placed := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		detail := call(t, buyer.ID, "GET", "/api/orders/"+placed["order_id"].(string), nil, 200)
		if detail["delivery"].(map[string]interface{})["pickup"].(map[string]interface{})["station_id"] != float64(1888) {
			t.Fatal("station snapshot missing")
		}
		carrier.stationFailure = errors.New("shipping_stations_access_required")
		defer func() { carrier.stationFailure = nil }()
		again := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		if again["order_id"] != placed["order_id"] {
			t.Fatal("retry failed while carrier station API was unavailable")
		}
		input["request_id"] = uuid.NewString()
		call(t, buyer.ID, "POST", "/api/orders", input, 503)
	})

	t.Run("live pickup uses broadcast origin and keeps order snapshots private", func(t *testing.T) {
		carrier.same, carrier.other = 25000, 40000
		defer func() { carrier.same, carrier.other = 0, 0 }()
		call(t, "", "POST", "/api/delivery/reverse-geocode", gin.H{"latitude": 21, "longitude": 105}, 401)
		call(t, buyer.ID, "POST", "/api/delivery/reverse-geocode", gin.H{"latitude": 91, "longitude": 105}, 400)
		call(t, buyer.ID, "POST", "/api/delivery/reverse-geocode", gin.H{"latitude": 21}, 400)
		live := models.Livestream{ID: uuid.NewString(), SellerID: seller.ID, Title: "Live pickup location", Status: "start", StartedAt: time.Now()}
		if err := db.Create(&live).Error; err != nil {
			t.Fatal(err)
		}
		path := "/api/livestreams/" + live.ID
		call(t, "", "GET", path+"/pickup", nil, 401)
		call(t, buyer.ID, "GET", path+"/pickup", nil, 403)
		fallback := call(t, seller.ID, "GET", path+"/pickup", nil, 200)
		if fallback["pickup_address"].(map[string]interface{})["province_code"] != "1" {
			t.Fatalf("missing shop fallback: %v", fallback)
		}
		pickup := gin.H{"name": "Live seller", "phone": "0901234567", "province_code": "79", "ward": "Phường Sài Gòn", "address_line": "12 Nguyễn Huệ", "latitude": 10.773, "longitude": 106.704, "location_mode": "current"}
		call(t, buyer.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 403)
		call(t, seller.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 200)
		public := call(t, "", "GET", path, nil, 200)
		if public["pickup_address"] != nil || public["latitude"] != nil {
			t.Fatal("public live leaked pickup location")
		}
		db.Model(&models.ShippingSettings{}).Where("seller_id = ?", seller.ID).Updates(map[string]interface{}{"same_province_fee": 25000, "other_province_fee": 40000})
		defer db.Model(&models.ShippingSettings{}).Where("seller_id = ?", seller.ID).Updates(map[string]interface{}{"same_province_fee": 0, "other_province_fee": 0})
		p := product(t, seller.ID, 10)
		call(t, seller.ID, "POST", path+"/products", gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 2}, 201)
		destination := gin.H{"name": "Receiver", "phone": "0901234567", "province_code": "79", "ward": "Phường Sài Gòn", "address_line": "34 Nguyễn Huệ", "latitude": 10.774, "longitude": 106.705, "location_mode": "current"}
		input := gin.H{"product_id": p.ID, "quantity": 1, "livestream_id": live.ID, "payment_method": "cod", "delivery": destination, "request_id": uuid.NewString()}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(25000) || quote["pickup_province"] != "Thành phố Hồ Chí Minh" {
			t.Fatalf("used shop instead of live origin: %v", quote)
		}
		input["expected_total"] = quote["total_amount"]
		created := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		detailPath := "/api/orders/" + created["order_id"].(string)
		detail := call(t, buyer.ID, "GET", detailPath, nil, 200)
		address := detail["delivery"].(map[string]interface{})["pickup"].(map[string]interface{})
		if address["province_code"] != "79" || address["latitude"] != 10.773 || address["location_mode"] != "current" {
			t.Fatalf("wrong pickup snapshot: %v", address)
		}
		pickup["province_code"], pickup["location_mode"] = "1", "manual"
		pickup["latitude"], pickup["longitude"] = nil, nil
		call(t, seller.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 200)
		quote = call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(40000) {
			t.Fatalf("live pickup edit ignored: %v", quote)
		}
		detail = call(t, buyer.ID, "GET", detailPath, nil, 200)
		if detail["delivery"].(map[string]interface{})["pickup"].(map[string]interface{})["province_code"] != "79" {
			t.Fatal("live pickup edit mutated an existing order")
		}
		settings := call(t, seller.ID, "GET", "/api/sales/shipping-settings", nil, 200)
		if settings["settings"].(map[string]interface{})["pickup_address"].(map[string]interface{})["province_code"] != "1" {
			t.Fatal("live pickup changed shop address")
		}
		destination["latitude"] = nil
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 400)
		call(t, seller.ID, "POST", path+"/end", nil, 200)
		call(t, seller.ID, "PUT", path+"/pickup", gin.H{"pickup_address": pickup}, 409)
	})

	t.Run("seller origin saves without seller fees and carrier quotes stay independent", func(t *testing.T) {
		carrier.same, carrier.other = 25000, 40000
		defer func() { carrier.same, carrier.other = 0, 0 }()
		db.Where("seller_id = ?", other.ID).Delete(&models.ShippingSettings{})
		live := models.Livestream{ID: uuid.NewString(), SellerID: other.ID, Title: "Carrier quote only", Status: "start", StartedAt: time.Now()}
		if err := db.Create(&live).Error; err != nil {
			t.Fatal(err)
		}
		path := "/api/livestreams/" + live.ID
		call(t, other.ID, "PUT", path+"/pickup", gin.H{"pickup_address": deliveryFixture}, 200)
		p := product(t, other.ID, 10)
		call(t, other.ID, "POST", path+"/products", gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 2}, 201)
		area := gin.H{"province_code": "1", "carrier_province_id": 1, "carrier_district_id": 100, "carrier_ward_code": "ward-100"}
		input := gin.H{"product_id": p.ID, "quantity": 1, "livestream_id": live.ID, "delivery": area}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(25000) || quote["shipping"].(map[string]interface{})["quote_only"] != true {
			t.Fatal("not a carrier-only quote", quote)
		}
		input["payment_method"] = "cod"
		call(t, buyer.ID, "POST", "/api/orders", input, 400)
		input["delivery"], input["expected_total"] = deliveryFixture, quote["total_amount"]
		created := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		detail := call(t, buyer.ID, "GET", "/api/orders/"+created["order_id"].(string), nil, 200)
		ship := detail["delivery"].(map[string]interface{})["shipping"].(map[string]interface{})
		if ship["provider"] != "ghn" || ship["environment"] != "staging" || ship["quote_only"] != true || detail["payment"].(map[string]interface{})["amount"] != float64(25080) {
			t.Fatal("missing quote snapshot", detail)
		}
		call(t, other.ID, "PUT", path+"/pickup", gin.H{"pickup_address": deliveryFixture, "shipping_rates": gin.H{"same_province_fee": 0, "other_province_fee": 0}}, 200)
		quote = call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(25000) {
			t.Fatal("seller overwrote carrier fee")
		}
	})

	t.Run("carrier status catalogs and route validation", func(t *testing.T) {
		status := rpc(t, buyer.ID, "shipping.status", gin.H{}, 200)
		if status["quote_only"] != true || status["environment"] != "staging" || status["token"] != nil {
			t.Fatal("unsafe provider status", status)
		}
		provinces := rpc(t, buyer.ID, "shipping.provinces", gin.H{}, 200)
		if len(provinces["data"].([]interface{})) != 2 {
			t.Fatal(provinces)
		}
		rpc(t, buyer.ID, "shipping.districts", gin.H{"province_id": 1}, 200)
		rpc(t, buyer.ID, "shipping.wards", gin.H{"district_id": 100}, 200)
		rpc(t, buyer.ID, "shipping.districts", gin.H{"province_id": "bad"}, 400)
		p := product(t, seller.ID, 4)
		input := gin.H{"product_id": p.ID, "quantity": 1, "delivery": gin.H{"province_code": "1", "carrier_province_id": 79, "carrier_district_id": 7900, "carrier_ward_code": "ward-7900"}}
		before := carrier.calls.Load()
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 400)
		input["delivery"] = gin.H{"province_code": "1", "carrier_province_id": 1, "carrier_district_id": 999, "carrier_ward_code": "ward-100"}
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 400)
		input["delivery"] = gin.H{"province_code": "1", "carrier_province_id": 1, "carrier_district_id": 100, "carrier_ward_code": "fake"}
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 400)
		if carrier.calls.Load() != before || stock(t, p.ID) != 4 {
			t.Fatal("invalid route quoted or changed stock")
		}
	})

	t.Run("carrier missing configuration or failure never produces a free order", func(t *testing.T) {
		p := product(t, seller.ID, 3)
		input := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture}
		shipping.OverrideProvider = nil
		t.Setenv("GHN_TOKEN", "")
		t.Setenv("GHN_SHOP_ID", "")
		defer func() { shipping.OverrideProvider = carrier; carrier.failure = nil }()
		status := rpc(t, buyer.ID, "shipping.status", gin.H{}, 200)
		if status["configured"] != false {
			t.Fatal("missing credentials reported configured")
		}
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 503)
		call(t, buyer.ID, "POST", "/api/orders", input, 503)
		shipping.OverrideProvider = carrier
		carrier.failure = errors.New("shipping_unavailable")
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 502)
		call(t, buyer.ID, "POST", "/api/orders", input, 502)
		if stock(t, p.ID) != 3 {
			t.Fatal("failed quote deducted stock")
		}
	})

	t.Run("delivery validation and shipping policy ownership", func(t *testing.T) {
		p := product(t, seller.ID, 3)
		base := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": nil}
		call(t, buyer.ID, "POST", "/api/orders", base, 400)
		bad := gin.H{}
		for key, value := range deliveryFixture {
			bad[key] = value
		}
		bad["latitude"] = 91
		bad["longitude"] = 105
		base["delivery"] = bad
		call(t, buyer.ID, "POST", "/api/orders", base, 400)
		bad["latitude"] = 21
		delete(bad, "longitude")
		call(t, buyer.ID, "POST", "/api/orders", base, 400)
		bad["latitude"] = nil
		bad["phone"] = "abc"
		call(t, buyer.ID, "POST", "/api/orders", base, 400)
		base["delivery"] = deliveryFixture
		base["payment_method"] = "fake-wallet"
		call(t, buyer.ID, "POST", "/api/orders", base, 400)
		call(t, buyer.ID, "PUT", "/api/sales/shipping-settings", gin.H{"pickup_address": deliveryFixture, "same_province_fee": -1, "other_province_fee": 0}, 200)
		own := call(t, buyer.ID, "GET", "/api/sales/shipping-settings", nil, 200)
		if !own["configured"].(bool) {
			t.Fatal("own shipping settings not loaded")
		}
		db.Where("seller_id = ?", other.ID).Delete(&models.ShippingSettings{})
		otherProduct := product(t, other.ID, 2)
		call(t, buyer.ID, "POST", "/api/orders/quote", gin.H{"product_id": otherProduct.ID, "quantity": 1, "payment_method": "cod"}, 409)
		if stock(t, p.ID) != 3 {
			t.Fatal("invalid delivery changed stock")
		}
	})
}
