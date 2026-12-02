package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"livesteam_app/config"
	"livesteam_app/controller/services"
	"livesteam_app/internal/testsupport"
	"livesteam_app/models"
	"livesteam_app/routes"
	"livesteam_app/internal/session"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Use an explicitly supplied disposable MySQL database. Every fixture is scoped
// to fresh UUIDs and removed; no existing user, order, or product is changed.
func TestConnectedAPI(t *testing.T) {
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set TEST_MYSQL_DSN to run the HTTP/WebSocket integration suite")
	}
	t.Setenv("JWT_SECRET", "integration-test-secret-only")
	t.Setenv("BREVO_API_KEY", "")
	for _, key := range []string{"LIVEKIT_URL", "LIVEKIT_API_URL", "LIVEKIT_API_KEY", "LIVEKIT_API_SECRET"} {
		t.Setenv(key, "")
	}
	t.Chdir(t.TempDir())
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{DisableForeignKeyConstraintWhenMigrating: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := models.MigrateAll(db); err != nil {
		t.Fatal(err)
	}
	// Business integration tests are independent of rate-limit quotas.
	oldRedis := config.RedisClient
	config.RedisClient = testsupport.RateLimitRedis(func(string) int64 { return 1 })
	t.Cleanup(func() { config.RedisClient.Close(); config.RedisClient = oldRedis })
	oldDB := config.DB
	oldShipping := config.ShippingProvider
	carrier := &quoteFixture{}
	config.ShippingProvider = carrier
	config.DB = db
	t.Cleanup(func() {
		config.DB = oldDB
		config.ShippingProvider = oldShipping
		sqlDB, _ := db.DB()
		sqlDB.Close()
	})
	if uri := os.Getenv("TEST_MONGO_URI"); uri != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Ping(ctx, nil); err != nil {
			t.Fatal(err)
		}
		collection := client.Database("live_comment_http_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]).Collection("chat_logs")
		oldCollection := config.ChatCollection
		config.ChatCollection = collection
		t.Cleanup(func() {
			config.ChatCollection = oldCollection
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			collection.Database().Drop(ctx)
			client.Disconnect(ctx)
		})
		if err := config.EnsureMongoIndexes(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	password := "Local-test-password-123"
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	newUser := func() models.User {
		id := uuid.NewString()
		u := models.User{ID: id, Username: id, Email: id + "@example.invalid", PasswordHash: string(hash), IsVerified: true, Status: "active", Role: "user"}
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		return u
	}
	seller, buyer, other := newUser(), newUser(), newUser()
	ids := []string{seller.ID, buyer.ID, other.ID}
	deliveryFixture := gin.H{"name": "Test receiver", "phone": "0901234567", "province_code": "1", "ward": "Phường thử nghiệm", "address_line": "12 Đường thử nghiệm", "carrier_province_id": 1, "carrier_district_id": 100, "carrier_ward_code": "ward-100"}
	for _, uid := range ids {
		settings := models.ShippingSettings{SellerID: uid, Pickup: models.DeliveryAddress{Name: "Test shop", Phone: "0901234567", ProvinceCode: "1", ProvinceName: "Thành phố Hà Nội", Ward: "Phường shop", AddressLine: "34 Đường shop"}}
		settings.Pickup.CarrierProvinceID, settings.Pickup.CarrierDistrictID, settings.Pickup.CarrierWardCode = 1, 100, "ward-100"
		if err := db.Create(&settings).Error; err != nil {
			t.Fatal(err)
		}
	}

	t.Cleanup(func() {
		db.Exec("DELETE FROM live_media_bindings WHERE livestream_id IN (SELECT id FROM livestreams WHERE seller_id IN ?)", ids)
		db.Exec("DELETE FROM livestream_pickups WHERE livestream_id IN (SELECT id FROM livestreams WHERE seller_id IN ?)", ids)
		db.Exec("DELETE FROM order_deliveries WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Where("seller_id IN ?", ids).Delete(&models.ShippingSettings{})
		db.Exec("DELETE FROM payments WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Exec("DELETE FROM order_items WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Where("user_id IN ?", ids).Delete(&models.Order{})
		db.Exec("DELETE FROM livestream_products WHERE livestream_id IN (SELECT id FROM livestreams WHERE seller_id IN ?)", ids)
		db.Where("seller_id IN ?", ids).Delete(&models.Livestream{})
		db.Unscoped().Where("seller_id IN ?", ids).Delete(&models.Product{})
		db.Exec("DELETE FROM refresh_tokens WHERE session_id IN (SELECT id FROM sessions WHERE user_id IN ?)",ids)
		db.Where("user_id IN ?",ids).Delete(&models.Session{})
		db.Where("user_id IN ?", ids).Delete(&models.UploadAllocation{})
		db.Where("id IN ?", ids).Delete(&models.User{})
	})
	tokens := map[string]string{}
	for _, u := range []models.User{seller, buyer, other} {
		pair, err := session.Create(context.Background(),u,"127.0.0.1","integration-test")
		if err != nil {
			t.Fatal(err)
		}
		tokens[u.ID] = pair.Access
	}
	r := gin.New()
	r.Use(gin.Recovery())
	r.Static("/uploads", "./uploads")
	oldRealtime := config.Realtime
	routes.Setup(r)
	hub := config.Realtime
	t.Cleanup(func() { hub.Close(); config.Realtime = oldRealtime })
	server := httptest.NewServer(r)
	defer server.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	call := func(t *testing.T, actor, method, path string, payload interface{}, want int) map[string]interface{} {
		t.Helper()
		if values, ok := payload.(gin.H); ok {
			copy := gin.H{}
			for k, v := range values {
				copy[k] = v
			}
			for _, field := range []string{"delivery", "pickup_address"} {
				if address, ok := copy[field].(gin.H); ok {
					cloned := gin.H{}
					for k, v := range address {
						cloned[k] = v
					}
					province := 1
					if fmt.Sprint(cloned["province_code"]) == "79" {
						province = 79
					}
					if _, exists := cloned["carrier_province_id"]; !exists {
						cloned["carrier_province_id"] = province
						cloned["carrier_district_id"] = province * 100
						cloned["carrier_ward_code"] = fmt.Sprintf("ward-%d", province*100)
					}
					copy[field] = cloned
				}
			}
			payload = copy
		}
		if method == "POST" && (path == "/api/orders" || path == "/api/orders/quote") {
			if values, ok := payload.(gin.H); ok {
				cloned := gin.H{}
				for key, value := range values {
					cloned[key] = value
				}
				if _, ok := cloned["delivery"]; !ok {
					cloned["delivery"] = deliveryFixture
				}
				payload = cloned
			}
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if actor != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[actor])
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s %s: want %d, got %d: %s", method, path, want, res.StatusCode, body)
		}
		var out map[string]interface{}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	stock := func(t *testing.T, productID string) int {
		t.Helper()
		var p models.Product
		if err := db.First(&p, "id = ?", productID).Error; err != nil {
			t.Fatal(err)
		}
		return p.StockQuantity
	}
	product := func(t *testing.T, owner string, quantity int) models.Product {
		t.Helper()
		out := call(t, owner, "POST", "/api/products", gin.H{"name": "Test product", "price": 100, "stock_quantity": quantity, "image_url": "/uploads/test.png", "description": "Fixture", "parcel": models.ProductParcel{WeightGrams: 500, LengthCM: 20, WidthCM: 15, HeightCM: 10}}, 201)
		data, _ := json.Marshal(out)
		var p models.Product
		if err := json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	order := func(t *testing.T, p models.Product, liveID *string, qty int) string {
		t.Helper()
		input := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": qty, "livestream_id": liveID, "payment_method": "manual"}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		input["expected_total"] = quote["total_amount"]
		out := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		return out["order_id"].(string)
	}

	rpc := func(t *testing.T, actor, kind string, payload interface{}, want int) map[string]interface{} {
		t.Helper()
		return dialRealtime(t, server.URL, tokens[actor]).command(t, kind, payload, want)
	}
	t.Run("protected routes require JWT", func(t *testing.T) {
		for _, endpoint := range [][2]string{
			{"POST", "/api/products"}, {"PATCH", "/api/products/" + uuid.NewString()},
			{"DELETE", "/api/products/" + uuid.NewString()}, {"POST", "/api/products/" + uuid.NewString() + "/stock"},
			{"PUT", "/api/users/me"}, {"POST", "/api/users/me/avatar"}, {"POST", "/api/orders"},
			{"GET", "/api/orders"}, {"GET", "/api/orders/" + uuid.NewString()},
			{"GET", "/api/sales/offline"}, {"GET", "/api/sales/offline/" + uuid.NewString()},
			{"GET", "/api/sales/orders"}, {"GET", "/api/sales/orders/" + uuid.NewString()},
			{"POST", "/api/sales/orders/" + uuid.NewString() + "/pay"},
			{"POST", "/api/sales/orders/" + uuid.NewString() + "/refund"},
			{"POST", "/api/orders/" + uuid.NewString() + "/pay"}, {"POST", "/api/orders/" + uuid.NewString() + "/cancel"},
			{"POST", "/api/orders/" + uuid.NewString() + "/refund"},
			{"POST", "/api/livestreams/" + uuid.NewString() + "/products"},
			{"DELETE", "/api/livestreams/" + uuid.NewString() + "/products/" + uuid.NewString()},
		} {
			call(t, "", endpoint[0], endpoint[1], nil, 401)
		}
	})

	t.Run("product catalog CRUD, pagination and owner permissions", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		second := product(t, seller.ID, 0)
		foreign := product(t, buyer.ID, 1)
		if p.SellerID != seller.ID || p.CreatedAt.IsZero() {
			t.Fatal("product owner or creation timestamp missing")
		}
		out := call(t, "", "GET", "/api/products/"+p.ID, nil, 200)
		for _, forbidden := range []string{"user", "password_hash", "verification_code_hash", "price_at_purchase"} {
			if _, exists := out[forbidden]; exists {
				t.Fatalf("product exposes %s", forbidden)
			}
		}
		firstPage := call(t, "", "GET", "/api/products?seller_id="+seller.ID+"&page=1&page_size=1", nil, 200)
		secondPage := call(t, "", "GET", "/api/products?seller_id="+seller.ID+"&page=2&page_size=1", nil, 200)
		firstItems, secondItems := firstPage["data"].([]interface{}), secondPage["data"].([]interface{})
		if firstPage["total"] != float64(2) || len(firstItems) != 1 || len(secondItems) != 1 || firstItems[0].(map[string]interface{})["id"] == secondItems[0].(map[string]interface{})["id"] {
			t.Fatal("seller filtering or pagination failed")
		}
		empty := call(t, "", "GET", "/api/products?q="+uuid.NewString(), nil, 200)
		if empty["total"] != float64(0) || len(empty["data"].([]interface{})) != 0 {
			t.Fatal("empty catalog query must return an empty array")
		}
		for _, path := range []string{"/api/products?page=0", "/api/products?page_size=101", "/api/products?seller_id=invalid", "/api/products/not-a-uuid"} {
			call(t, "", "GET", path, nil, 400)
		}
		call(t, "", "GET", "/api/products/"+uuid.NewString(), nil, 404)
		call(t, buyer.ID, "PATCH", "/api/products/"+p.ID, gin.H{"name": "Hijacked"}, 403)
		call(t, buyer.ID, "POST", "/api/products/"+p.ID+"/stock", gin.H{"quantity_delta": 1}, 403)
		call(t, buyer.ID, "DELETE", "/api/products/"+p.ID, nil, 403)
		call(t, seller.ID, "PATCH", "/api/products/"+uuid.NewString(), gin.H{"name": "Missing"}, 404)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{}, 400)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"stock_quantity": 1000}, 400)
		updated := call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"name": "  A 100%_product!  ", "price": 0, "description": "", "image_url": ""}, 200)
		if updated["name"] != "A 100%_product!" || updated["price"] != float64(0) || updated["description"] != "" || updated["image_url"] != "" || updated["stock_quantity"] != float64(5) {
			t.Fatal("partial update did not preserve explicit zero/empty fields or stock")
		}
		literal := call(t, "", "GET", "/api/products?seller_id="+seller.ID+"&q=100%25_product!", nil, 200)
		if literal["total"] != float64(1) {
			t.Fatal("literal search with SQL wildcard characters failed")
		}
		for _, payload := range []gin.H{
			{"name": " ", "price": 10, "stock_quantity": 1},
			{"name": "Product", "price": -1, "stock_quantity": 1},
			{"name": "Product", "price": 1.001, "stock_quantity": 1},
			{"name": "Product", "price": 100000000, "stock_quantity": 1},
			{"name": "Product", "stock_quantity": 1},
			{"name": "Product", "price": 1},
			{"name": "Product", "price": 1, "stock_quantity": -1},
			{"name": "Product", "price": 1, "stock_quantity": 1, "image_url": "javascript:alert(1)"},
			{"name": "Product", "price": 1, "stock_quantity": 1, "seller_id": buyer.ID},
		} {
			call(t, seller.ID, "POST", "/api/products", payload, 400)
		}
		call(t, seller.ID, "DELETE", "/api/products/"+p.ID, nil, 204)
		call(t, "", "GET", "/api/products/"+p.ID, nil, 404)
		call(t, seller.ID, "DELETE", "/api/products/"+p.ID, nil, 404)
		call(t, seller.ID, "DELETE", "/api/products/"+second.ID, nil, 204)
		call(t, buyer.ID, "DELETE", "/api/products/"+foreign.ID, nil, 204)
	})

	t.Run("stock adjustments are atomic and cannot underflow or overflow", func(t *testing.T) {
		p := product(t, seller.ID, 0)
		codes := make(chan int, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequest("POST", server.URL+"/api/products/"+p.ID+"/stock", strings.NewReader(`{"quantity_delta":1}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tokens[seller.ID])
				res, err := client.Do(req)
				if err != nil {
					codes <- 0
					return
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
				codes <- res.StatusCode
			}()
		}
		wg.Wait()
		close(codes)
		for code := range codes {
			if code != 200 {
				t.Fatalf("unexpected stock adjustment response %d", code)
			}
		}
		if stock(t, p.ID) != 8 {
			t.Fatal("concurrent stock increments were lost")
		}
		call(t, seller.ID, "POST", "/api/products/"+p.ID+"/stock", gin.H{"quantity_delta": -9}, 409)
		call(t, seller.ID, "POST", "/api/products/"+p.ID+"/stock", gin.H{"quantity_delta": 0}, 400)
		call(t, seller.ID, "POST", "/api/products/"+p.ID+"/stock", gin.H{"quantity_delta": int(^uint(0) >> 1)}, 400)
		call(t, seller.ID, "POST", "/api/products/"+p.ID+"/stock", gin.H{"quantity_delta": -8}, 200)
		if stock(t, p.ID) != 0 {
			t.Fatal("failed adjustments changed stock")
		}
	})

	t.Run("profile and downloadable avatar", func(t *testing.T) {
		call(t, buyer.ID, "PUT", "/api/users/me", gin.H{"fullname": "Buyer Test", "avatar": "/test.png"}, 200)
		var updated models.User
		db.First(&updated, "id = ?", buyer.ID)
		if updated.Fullname != "Buyer Test" {
			t.Fatal("profile did not use the UUID from JWT")
		}
		for _,field:=range []string{"role","user_id","email","status","is_verified","password_hash","wallets"}{
			call(t,buyer.ID,"PUT","/api/users/me",gin.H{"fullname":"Hijacked","avatar":"/test.png",field:seller.ID},400)
		}
		var unchanged models.User
		if err:=db.First(&unchanged,"id = ?",buyer.ID).Error;err!=nil{t.Fatal(err)}
		if unchanged.Fullname!="Buyer Test"||unchanged.Role!=updated.Role||unchanged.Email!=updated.Email||unchanged.Status!=updated.Status||unchanged.PasswordHash!=updated.PasswordHash{t.Fatal("rejected profile changed protected fields")}
		imageData := testPNG(t)
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, _ := form.CreateFormFile("file", "avatar.png")
		part.Write(imageData)
		form.Close()
		req, _ := http.NewRequest("POST", server.URL+"/api/users/me/avatar", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+tokens[buyer.ID])
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]string
		json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != 200 || !strings.HasPrefix(out["url"], "/uploads/") {
			t.Fatalf("avatar response: %d %v", res.StatusCode, out)
		}
		download, err := client.Get(server.URL + out["url"])
		if err != nil {
			t.Fatal(err)
		}
		defer download.Body.Close()
		data, _ := io.ReadAll(download.Body)
		if download.StatusCode != 200 || !sameImage(data, imageData) {
			t.Fatal("uploaded avatar cannot be downloaded")
		}
		db.First(&updated, "id = ?", buyer.ID)
		if updated.Avatar != out["url"] {
			t.Fatal("avatar URL not persisted for authenticated user")
		}
	})

	t.Run("order ownership, state transitions and stock", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		call(t, buyer.ID, "POST", "/api/orders/not-a-uuid/pay", gin.H{"payment_method": "manual"}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": -1, "payment_method": "manual"}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 6, "payment_method": "manual", "expected_total": 600}, 409)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": uuid.NewString(), "quantity": 1, "payment_method": "manual", "expected_total": 100}, 404)
		call(t, seller.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "payment_method": "manual", "expected_total": 100}, 403)
		id := order(t, p, nil, 2)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"price": 120}, 200)
		if stock(t, p.ID) != 3 {
			t.Fatal("stock was not deducted")
		}
		purchase := "/api/orders/" + id
		sale := "/api/sales/orders/" + id
		paymentInput := gin.H{"payment_method": "manual"}
		refundInput := gin.H{"refund_reason": "Test refund"}
		call(t, seller.ID, "POST", purchase+"/cancel", nil, 404)
		call(t, other.ID, "GET", sale, nil, 404)
		call(t, other.ID, "GET", purchase, nil, 404)
		call(t, other.ID, "POST", purchase+"/cancel", nil, 404)
		call(t, other.ID, "GET", "/api/sales/offline/"+id, nil, 404)
		call(t, seller.ID, "GET", sale, nil, 200)
		// A mixed-seller legacy order must not expose the other seller's data.
		foreignProduct:=product(t,other.ID,2)
		mixed:=models.OrderItem{ID:uuid.NewString(),OrderID:id,ProductID:foreignProduct.ID,Quantity:1,PriceAtPurchase:100}
		if err:=db.Create(&mixed).Error;err!=nil{t.Fatal(err)}
		for _,actor:=range []string{seller.ID,other.ID}{
			call(t,actor,"GET",sale,nil,404)
			call(t,actor,"POST",sale+"/pay",paymentInput,404)
		}
		if err:=db.Delete(&mixed).Error;err!=nil{t.Fatal(err)}
		call(t,seller.ID,"GET",sale,nil,200)
		for _, path := range []string{sale, purchase} {
			call(t, buyer.ID, "POST", path+"/pay", paymentInput, 403)
			call(t, other.ID, "POST", path+"/pay", paymentInput, 404)
		}
		before := call(t, buyer.ID, "GET", purchase, nil, 200)
		if before["status"] != "pending" || before["payment"].(map[string]interface{})["status"] != "pending" || stock(t, p.ID) != 3 {
			t.Fatal("denied payments changed the order, payment, or stock")
		}
		call(t, seller.ID, "POST", sale+"/pay", paymentInput, 200)
		call(t, seller.ID, "POST", sale+"/pay", paymentInput, 409)
		call(t, buyer.ID, "POST", purchase+"/cancel", nil, 409)
		for _, path := range []string{sale, purchase} {
			call(t, buyer.ID, "POST", path+"/refund", refundInput, 403)
			call(t, other.ID, "POST", path+"/refund", refundInput, 404)
		}
		before = call(t, buyer.ID, "GET", purchase, nil, 200)
		if before["status"] != "paid" || before["payment"].(map[string]interface{})["status"] != "paid" || stock(t, p.ID) != 3 {
			t.Fatal("denied refunds changed the order, payment, or stock")
		}
		call(t, seller.ID, "POST", sale+"/refund", gin.H{"refund_reason": "   "}, 400)
		call(t, seller.ID, "POST", sale+"/refund", refundInput, 200)
		call(t, seller.ID, "POST", sale+"/refund", refundInput, 409)
		var payment models.Payment
		db.First(&payment, "order_id = ?", id)
		if stock(t, p.ID) != 5 || payment.Status != "refunded" || payment.Amount != 200 {
			t.Fatal("refund did not restore stock once and synchronize payment")
		}
		cancelID := order(t, p, nil, 1)
		call(t, buyer.ID, "POST", "/api/orders/"+cancelID+"/cancel", nil, 200)
		call(t, buyer.ID, "POST", "/api/orders/"+cancelID+"/cancel", nil, 409)
		call(t, seller.ID, "POST", "/api/sales/orders/"+cancelID+"/pay", paymentInput, 409)
		if stock(t, p.ID) != 5 {
			t.Fatal("repeated cancellation changed stock")
		}
		if err := db.Model(&models.Order{}).Where("id = ?", cancelID).Updates(map[string]interface{}{"user_id": seller.ID, "status": "pending"}).Error; err != nil {
			t.Fatal(err)
		}
		call(t, seller.ID, "POST", "/api/sales/orders/"+cancelID+"/pay", paymentInput, 403)
	})

	t.Run("payment method validation and actual supported method",func(t *testing.T){
		p:=product(t,seller.ID,3)
		id:=order(t,p,nil,1)
		path:="/api/sales/orders/"+id+"/pay"
		for _,method:=range []string{"fake-wallet","bitcoin","   "}{
			out:=call(t,seller.ID,"POST",path,gin.H{"payment_method":method},400)
			if out["error"]!="invalid_payment_method"{t.Fatal("unexpected method rejection",out)}
			assertBusinessOrderState(t,db,id,"pending")
		}
		if err:=services.PayOrder(seller.ID,id,"fake-wallet");err==nil||err.Error()!="invalid_payment_method"{t.Fatal("service accepted invalid method",err)}
		call(t,seller.ID,"POST",path,gin.H{"payment_method":" bank_transfer "},200)
		assertBusinessOrderState(t,db,id,"paid")
		var payment models.Payment
		if err:=db.Take(&payment,"order_id = ?",id).Error;err!=nil||payment.PaymentMethod!="bank_transfer"||payment.Amount!=100{t.Fatal("actual method or amount changed incorrectly",payment,err)}
		if stock(t,p.ID)!=2{t.Fatal("payment changed inventory")}
	})
	t.Run("financial inconsistencies block pay cancel and refund",func(t *testing.T){
		for _,tc:=range []struct{name,table,column string; bad,good any}{
			{"payment amount","payments","amount",99,100},
			{"payment status","payments","status","cancelled","pending"},
			{"order total","orders","total_amount",101,100},
			{"subtotal","orders","items_subtotal",99,100},
			{"shipping fee","orders","shipping_fee",1,0},
			{"item price","order_items","price_at_purchase",99,100},
			{"shipping snapshot","order_deliveries","shipping_total_fee",1,0},
			{"missing subtotal","orders","items_subtotal",nil,100},
		}{
			t.Run(tc.name,func(t *testing.T){
				p:=product(t,seller.ID,3)
				id:=order(t,p,nil,1)
				col:="order_id";if tc.table=="orders"{col="id"}
				change:=func(value any){
					t.Helper()
					if err:=db.Table(tc.table).Where(col+" = ?",id).UpdateColumn(tc.column,value).Error;err!=nil{t.Fatal(err)}
				}
				sale:="/api/sales/orders/"+id
				change(tc.bad)
				for _,action:=range []struct{actor,path string;body any}{
					{seller.ID,sale+"/pay",gin.H{"payment_method":"manual"}},
					{buyer.ID,"/api/orders/"+id+"/cancel",nil},
				}{
					out:=call(t,action.actor,"POST",action.path,action.body,409)
					if out["error"]!="financial_integrity_violation"{t.Fatal("wrong financial rejection",out)}
					var row models.Order
					var payment models.Payment
					wantStatus:="pending";if tc.name=="payment status"{wantStatus="cancelled"}
					if err:=db.Take(&row,"id = ?",id).Error;err!=nil||row.Status!="pending"{t.Fatal("rejected mutation changed order",err)}
					if err:=db.Take(&payment,"order_id = ?",id).Error;err!=nil||payment.Status!=wantStatus{t.Fatal("rejected mutation changed payment",err)}
					if stock(t,p.ID)!=2{t.Fatal("rejected mutation changed stock")}
				}
				change(tc.good)
				call(t,seller.ID,"POST",sale+"/pay",gin.H{"payment_method":"manual"},200)
				// Repeat on an already-paid order. The corrupted payment status
				// restores to paid, not pending.
				change(tc.bad)
				out:=call(t,seller.ID,"POST",sale+"/refund",gin.H{"refund_reason":"fixture"},409)
				if out["error"]!="financial_integrity_violation"||stock(t,p.ID)!=2{t.Fatal("bad refund mutated stock",out)}
				if tc.name=="payment status"{change("paid")}else{change(tc.good)}
				assertBusinessOrderState(t,db,id,"paid")
				call(t,seller.ID,"POST",sale+"/refund",gin.H{"refund_reason":"fixture"},200)
				assertBusinessOrderState(t,db,id,"refunded")
				if stock(t,p.ID)!=3{t.Fatal("valid refund did not restore stock")}
			})
		}
	})
	t.Run("missing financial children block mutation",func(t *testing.T){
		for _,target:=range []string{"order_items","order_deliveries"}{
			p:=product(t,seller.ID,3)
			id:=order(t,p,nil,1)
			if err:=db.Exec("DELETE FROM "+target+" WHERE order_id = ?",id).Error;err!=nil{t.Fatal(err)}
			out:=call(t,buyer.ID,"POST","/api/orders/"+id+"/cancel",nil,409)
			if out["error"]!="financial_integrity_violation"{t.Fatal("missing child was accepted",out)}
			assertBusinessOrderState(t,db,id,"pending")
			if stock(t,p.ID)!=2{t.Fatal("missing child changed inventory")}
		}
	})
	t.Run("failed cancellation rolls back order and stock", func(t *testing.T) {
		p := product(t, seller.ID, 1)
		id := order(t, p, nil, 1)
		if err := db.Where("order_id = ?", id).Delete(&models.Payment{}).Error; err != nil {
			t.Fatal(err)
		}
		call(t, buyer.ID, "POST", "/api/orders/"+id+"/cancel", nil, 404)
		var stored models.Order
		db.First(&stored, "id = ?", id)
		if stored.Status != "pending" || stock(t, p.ID) != 0 {
			t.Fatal("failed transaction left a changed order or stock")
		}
	})

	t.Run("buyer cancellation and seller payment cannot both succeed", func(t *testing.T) {
		p := product(t, seller.ID, 1)
		id := order(t, p, nil, 1)
		type result struct {
			action string
			code   int
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		goAction := func(actor, path, action, body string) {
			<-start
			req, err := http.NewRequest("POST", server.URL+path, strings.NewReader(body))
			if err != nil {
				results <- result{action, 0}
				return
			}
			req.Header.Set("Authorization", "Bearer "+tokens[actor])
			req.Header.Set("Content-Type", "application/json")
			res, err := client.Do(req)
			if err != nil {
				results <- result{action, 0}
				return
			}
			defer res.Body.Close()
			results <- result{action, res.StatusCode}
		}
		go goAction(seller.ID, "/api/sales/orders/"+id+"/pay", "paid", `{"payment_method":"manual"}`)
		go goAction(buyer.ID, "/api/orders/"+id+"/cancel", "cancelled", "")
		close(start)
		first, second := <-results, <-results
		if first.code != 200 {
			first, second = second, first
		}
		if first.code != 200 || second.code != 409 {
			t.Fatalf("unexpected concurrent results: %v / %v", first, second)
		}
		detail := call(t, buyer.ID, "GET", "/api/orders/"+id, nil, 200)
		wantStock := 0
		if first.action == "cancelled" {
			wantStock = 1
		}
		if detail["status"] != first.action || detail["payment"].(map[string]interface{})["status"] != first.action || stock(t, p.ID) != wantStock {
			t.Fatalf("order, payment, and stock disagree after concurrent updates: %v", detail)
		}
	})

	t.Run("concurrent orders cannot oversell", func(t *testing.T) {
		p := product(t, seller.ID, 1)
		codes := make(chan int, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				encoded, _ := json.Marshal(gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "payment_method": "manual", "delivery": deliveryFixture, "expected_total": 100})
				payload := string(encoded)
				req, _ := http.NewRequest("POST", server.URL+"/api/orders", strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tokens[buyer.ID])
				res, err := client.Do(req)
				if err != nil {
					codes <- 0
					return
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
				codes <- res.StatusCode
			}()
		}
		wg.Wait()
		close(codes)
		created := 0
		for code := range codes {
			if code == 201 {
				created++
			} else if code != 409 {
				t.Fatalf("unexpected concurrent response %d", code)
			}
		}
		if created != 1 || stock(t, p.ID) != 0 {
			t.Fatalf("created=%d stock=%d", created, stock(t, p.ID))
		}
	})

	// Phase 4B-3 uses the existing disposable MySQL/HTTP/WS fixture.
	t.Run("concurrent payment and refund each mutate once",func(t *testing.T){
		p:=product(t,seller.ID,5)
		id:=order(t,p,nil,2)
		sale:="/api/sales/orders/"+id
		for _,op:=range []struct{path,body,status string; stock int}{
			{"/pay",`{"payment_method":"manual"}`,"paid",3},
			{"/refund",`{"refund_reason":"parallel fixture"}`,"refunded",5},
		}{
			codes:=parallelBusinessCalls(8,func(int)int{
				return businessHTTPCode(client,server.URL,tokens[seller.ID],sale+op.path,op.body)
			})
			success:=0
			for _,code:=range codes{if code==200{success++}else if code!=409{t.Fatalf("%s: unexpected HTTP %d",op.path,code)}}
			if success!=1{t.Fatalf("%s: %d successful mutations",op.path,success)}
			assertBusinessOrderState(t,db,id,op.status)
			if stock(t,p.ID)!=op.stock{t.Fatal("stock changed more than once")}
		}
	})
	t.Run("live end races checkout without losing inventory",func(t *testing.T){
		for round:=0;round<4;round++{
			p:=product(t,seller.ID,5)
			live,err:=services.CreateLivestream(context.Background(),seller.ID,"Concurrent end")
			if err!=nil{t.Fatal(err)}
			if err=services.AddProductToLivestream(seller.ID,live.ID,p.ID,80,4,false);err!=nil{t.Fatal(err)}
			key:=uuid.NewString()
			body,_:=json.Marshal(gin.H{"request_id":key,"product_id":p.ID,"livestream_id":live.ID,"quantity":2,"payment_method":"manual","delivery":deliveryFixture,"expected_total":160})
			codes:=parallelBusinessCalls(2,func(i int)int{
				if i==0{return businessHTTPCode(client,server.URL,tokens[buyer.ID],"/api/orders",string(body))}
				return businessHTTPCode(client,server.URL,tokens[seller.ID],"/api/livestreams/"+live.ID+"/end","")
			})
			if codes[1]!=200||(codes[0]!=201&&codes[0]!=409){t.Fatal("unexpected end/checkout results",codes)}
			want:=5
			var rows []models.Order
			if err=db.Where("user_id = ? AND request_key = ?",buyer.ID,key).Find(&rows).Error;err!=nil{t.Fatal(err)}
			if codes[0]==201{
				want=3
				if len(rows)!=1{t.Fatal("missing committed order")}
				assertBusinessOrderState(t,db,rows[0].ID,"pending")
			}else if len(rows)!=0{t.Fatal("rejected checkout committed order")}
			assertBusinessLiveClosed(t,db,live.ID,p.ID)
			if stock(t,p.ID)!=want{t.Fatalf("inventory conservation: want %d got %d",want,stock(t,p.ID))}
			if codes[0]==201{
				call(t,buyer.ID,"POST","/api/orders/"+rows[0].ID+"/cancel",nil,200)
				if stock(t,p.ID)!=5{t.Fatal("cancel after end lost stock")}
			}
		}
	})
	t.Run("live end during carrier quote invalidates checkout snapshot",func(t *testing.T){
		p:=product(t,seller.ID,5)
		live,err:=services.CreateLivestream(context.Background(),seller.ID,"End during quote")
		if err!=nil{t.Fatal(err)}
		if err=services.AddProductToLivestream(seller.ID,live.ID,p.ID,80,4,false);err!=nil{t.Fatal(err)}
		key:=uuid.NewString()
		ended:=make(chan error,1)
		// This hook executes after the initial stock read, before checkout
		// opens its SQL transaction. Force this specific interleaving.
		carrier.beforeQuote=func(){
			_,err:=services.EndLivestream(seller.ID,live.ID)
			select{case ended<-err:default:}
		}
		defer func(){carrier.beforeQuote=nil}()
		out:=call(t,buyer.ID,"POST","/api/orders",gin.H{"request_id":key,"product_id":p.ID,"livestream_id":live.ID,"quantity":2,"payment_method":"manual","delivery":deliveryFixture,"expected_total":160},409)
		select{case err:=<-ended:if err!=nil{t.Fatal(err)};default:t.Fatal("quote hook not reached")}
		if out["error"]!="livestream_not_active"{t.Fatal("checkout accepted stale live",out)}
		var count int64
		if err=db.Model(&models.Order{}).Where("user_id = ? AND request_key = ?",buyer.ID,key).Count(&count).Error;err!=nil||count!=0{t.Fatal("stale checkout created an order",count,err)}
		assertBusinessLiveClosed(t,db,live.ID,p.ID)
		if stock(t,p.ID)!=5{t.Fatal("stale checkout lost stock")}
	})
	t.Run("live end races refund without restoring stock twice",func(t *testing.T){
		for round:=0;round<4;round++{
			p:=product(t,seller.ID,5)
			live,err:=services.CreateLivestream(context.Background(),seller.ID,"Concurrent refund")
			if err!=nil{t.Fatal(err)}
			if err=services.AddProductToLivestream(seller.ID,live.ID,p.ID,80,4,false);err!=nil{t.Fatal(err)}
			id:=order(t,p,&live.ID,2)
			sale:="/api/sales/orders/"+id
			call(t,seller.ID,"POST",sale+"/pay",gin.H{"payment_method":"manual"},200)
			codes:=parallelBusinessCalls(2,func(i int)int{
				if i==0{return businessHTTPCode(client,server.URL,tokens[seller.ID],sale+"/refund",`{"refund_reason":"concurrent end"}`)}
				return businessHTTPCode(client,server.URL,tokens[seller.ID],"/api/livestreams/"+live.ID+"/end","")
			})
			if codes[0]!=200||codes[1]!=200{t.Fatal("end/refund failed",codes)}
			assertBusinessOrderState(t,db,id,"refunded")
			assertBusinessLiveClosed(t,db,live.ID,p.ID)
			if stock(t,p.ID)!=5{t.Fatal("refund and end did not conserve stock")}
		}
	})
	t.Run("checkout failure injection rolls back all rows and events",func(t *testing.T){
		ws:=dialRealtime(t,server.URL,tokens[buyer.ID])
		defer ws.conn.Close()
		sub:=ws.subscribe(t,"orders.subscribe",gin.H{})
		for _,target:=range []struct{table string; update bool}{
			{"order_deliveries",false},{"payments",false},{"products",true},
		}{
			t.Run(target.table,func(t *testing.T){
				p:=product(t,seller.ID,5)
				key:=uuid.NewString()
				input:=gin.H{"request_id":key,"product_id":p.ID,"quantity":2,"payment_method":"manual","delivery":deliveryFixture,"expected_total":200}
				// Record ID even though the transaction will be rolled back.
				var recordedID atomic.Value
				recordedID.Store("")
				hits:=injectBusinessFailure(t,db,target.table,target.update,func(tx *gorm.DB){
					if tx.Statement.Table=="orders"{
						if row,ok:=tx.Statement.Dest.(*models.Order);ok{recordedID.Store(row.ID)}
					}
				},func(){
					call(t,buyer.ID,"POST","/api/orders",input,500)
				})
				createdID:=recordedID.Load().(string)
				if hits!=1||createdID==""{t.Fatal("injection did not reach actual checkout write",hits,createdID)}
				for _,model:=range []any{&models.Order{},&models.OrderDelivery{},&models.OrderItem{},&models.Payment{}}{
					col:="order_id"
					if _,ok:=model.(*models.Order);ok{col="id"}
					var count int64
					if err:=db.Model(model).Where(col+" = ?",createdID).Count(&count).Error;err!=nil||count!=0{t.Fatal("orphan after rollback",model,count,err)}
				}
				if stock(t,p.ID)!=5{t.Fatal("checkout rollback leaked stock change")}
				// A subsequent command result is a FIFO barrier for events
				// already queued by the completed HTTP request.
				ws.command(t,"lives.list",gin.H{},200)
				assertNoBusinessOrderEvent(t,ws,sub)
				placed:=call(t,buyer.ID,"POST","/api/orders",input,201)
				id:=placed["order_id"].(string)
				if id==createdID||stock(t,p.ID)!=3{t.Fatal("retry after rollback failed")}
				event:=ws.event(t,sub,"order.changed")
				if event["data"].(map[string]interface{})["order_id"]!=id{t.Fatal("wrong committed event",event)}
				call(t,buyer.ID,"POST","/api/orders",input,201)
				ws.command(t,"lives.list",gin.H{},200)
				assertNoBusinessOrderEvent(t,ws,sub)
			})
		}
	})
	t.Run("payment and refund failure injection rolls back state and stock",func(t *testing.T){
		p:=product(t,seller.ID,5)
		id:=order(t,p,nil,2)
		sale:="/api/sales/orders/"+id
		ws:=dialRealtime(t,server.URL,tokens[buyer.ID]);defer ws.conn.Close()
		sub:=ws.subscribe(t,"orders.subscribe",gin.H{})
		for _,op:=range []struct{target,path,body,before,after string; beforeStock,afterStock int}{
			{"orders","/pay",`{"payment_method":"manual"}`,"pending","paid",3,3},
			{"products","/refund",`{"refund_reason":"rollback fixture"}`,"paid","refunded",3,5},
		}{
			t.Run(op.target,func(t *testing.T){
				hits:=injectBusinessFailure(t,db,op.target,true,nil,func(){
					if code:=businessHTTPCode(client,server.URL,tokens[seller.ID],sale+op.path,op.body);code!=500{t.Fatal("expected rollback HTTP 500, got",code)}
				})
				if hits!=1{t.Fatal("failure injection not exercised",hits)}
				assertBusinessOrderState(t,db,id,op.before)
				if stock(t,p.ID)!=op.beforeStock{t.Fatal("rollback changed inventory")}
				ws.command(t,"lives.list",gin.H{},200)
				assertNoBusinessOrderEvent(t,ws,sub)
				if code:=businessHTTPCode(client,server.URL,tokens[seller.ID],sale+op.path,op.body);code!=200{t.Fatal("retry failed",code)}
				assertBusinessOrderState(t,db,id,op.after)
				if stock(t,p.ID)!=op.afterStock{t.Fatal("successful mutation changed stock incorrectly")}
				event:=ws.event(t,sub,"order.changed")
				data:=event["data"].(map[string]interface{})
				if data["order_id"]!=id||data["status"]!=op.after{t.Fatal("wrong post-commit event",event)}
			})
		}
	})

	t.Run("shared websocket supports guest lists, room snapshots and independent authenticated sessions", func(t *testing.T) {
		first, second := dialRealtime(t, server.URL, ""), dialRealtime(t, server.URL, "")
		auth, otherSession := dialRealtime(t, server.URL, tokens[seller.ID]), dialRealtime(t, server.URL, tokens[seller.ID])
		prefix := "WS list " + uuid.NewString()
		all := first.subscribe(t, "lives.subscribe", gin.H{"q": prefix, "status": "all", "sort": "oldest", "page_size": 1})
		open := second.subscribe(t, "lives.subscribe", gin.H{"q": prefix})
		page := func(c *wsTestClient, id string, want int) map[string]interface{} {
			t.Helper()
			for {
				packet := c.event(t, id, "snapshot")
				if packet["error"] != nil {
					t.Fatal(packet)
				}
				data := packet["data"].(map[string]interface{})
				if data["total"] == float64(want) {
					return data
				}
			}
		}
		page(first, all, 0)
		page(second, open, 0)
		idA := auth.command(t, "live.create", gin.H{"title": prefix + "_A"}, 200)["id"].(string)
		created := page(first, all, 1)
		page(second, open, 1)
		entry := created["data"].([]interface{})[0].(map[string]interface{})
		if entry["id"] != idA || entry["seller_username"] != seller.Username {
			t.Fatal(created)
		}
		for _, key := range []string{"email", "password_hash", "user", "phone", "pickup_address"} {
			if entry[key] != nil {
				t.Fatalf("public list leaked %s", key)
			}
		}
		room := first.subscribe(t, "live.subscribe", gin.H{"livestream_id": idA})
		snapshot := first.event(t, room, "snapshot")["data"].(map[string]interface{})
		origin := snapshot["shipping_origin"].(map[string]interface{})
		for _, key := range []string{"phone", "name", "address_line", "latitude", "longitude"} {
			if origin[key] != nil {
				t.Fatalf("public room leaked %s", key)
			}
		}
		idB := otherSession.command(t, "live.create", gin.H{"title": prefix + "XA"}, 200)["id"].(string)
		page(first, all, 2)
		page(second, open, 2)
		for _, invalid := range []gin.H{{"page": 0}, {"page_size": 101}, {"status": "bad"}, {"seller_id": "bad"}, {"q": strings.Repeat("a", 101)}} {
			first.command(t, "lives.list", invalid, 400)
		}
		first.command(t, "live.create", gin.H{"title": "Forbidden"}, 401)
		auth.command(t, "live.end", gin.H{"livestream_id": idA}, 200)
		page(second, open, 1)
		otherSession.command(t, "live.end", gin.H{"livestream_id": idB}, 200)
		page(second, open, 0)
		ended := first.event(t, room, "snapshot")["data"].(map[string]interface{})
		if ended["live"].(map[string]interface{})["status"] != "end" {
			ended = first.event(t, room, "snapshot")["data"].(map[string]interface{})
		}
		if ended["live"].(map[string]interface{})["status"] != "end" {
			t.Fatal("ended live was not pushed")
		}
		reconnect := dialRealtime(t, server.URL, "")
		after := reconnect.subscribe(t, "lives.subscribe", gin.H{"q": prefix, "status": "end"})
		page(reconnect, after, 2)
	})

	t.Run("create live and manage its products", func(t *testing.T) {
		ws := dialRealtime(t, server.URL, tokens[seller.ID])
		response := ws.command(t, "live.create", gin.H{"title": "API integration live"}, 200)
		liveID := response["id"].(string)
		assertJoin := func(id, want string) {
			t.Helper()
			sub := ws.subscribe(t, "live.subscribe", gin.H{"livestream_id": id})
			packet := ws.event(t, sub, "snapshot")
			if want == "join_live_success" {
				if packet["error"] != nil {
					t.Fatal(packet)
				}
			} else if id != liveID && packet["error"] != "livestream_not_found" {
				t.Fatal(packet)
			}
		}
		assertJoin(liveID, "join_live_success")
		assertJoin(uuid.NewString(), "join_live_error")
		var live models.Livestream
		db.First(&live, "id = ?", liveID)
		if live.EndedAt != nil {
			t.Fatal("new live must have NULL ended_at")
		}
		p := product(t, seller.ID, 20)
		foreign := product(t, buyer.ID, 5)
		path := "/api/livestreams/" + liveID + "/products"
		payload := gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 10, "is_pinned": true}
		call(t, seller.ID, "POST", path, gin.H{"product_id": p.ID, "discount_price": -1, "stock_quantity": 1}, 400)
		call(t, seller.ID, "POST", path, gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 0}, 400)
		call(t, buyer.ID, "POST", path, payload, 403)
		call(t, seller.ID, "POST", path, gin.H{"product_id": foreign.ID, "discount_price": 80, "stock_quantity": 1}, 403)
		call(t, seller.ID, "POST", path, payload, 201)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"price": 110, "name": "Updated catalog name"}, 200)
		var attached models.LivestreamProduct
		db.First(&attached, "livestream_id = ? AND product_id = ?", liveID, p.ID)
		if attached.ProductName != p.Name || attached.ProductImage != p.ImageURL || attached.Description != p.Description || !attached.IsPinned {
			t.Fatal("live product metadata was not copied")
		}
		if attached.DiscountPrice != 80 || attached.PriceAtPurchase != 100 {
			t.Fatal("editing catalog product changed live price snapshot")
		}
		call(t, seller.ID, "POST", path, payload, 409)
		if stock(t, p.ID) != 10 {
			t.Fatal("live stock was not reserved from ordinary stock")
		}
		id := order(t, p, &liveID, 2)
		var payment models.Payment
		db.First(&payment, "order_id = ?", id)
		if payment.Amount != 160 {
			t.Fatal("live order did not use discount price")
		}
		call(t, buyer.ID, "DELETE", path+"/"+p.ID, nil, 403)
		call(t, seller.ID, "DELETE", path+"/"+p.ID, nil, 409)
		call(t, buyer.ID, "POST", "/api/orders/"+id+"/cancel", nil, 200)
		paidID := order(t, p, &liveID, 3)
		call(t, seller.ID, "POST", "/api/sales/orders/"+paidID+"/pay", gin.H{"payment_method": "manual"}, 200)
		call(t, seller.ID, "POST", "/api/sales/orders/"+paidID+"/refund", gin.H{"refund_reason": "Test"}, 200)
		call(t, seller.ID, "DELETE", path+"/"+p.ID, nil, 204)
		if stock(t, p.ID) != 20 {
			t.Fatal("removal did not return unsold live allocation")
		}
		ws.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		assertJoin(liveID, "join_live_error")
		call(t, seller.ID, "POST", path, payload, 409)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "livestream_id": liveID, "payment_method": "manual", "expected_total": 80}, 409)
	})

	t.Run("discover livestreams and reconcile live and offline sales", func(t *testing.T) {
		ws := dialRealtime(t, server.URL, tokens[seller.ID])
		liveMessage := func(kind, content string) map[string]interface{} {
			t.Helper()
			command := "live.create"
			payload := gin.H{"title": content}
			if kind == "end_live" {
				command = "live.end"
				payload = gin.H{"livestream_id": content}
			}
			return ws.command(t, command, payload, 200)
		}
		prefix := "Live " + uuid.NewString()
		liveID := liveMessage("create_live", prefix+"_A")["id"].(string)
		otherID := liveMessage("create_live", prefix+"XA")["id"].(string)
		if err := db.Model(&models.Livestream{}).Where("id = ?", liveID).Update("started_at", time.Now().Add(-time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
		query := "/api/livestreams?seller_id=" + seller.ID + "&q=" + url.QueryEscape(prefix)
		list := call(t, "", "GET", query+"&sort=oldest&page_size=1", nil, 200)
		if list["total"] != float64(2) || list["data"].([]interface{})[0].(map[string]interface{})["id"] != liveID {
			t.Fatalf("oldest first: %v", list)
		}
		list = call(t, "", "GET", query+"&page_size=1", nil, 200)
		if list["data"].([]interface{})[0].(map[string]interface{})["id"] != otherID {
			t.Fatalf("newest first: %v", list)
		}
		list = call(t, "", "GET", query+"&sort=oldest&page_size=1&page=2", nil, 200)
		if list["data"].([]interface{})[0].(map[string]interface{})["id"] != otherID {
			t.Fatalf("second page: %v", list)
		}
		literalQuery := "/api/livestreams?q=" + url.QueryEscape(prefix+"_A")
		if list := call(t, "", "GET", literalQuery, nil, 200); list["total"] != float64(1) {
			t.Fatalf("underscore in title must match literally: %v", list)
		}
		for _, filter := range []string{"status=unknown", "sort=price", "seller_id=bad", "product_id=bad", "page_size=101"} {
			call(t, "", "GET", "/api/livestreams?"+filter, nil, 400)
		}
		livePath := "/api/livestreams/" + liveID
		live := call(t, "", "GET", livePath, nil, 200)
		if live["seller_username"] != seller.Username || live["status"] != "start" || live["ended_at"] != nil || live["user"] != nil {
			t.Fatalf("unexpected public live detail: %v", live)
		}
		call(t, "", "GET", "/api/livestreams/"+uuid.NewString()+"/products", nil, 404)
		if list := call(t, "", "GET", livePath+"/products", nil, 200); len(list["data"].([]interface{})) != 0 {
			t.Fatalf("expected empty live product list: %v", list)
		}
		p := product(t, seller.ID, 10)
		call(t, seller.ID, "POST", livePath+"/products", gin.H{"product_id": p.ID, "discount_price": 80, "stock_quantity": 10, "is_pinned": true}, 201)
		catalog := "/api/products?seller_id=" + seller.ID + "&in_stock=true&page_size=100"
		containsProduct := func(list map[string]interface{}) bool {
			for _, row := range list["data"].([]interface{}) {
				if row.(map[string]interface{})["id"] == p.ID {
					return true
				}
			}
			return false
		}
		if containsProduct(call(t, "", "GET", catalog, nil, 200)) {
			t.Fatal("stock reserved for live must not appear in the in-stock catalog")
		}
		if list := call(t, "", "GET", query+"&product_id="+p.ID, nil, 200); list["total"] != float64(1) {
			t.Fatalf("product filter: %v", list)
		}
		list = call(t, "", "GET", livePath+"/products", nil, 200)
		item := list["data"].([]interface{})[0].(map[string]interface{})
		if item["product_id"] != p.ID || item["original_price"] != float64(100) || item["discount_price"] != float64(80) || item["is_pinned"] != true {
			t.Fatalf("live product snapshot: %v", item)
		}
		paidID := order(t, p, &liveID, 2)
		call(t, seller.ID, "POST", "/api/sales/orders/"+paidID+"/pay", gin.H{"payment_method": "manual"}, 200)
		pendingID := order(t, p, &liveID, 3)
		liveMessage("end_live", liveID)
		endedAt := call(t, "", "GET", livePath, nil, 200)["ended_at"]
		liveMessage("end_live", liveID)
		if stock(t, p.ID) != 5 || endedAt == nil || call(t, "", "GET", livePath, nil, 200)["ended_at"] != endedAt {
			t.Fatal("ending live must return free stock once and preserve ended_at")
		}
		if list := call(t, "", "GET", literalQuery, nil, 200); list["total"] != float64(0) {
			t.Fatalf("ended live must not appear in default list: %v", list)
		}
		for _, status := range []string{"end", "all"} {
			if list := call(t, "", "GET", literalQuery+"&status="+status, nil, 200); list["total"] != float64(1) {
				t.Fatalf("status %s: %v", status, list)
			}
		}
		if !containsProduct(call(t, "", "GET", catalog, nil, 200)) {
			t.Fatal("stock returned by end_live must be visible in the offline catalog")
		}
		offline := call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 4, "payment_method": "manual", "expected_total": 400}, 201)
		offlineID := offline["order_id"].(string)
		if offline["total_amount"] != float64(400) || stock(t, p.ID) != 1 {
			t.Fatalf("offline purchase must use catalog price and stock: %v", offline)
		}
		call(t, buyer.ID, "POST", "/api/orders/"+pendingID+"/cancel", nil, 200)
		call(t, buyer.ID, "POST", "/api/sales/orders/"+paidID+"/refund", gin.H{"refund_reason": "Test refund"}, 403)
		call(t, seller.ID, "POST", "/api/sales/orders/"+paidID+"/refund", gin.H{"refund_reason": "Test refund"}, 200)
		if stock(t, p.ID) != 6 {
			t.Fatal("live cancellation and refund after end must restore catalog stock")
		}
		assertOrders := func(actor, path, wantID, wantStatus string, offlineOnly bool) {
			t.Helper()
			list := call(t, actor, "GET", path, nil, 200)
			found := false
			for _, row := range list["data"].([]interface{}) {
				entry := row.(map[string]interface{})
				if entry["status"] != wantStatus || (entry["livestream_id"] == nil) != offlineOnly {
					t.Fatalf("wrong order for %s: %v", path, entry)
				}
				found = found || entry["id"] == wantID
			}
			if !found {
				t.Fatalf("expected order %s in %s: %v", wantID, path, list)
			}
		}
		assertOrders(buyer.ID, "/api/orders?channel=offline&status=pending", offlineID, "pending", true)
		assertOrders(buyer.ID, "/api/orders?channel=live&status=refunded", paidID, "refunded", false)
		assertOrders(seller.ID, "/api/sales/offline?status=pending", offlineID, "pending", true)
		assertOrders(seller.ID, "/api/sales/orders?channel=live&status=refunded", paidID, "refunded", false)
		assertOrders(seller.ID, "/api/sales/orders?channel=offline&status=pending", offlineID, "pending", true)
		call(t, seller.ID, "GET", "/api/sales/orders/"+paidID, nil, 200)
		call(t, buyer.ID, "GET", "/api/sales/orders/"+paidID, nil, 404)
		call(t, seller.ID, "GET", "/api/sales/orders?channel=unknown", nil, 400)
		if list := call(t, buyer.ID, "GET", "/api/sales/offline", nil, 200); list["total"] != float64(0) {
			t.Fatalf("buyer received another seller's sales: %v", list)
		}
		call(t, buyer.ID, "GET", "/api/orders?channel=unknown", nil, 400)
		call(t, seller.ID, "GET", "/api/sales/offline?status=unknown", nil, 400)
		for _, actorPath := range [][2]string{{buyer.ID, "/api/orders/"}, {seller.ID, "/api/sales/offline/"}} {
			detail := call(t, actorPath[0], "GET", actorPath[1]+offlineID, nil, 200)
			line := detail["items"].([]interface{})[0].(map[string]interface{})
			payment := detail["payment"].(map[string]interface{})
			if detail["livestream_id"] != nil || line["product_id"] != p.ID || line["name"] != p.Name || line["quantity"] != float64(4) || line["price_at_purchase"] != float64(100) || payment["payment_method"] != "manual" {
				t.Fatalf("offline order detail: %v", detail)
			}
		}
		call(t, buyer.ID, "GET", "/api/sales/offline/"+offlineID, nil, 404)
		call(t, seller.ID, "GET", "/api/orders/"+offlineID, nil, 404)
		call(t, seller.ID, "GET", "/api/sales/offline/"+paidID, nil, 404)
		call(t, seller.ID, "DELETE", livePath+"/products/"+p.ID, nil, 204)
		if stock(t, p.ID) != 6 {
			t.Fatal("removing an ended allocation must not restore stock again")
		}
	})

	t.Run("comments use shared websocket rooms and persist Mongo before acknowledgement", func(t *testing.T) {
		if os.Getenv("TEST_MONGO_URI") == "" {
			t.Skip("set TEST_MONGO_URI for Mongo WebSocket comment tests")
		}
		create := func() string {
			t.Helper()
			live := models.Livestream{ID: uuid.NewString(), SellerID: seller.ID, Title: "WS comments", Status: "start", StartedAt: time.Now()}
			if err := db.Create(&live).Error; err != nil {
				t.Fatal(err)
			}
			return live.ID
		}
		liveID, otherLive := create(), create()
		sender, viewer, isolated := dialRealtime(t, server.URL, tokens[buyer.ID]), dialRealtime(t, server.URL, tokens[seller.ID]), dialRealtime(t, server.URL, tokens[other.ID])
		anonymous := dialRealtime(t, server.URL, "")
		anonymous.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": "Hi"}, 401)
		sender.command(t, "comments.subscribe", gin.H{"livestream_id": liveID, "after": "-1"}, 400)
		room := viewer.subscribe(t, "comments.subscribe", gin.H{"livestream_id": liveID, "after": "0"})
		if rows := viewer.event(t, room, "snapshot")["data"].(map[string]interface{})["data"].([]interface{}); len(rows) != 0 {
			t.Fatal(rows)
		}
		isolatedRoom := isolated.subscribe(t, "comments.subscribe", gin.H{"livestream_id": otherLive})
		isolated.event(t, isolatedRoom, "snapshot")
		sender.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": "   "}, 400)
		sender.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": strings.Repeat("ệ", 301)}, 400)
		first := sender.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": "  Hàng còn không?  ", "username": "fake", "sender_id": other.ID}, 200)
		if first["content"] != "Hàng còn không?" || first["username"] != buyer.Username {
			t.Fatal(first)
		}
		pushed := viewer.event(t, room, "comment.created")["data"].(map[string]interface{})
		if pushed["id"] != first["id"] {
			t.Fatal("live comment was not pushed")
		}
		var doc models.LivestreamComment
		if err := config.ChatCollection.FindOne(context.Background(), bson.M{"_id": "live-comment:" + liveID + ":" + first["id"].(string)}).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		if doc.Content != first["content"] || doc.UserID != buyer.ID {
			t.Fatal("ack came before durable Mongo write or trusted forged sender")
		}
		second := sender.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": "Tin tiếp theo"}, 200)
		viewer.event(t, room, "comment.created")
		reconnect := dialRealtime(t, server.URL, tokens[buyer.ID])
		resume := reconnect.subscribe(t, "comments.subscribe", gin.H{"livestream_id": liveID, "after": first["id"]})
		history := reconnect.event(t, resume, "snapshot")["data"].(map[string]interface{})
		if len(history["data"].([]interface{})) != 1 || history["next_cursor"] != second["id"] {
			t.Fatal("reconnect cursor did not recover history", history)
		}
		isolated.command(t, "lives.list", gin.H{}, 200)
		for _, packet := range isolated.inbox {
			if packet["event"] == "comment.created" {
				t.Fatal("comment leaked across rooms")
			}
		}
		viewer.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		sender.command(t, "comments.send", gin.H{"livestream_id": liveID, "content": "Ended"}, 409)
		obsolete, err := client.Get(server.URL + "/api/livestreams/" + liveID + "/comments")
		if err != nil {
			t.Fatal(err)
		}
		obsolete.Body.Close()
		if obsolete.StatusCode != 404 {
			t.Fatal("obsolete HTTP comments endpoint still registered")
		}
		if db.Migrator().HasTable("livestream_comments") {
			t.Fatal("comments created SQL content storage")
		}
	})

	t.Run("LiveKit grants and ending a room", func(t *testing.T) {
		live := models.Livestream{ID: uuid.NewString(), SellerID: seller.ID, Title: "Video permissions", Status: "start", StartedAt: time.Now()}
		if err := db.Create(&live).Error; err != nil {
			t.Fatal(err)
		}
		path := "/api/livestreams/" + live.ID
		publisher := gin.H{"role": "publisher"}
		viewer := gin.H{"role": "viewer"}
		call(t, "", "POST", path+"/media-token", viewer, 401)
		call(t, buyer.ID, "POST", path+"/media-token", publisher, 403)
		call(t, buyer.ID, "POST", path+"/media-token", gin.H{"role": "admin"}, 400)
		call(t, buyer.ID, "POST", path+"/media-token", viewer, 503)
		const secret = "isolated-livekit-test-secret"
		parse := func(raw string) (jwt.MapClaims, error) {
			token, err := jwt.Parse(raw, func(*jwt.Token) (interface{}, error) { return []byte(secret), nil }, jwt.WithIssuer("testkey"), jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
			if err != nil {
				return nil, err
			}
			return token.Claims.(jwt.MapClaims), nil
		}
		cleanupRequests := make(chan string, 2)
		media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				Room string `json:"room"`
			}
			claims, err := parse(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if err != nil || r.Method != http.MethodPost || r.URL.Path != "/twirp/livekit.RoomService/DeleteRoom" || json.NewDecoder(r.Body).Decode(&input) != nil {
				http.Error(w, "unexpected room request", 400)
				return
			}
			grant, _ := claims["video"].(map[string]interface{})
			if grant["roomCreate"] != true || grant["roomJoin"] != nil {
				http.Error(w, "invalid admin grant", 403)
				return
			}
			cleanupRequests <- input.Room
			w.WriteHeader(http.StatusOK)
		}))
		defer media.Close()
		t.Setenv("LIVEKIT_URL", "wss://video.example.invalid")
		t.Setenv("LIVEKIT_API_URL", media.URL)
		t.Setenv("LIVEKIT_API_KEY", "testkey")
		t.Setenv("LIVEKIT_API_SECRET", secret)
		receive := func(user string, input gin.H, publish bool) string {
			t.Helper()
			result := call(t, user, "POST", path+"/media-token", input, 200)
			claims, err := parse(result["token"].(string))
			if err != nil {
				t.Fatal(err)
			}
			grant := claims["video"].(map[string]interface{})
			if result["url"] != "wss://video.example.invalid" || grant["room"] != "livemart-"+live.ID || grant["roomJoin"] != true || grant["canPublish"] != publish || grant["canSubscribe"] == publish || grant["canPublishData"] != false || grant["roomCreate"] != nil {
				t.Fatalf("unexpected media grant: %v", grant)
			}
			if publish && fmt.Sprint(grant["canPublishSources"]) != "[camera microphone]" {
				t.Fatalf("unexpected sources: %v", grant)
			}
			return claims["sub"].(string)
		}
		publisherID:=receive(seller.ID,publisher,true)
		if !strings.HasPrefix(publisherID,"seller-")||publisherID=="seller-"+seller.ID||receive(seller.ID,publisher,true)!=publisherID{
			t.Fatal("publisher identity not opaque and stable")
		}
		if receive(buyer.ID, viewer, false) == receive(buyer.ID, viewer, false) {
			t.Fatal("viewer tabs must have independent identities")
		}
		call(t, buyer.ID, "POST", path+"/end", nil, 403)
		result := call(t, seller.ID, "POST", path+"/end", nil, 200)
		if result["status"] != "end" || result["media_closed"] != true || <-cleanupRequests != "livemart-"+live.ID {
			t.Fatalf("unexpected end response: %v", result)
		}
		call(t, seller.ID, "POST", path+"/media-token", publisher, 409)
		call(t, buyer.ID, "POST", path+"/media-token", viewer, 409)
	})

	t.Run("media bindings revoke sessions and fence publisher takeover",func(t *testing.T){
		ctx:=context.Background()
		const secret="media-binding-test-secret"
		var mu sync.Mutex
		var participants []gin.H
		var removed []string
		var failRemoval bool
		live,err:=services.CreateLivestream(ctx,seller.ID,"Bound media")
		if err!=nil{t.Fatal(err)}
		room:="livemart-"+live.ID
		media:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body)!=nil{w.WriteHeader(400);return}
			token,err:=jwt.Parse(strings.TrimPrefix(r.Header.Get("Authorization"),"Bearer "),func(*jwt.Token)(interface{},error){return []byte(secret),nil},jwt.WithValidMethods([]string{"HS256"}))
			if err!=nil||!token.Valid{w.WriteHeader(401);return}
			grant:=token.Claims.(jwt.MapClaims)["video"].(map[string]interface{})
			mu.Lock();defer mu.Unlock()
			switch{
			case strings.HasSuffix(r.URL.Path,"ListParticipants"):
				if grant["roomAdmin"]!=true||grant["room"]!=body["room"]{t.Error("wrong list grant");w.WriteHeader(403);return}
				rows:=[]gin.H{}
				if body["room"]==room{rows=participants}
				json.NewEncoder(w).Encode(gin.H{"participants":rows})
			case strings.HasSuffix(r.URL.Path,"RemoveParticipant"):
				if grant["roomAdmin"]!=true||grant["room"]!=room||body["room"]!=room{t.Error("wrong remove grant");w.WriteHeader(403);return}
				removed=append(removed,body["identity"])
				if failRemoval{w.WriteHeader(503);return}
				io.WriteString(w,"{}")
			case strings.HasSuffix(r.URL.Path,"DeleteRoom"):
				io.WriteString(w,"{}")
			default:t.Error("unexpected media request");w.WriteHeader(400)
			}
		}))
		defer media.Close()
		t.Setenv("LIVEKIT_URL","wss://fixture.invalid")
		t.Setenv("LIVEKIT_API_URL",media.URL)
		t.Setenv("LIVEKIT_API_KEY","fixture-key")
		t.Setenv("LIVEKIT_API_SECRET",secret)
		identity:=func(token string)string{
			t.Helper()
			parsed,err:=jwt.Parse(token,func(*jwt.Token)(interface{},error){return []byte(secret),nil},jwt.WithValidMethods([]string{"HS256"}),jwt.WithExpirationRequired())
			if err!=nil{t.Fatal(err)}
			claims:=parsed.Claims.(jwt.MapClaims)
			if claims["exp"].(float64)-claims["nbf"].(float64)>90{t.Fatal("media TTL exceeded")}
			return claims["sub"].(string)
		}
		path:="/api/livestreams/"+live.ID+"/media-token"
		first:=identity(call(t,seller.ID,"POST",path,gin.H{"role":"publisher"},200)["token"].(string))
		// Two new app sessions, without revoking the existing fixture tokens.
		alt,err:=session.Create(ctx,seller,"127.0.0.1","media-alt")
		if err!=nil{t.Fatal(err)}
		view,err:=session.Create(ctx,buyer,"127.0.0.1","media-view")
		if err!=nil{t.Fatal(err)}
		altWS:=dialRealtime(t,server.URL,alt.Access)
		defer altWS.conn.Close()
		second:=identity(altWS.command(t,"live.media",gin.H{"livestream_id":live.ID,"role":"publisher"},200)["token"].(string))
		if first==second||strings.Contains(second,alt.SessionID)||strings.Contains(second,seller.ID){t.Fatal("publisher takeover did not rotate opaque generation")}
		viewWS:=dialRealtime(t,server.URL,view.Access)
		defer viewWS.conn.Close()
		v1:=identity(viewWS.command(t,"live.media",gin.H{"livestream_id":live.ID,"role":"viewer"},200)["token"].(string))
		v2:=identity(viewWS.command(t,"live.media",gin.H{"livestream_id":live.ID,"role":"viewer"},200)["token"].(string))
		keep:=identity(call(t,buyer.ID,"POST",path,gin.H{"role":"viewer"},200)["token"].(string))
		if v1==v2||strings.Contains(v1,view.SessionID){t.Fatal("viewer identities not isolated")}
		var count int64
		if err:=db.Model(&models.LiveMediaBinding{}).Where("livestream_id=? AND session_id=?",live.ID,view.SessionID).Count(&count).Error;err!=nil||count!=1{t.Fatal("viewer tabs created redundant binding rows",count,err)}
		if _,err:=services.CreateLiveMediaSession(ctx,live.ID,seller.ID,view.SessionID,true);err==nil||err.Error()!="invalid_session"{t.Fatal("cross-account session accepted",err)}
		if err:=session.Revoke(ctx,buyer.ID,view.SessionID,view.SessionID);err!=nil{t.Fatal(err)}
		if _,err:=services.CreateLiveMediaSession(ctx,live.ID,buyer.ID,view.SessionID,false);err==nil||err.Error()!="invalid_session"{t.Fatal("revoked session issued media",err)}
		if code:=businessHTTPCode(client,server.URL,view.Access,path,`{"role":"viewer"}`);code!=401{t.Fatal("revoked HTTP access",code)}
		// Reuse another room's viewer identity to check room binding.
		foreign,err:=services.CreateLivestream(ctx,seller.ID,"Other bound room")
		if err!=nil{t.Fatal(err)}
		cross:=identity(call(t,buyer.ID,"POST","/api/livestreams/"+foreign.ID+"/media-token",gin.H{"role":"viewer"},200)["token"].(string))
		track:=func(id string)gin.H{return gin.H{"identity":id,"state":"ACTIVE","tracks":[]gin.H{{"source":"CAMERA"}}}}
		mu.Lock()
		participants=[]gin.H{track(first),track(second),track(v1),track(v2),track(keep),track(cross),track("seller-"+seller.ID)}
		failRemoval=true
		mu.Unlock()
		// Other active fixtures should not expire while this test reconciles.
		now:=time.Now().Truncate(time.Second)
		db.Model(&models.Livestream{}).Where("id <> ? AND status = ?",live.ID,"start").Update("signal_expires_at",now.Add(time.Hour))
		scan:=func(at time.Time,want []string){
			t.Helper()
			if err:=services.ReconcileLivestreams(ctx,at);err!=nil{t.Fatal(err)}
			mu.Lock();got:=append([]string(nil),removed...);removed=nil;mu.Unlock()
			if len(got)!=len(want){t.Fatal("wrong media removals",got,want)}
			for _,id:=range want{found:=false;for _,actual:=range got{if actual==id{found=true;break}};if !found{t.Fatal("missing removal",id)}}
		}
		want:=[]string{first,v1,v2,cross,"seller-"+seller.ID}
		scan(now,want)
		mu.Lock();failRemoval=false;mu.Unlock()
		scan(now.Add(time.Second),want) // retries after failure
		scan(now.Add(2*time.Second),want) // cached token replay still rejected by polling
		var row models.Livestream
		if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil||row.LastSignalAt==nil||!row.LastSignalAt.Equal(now.Add(2*time.Second)){t.Fatal("valid publisher did not renew",row,err)}
		// Switch back: the old generation must not regain authorization.
		third:=identity(call(t,seller.ID,"POST",path,gin.H{"role":"publisher"},200)["token"].(string))
		if third==first||third==second{t.Fatal("old publisher generation reactivated")}
		mu.Lock();participants=[]gin.H{track(first),track(second),track(third),track(keep)};mu.Unlock()
		scan(now.Add(3*time.Second),[]string{first,second})
		// Revoke the alternative publisher session without ending the user's
		// valid current publisher and confirm only its cached token is removed.
		if err:=session.Revoke(ctx,seller.ID,alt.SessionID,alt.SessionID);err!=nil{t.Fatal(err)}
		scan(now.Add(4*time.Second),[]string{first,second})
		// Issue a current generation for another session, then revoke
		// that very session. Its identity still matches the live pointer,
		// so this specifically tests session validation, not old generation.
		last,err:=session.Create(ctx,seller,"127.0.0.1","media-current")
		if err!=nil{t.Fatal(err)}
		current,err:=services.CreateLiveMediaSession(ctx,live.ID,seller.ID,last.SessionID,true)
		if err!=nil{t.Fatal(err)}
		fourth:=identity(current.Token)
		mu.Lock();participants=[]gin.H{track(fourth),track(keep)};mu.Unlock()
		scan(now.Add(5*time.Second),nil)
		if err:=session.Revoke(ctx,seller.ID,last.SessionID,last.SessionID);err!=nil{t.Fatal(err)}
		if _,err:=services.CreateLiveMediaSession(ctx,live.ID,seller.ID,last.SessionID,true);err==nil||err.Error()!="invalid_session"{t.Fatal("revoked publisher received token",err)}
		scan(now.Add(6*time.Second),[]string{fourth})
		if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil||row.LastSignalAt==nil||!row.LastSignalAt.Equal(now.Add(5*time.Second)){t.Fatal("revoked current publisher renewed",row,err)}
		if err:=db.Model(&models.Livestream{}).Where("id=?",live.ID).Update("signal_expires_at",now.Add(7*time.Second)).Error;err!=nil{t.Fatal(err)}
		scan(now.Add(8*time.Second),[]string{fourth})
		if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil||row.Status!="end"{t.Fatal("revoked publisher kept live alive",row,err)}
	})
	t.Run("checkout uses seller origin and snapshots delivery fees", func(t *testing.T) {
		carrier.same, carrier.other = 25000, 40000
		defer func() { carrier.same, carrier.other = 0, 0 }()
		pickup := gin.H{"name": "Pickup contact", "phone": "0901234567", "province_code": "1", "ward": "Phường shop", "address_line": "Shop address"}
		body := gin.H{"pickup_address": pickup, "same_province_fee": 25000, "other_province_fee": 40000}
		call(t, seller.ID, "PUT", "/api/sales/shipping-settings", body, 200)
		t.Cleanup(func() {
			db.Model(&models.ShippingSettings{}).Where("seller_id = ?", seller.ID).Updates(map[string]interface{}{"same_province_fee": 0, "other_province_fee": 0, "free_shipping_from": nil})
		})
		p := product(t, seller.ID, 20)
		requestID := uuid.NewString()
		pinned := gin.H{}
		for key, value := range deliveryFixture {
			pinned[key] = value
		}
		pinned["latitude"] = 21.028511
		pinned["longitude"] = 105.804817
		input := gin.H{"product_id": p.ID, "quantity": 2, "payment_method": "cod", "delivery": pinned, "request_id": requestID, "note": "Call first"}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["items_subtotal"] != float64(200) || quote["shipping_fee"] != float64(25000) || quote["total_amount"] != float64(25200) {
			t.Fatal("wrong local shipping quote", quote)
		}
		wrong := gin.H{}
		for key, value := range input {
			wrong[key] = value
		}
		wrong["expected_total"] = 1
		call(t, buyer.ID, "POST", "/api/orders", wrong, 409)
		if stock(t, p.ID) != 20 {
			t.Fatal("stale quote deducted stock")
		}
		input["expected_total"] = quote["total_amount"]
		placed := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		again := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		if placed["order_id"] != again["order_id"] || stock(t, p.ID) != 18 {
			t.Fatal("idempotent checkout duplicated order/stock")
		}
		input["quantity"] = 3
		call(t, buyer.ID, "POST", "/api/orders", input, 409)
		input["quantity"] = 2
		detail := call(t, buyer.ID, "GET", "/api/orders/"+placed["order_id"].(string), nil, 200)
		if detail["payment"].(map[string]interface{})["amount"] != float64(25200) {
			t.Fatal("payment excluded shipping")
		}
		recipient := detail["delivery"].(map[string]interface{})["recipient"].(map[string]interface{})
		if recipient["name"] != "Test receiver" || recipient["address_line"] != "12 Đường thử nghiệm" || recipient["latitude"] != 21.028511 || recipient["longitude"] != 105.804817 {
			t.Fatal("delivery snapshot missing")
		}
		body["same_province_fee"] = 90000
		pickup["address_line"] = "New shop"
		call(t, seller.ID, "PUT", "/api/sales/shipping-settings", body, 200)
		saved := call(t, buyer.ID, "GET", "/api/orders/"+placed["order_id"].(string), nil, 200)
		if saved["shipping_fee"] != float64(25000) || saved["delivery"].(map[string]interface{})["pickup"].(map[string]interface{})["address_line"] != "Shop address" {
			t.Fatal("shop changes mutated old order")
		}
		remote := gin.H{}
		for key, value := range deliveryFixture {
			remote[key] = value
		}
		remote["province_code"] = "79"
		remote["carrier_province_id"], remote["carrier_district_id"], remote["carrier_ward_code"] = 79, 7900, "ward-7900"
		input["delivery"] = remote
		input["request_id"] = uuid.NewString()
		delete(input, "expected_total")
		remoteQuote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if remoteQuote["shipping_fee"] != float64(40000) {
			t.Fatal("wrong inter-province fee", remoteQuote)
		}
		body["free_shipping_from"] = 100
		call(t, seller.ID, "PUT", "/api/sales/shipping-settings", body, 200)
		free := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if free["shipping_fee"] != float64(40000) {
			t.Fatal("seller setting changed the carrier quote")
		}
		call(t, other.ID, "GET", "/api/orders/"+placed["order_id"].(string), nil, 404)
		call(t, seller.ID, "GET", "/api/sales/orders/"+placed["order_id"].(string), nil, 200)
	})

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
		input := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "livestream_id": live.ID, "delivery": area}
		quote := call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(25000) || quote["shipping"].(map[string]interface{})["quote_only"] != true {
			t.Fatal("not a carrier-only quote", quote)
		}
		input["payment_method"] = "cod"
		call(t, buyer.ID, "POST", "/api/orders", input, 400)
		input["delivery"], input["expected_total"] = deliveryFixture, quote["total_amount"]
		created := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		detail := call(t, buyer.ID, "GET", "/api/orders/"+created["order_id"].(string), nil, 200)
		shipping := detail["delivery"].(map[string]interface{})["shipping"].(map[string]interface{})
		if shipping["provider"] != "ghn" || shipping["environment"] != "staging" || shipping["quote_only"] != true || detail["payment"].(map[string]interface{})["amount"] != float64(25080) {
			t.Fatal("missing quote snapshot", detail)
		}
		call(t, other.ID, "PUT", path+"/pickup", gin.H{"pickup_address": deliveryFixture, "shipping_rates": gin.H{"same_province_fee": 0, "other_province_fee": 0}}, 200)
		quote = call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		if quote["shipping_fee"] != float64(25000) {
			t.Fatal("seller overwrote carrier fee")
		}
	})

	t.Run("automatic station origin and inventory or order changes reach only authorized subscribers", func(t *testing.T) {
		sellerWS, buyerWS, otherWS := dialRealtime(t, server.URL, tokens[seller.ID]), dialRealtime(t, server.URL, tokens[buyer.ID]), dialRealtime(t, server.URL, tokens[other.ID])
		liveID := sellerWS.command(t, "live.create", gin.H{"title": "Automatic drop-off"}, 200)["id"].(string)
		room := buyerWS.subscribe(t, "live.subscribe", gin.H{"livestream_id": liveID})
		buyerWS.event(t, room, "snapshot")
		pickup := gin.H{"name": "Seller contact", "phone": "0901234567", "province_code": "1", "carrier_province_id": 1, "carrier_district_id": 100, "latitude": 21.028511, "longitude": 105.804817, "use_nearest_station": true}
		selected := sellerWS.command(t, "shipping.pickup.save", gin.H{"livestream_id": liveID, "pickup_address": pickup}, 200)["pickup_address"].(map[string]interface{})
		if selected["station_id"] != float64(1888) || selected["address_line"] != "10 Đường bưu cục" {
			t.Fatal("BE did not choose nearest verified station", selected)
		}
		buyerWS.command(t, "shipping.pickup.save", gin.H{"livestream_id": liveID, "pickup_address": pickup}, 403)
		p := product(t, seller.ID, 6)
		sellerWS.command(t, "live.products.add", gin.H{"livestream_id": liveID, "product_id": p.ID, "discount_price": 80, "stock_quantity": 4}, 200)
		buyerOrders := buyerWS.subscribe(t, "orders.subscribe", gin.H{})
		sellerOrders := sellerWS.subscribe(t, "orders.subscribe", gin.H{})
		otherWS.subscribe(t, "orders.subscribe", gin.H{"user_id": buyer.ID})
		placed := call(t, buyer.ID, "POST", "/api/orders", gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "livestream_id": liveID, "payment_method": "cod", "delivery": deliveryFixture, "expected_total": 80}, 201)
		for _, sub := range []struct {
			client *wsTestClient
			id     string
		}{{buyerWS, buyerOrders}, {sellerWS, sellerOrders}} {
			event := sub.client.event(t, sub.id, "order.changed")
			data := event["data"].(map[string]interface{})
			if data["order_id"] != placed["order_id"] || data["recipient"] != nil {
				t.Fatal("wrong private order notification", event)
			}
		}
		for {
			event := buyerWS.event(t, room, "snapshot")
			data := event["data"].(map[string]interface{})
			products := data["products"].(map[string]interface{})["data"].([]interface{})
			if len(products) > 0 && products[0].(map[string]interface{})["stock_quantity"] == float64(3) {
				break
			}
		}
		otherWS.command(t, "lives.list", gin.H{}, 200)
		for _, event := range otherWS.inbox {
			if event["event"] == "order.changed" {
				t.Fatal("order event leaked to another account")
			}
		}
		assertLegacySocketRejected(t, server.URL, "/api/livestreams/ws")
		for _, path := range []string{"/api/auth/ws", "/api/shipping/provinces"} {
			response, err := client.Get(server.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 404 {
				t.Fatalf("obsolete transport still exposed: %s", path)
			}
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
		input := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "delivery": gin.H{"province_code": "1", "carrier_province_id": 79, "carrier_district_id": 7900, "carrier_ward_code": "ward-7900"}}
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
		input := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture, "expected_total": 100}
		config.ShippingProvider = nil
		t.Setenv("GHN_TOKEN", "")
		t.Setenv("GHN_SHOP_ID", "")
		defer func() { config.ShippingProvider = carrier; carrier.failure = nil }()
		status := rpc(t, buyer.ID, "shipping.status", gin.H{}, 200)
		if status["configured"] != false {
			t.Fatal("missing credentials reported configured")
		}
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 503)
		call(t, buyer.ID, "POST", "/api/orders", input, 503)
		config.ShippingProvider = carrier
		carrier.failure = errors.New("shipping_unavailable")
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 502)
		call(t, buyer.ID, "POST", "/api/orders", input, 502)
		if stock(t, p.ID) != 3 {
			t.Fatal("failed quote deducted stock")
		}
	})

	t.Run("parcel validation and quote snapshot changes are checked before mutation", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"parcel": gin.H{"weight_grams": 0, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, 400)
		call(t, buyer.ID, "PATCH", "/api/products/"+p.ID, gin.H{"parcel": gin.H{"weight_grams": 600, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, 403)
		input := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture, "expected_total": 100}
		db.Model(&models.Product{}).Where("id = ?", p.ID).Update("parcel_weight_grams", 0)
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 409)
		db.Model(&models.Product{}).Where("id = ?", p.ID).Update("parcel_weight_grams", 500)
		carrier.beforeQuote = func() { db.Model(&models.Product{}).Where("id = ?", p.ID).Update("price", 101) }
		defer func() { carrier.beforeQuote = nil }()
		call(t, buyer.ID, "POST", "/api/orders", input, 409)
		if stock(t, p.ID) != 5 {
			t.Fatal("changed quote mutated stock")
		}
	})

	t.Run("idempotent local order retry does not call the carrier again", func(t *testing.T) {
		p := product(t, seller.ID, 2)
		input := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture, "request_id": uuid.NewString(), "expected_total": 100}
		created := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		before := carrier.calls.Load()
		carrier.failure = errors.New("shipping_unavailable")
		defer func() { carrier.failure = nil }()
		again := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		if created["order_id"] != again["order_id"] || carrier.calls.Load() != before || stock(t, p.ID) != 1 {
			t.Fatal("retry duplicated carrier call/order")
		}
	})

	t.Run("order idempotency key required and canonical", func(t *testing.T) {
		p := product(t, seller.ID, 1)
		input := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture}
		before := carrier.calls.Load()
		out := call(t, buyer.ID, "POST", "/api/orders", input, 400)
		if out["error"] != "request_id_required" { t.Fatal("missing key", out) }
		for _, bad := range []string{"not-a-uuid", uuid.Nil.String()} {
			input["request_id"] = bad
			out = call(t, buyer.ID, "POST", "/api/orders", input, 400)
			if out["error"] != "invalid_checkout_request" { t.Fatal("invalid key", out) }
		}
		if carrier.calls.Load() != before || stock(t, p.ID) != 1 { t.Fatal("invalid key reached checkout") }
		delete(input, "request_id")
		call(t, buyer.ID, "POST", "/api/orders/quote", input, 200)
		key := uuid.NewString()
		input["request_id"] = key
		input["expected_total"] = 100
		placed := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		before = carrier.calls.Load()
		input["request_id"] = strings.ToUpper(key)
		input["product_id"] = strings.ToUpper(p.ID)
		replay := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		if replay["order_id"] != placed["order_id"] || stock(t, p.ID) != 0 || carrier.calls.Load() != before {
			t.Fatal("canonical replay failed", replay)
		}
		input["quantity"] = 2
		conflict := call(t, buyer.ID, "POST", "/api/orders", input, 409)
		if conflict["error"] != "duplicate_request_conflict" { t.Fatal("different payload reused key", conflict) }
	})
	t.Run("confirmed money and independently priced live checkout", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"price":100000.01}, 200)
		live,err:=services.CreateLivestream(context.Background(),seller.ID,"Independent live price")
		if err!=nil{t.Fatal(err)}
		path:="/api/livestreams/"+live.ID+"/products"
		call(t,seller.ID,"POST",path,gin.H{"product_id":p.ID,"discount_price":150000.03,"stock_quantity":3},201)
		var allocation models.LivestreamProduct
		if err=db.Take(&allocation,"livestream_id = ? AND product_id = ?",live.ID,p.ID).Error;err!=nil||allocation.DiscountPrice!=150000.03||allocation.PriceAtPurchase!=100000.01{t.Fatal("independent live price rejected or changed",allocation,err)}
		carrier.same,carrier.other=25000,40000
		defer func(){carrier.same,carrier.other=0,0}()
		key:=uuid.NewString()
		input:=gin.H{"request_id":key,"product_id":p.ID,"livestream_id":live.ID,"quantity":2,"payment_method":"cod","delivery":deliveryFixture}
		before:=carrier.calls.Load()
		out:=call(t,buyer.ID,"POST","/api/orders",input,400)
		if out["error"]!="expected_total_required"{t.Fatal("missing total accepted",out)}
		input["expected_total"]=325000.061
		out=call(t,buyer.ID,"POST","/api/orders",input,400)
		if out["error"]!="invalid_checkout_request"||carrier.calls.Load()!=before{t.Fatal("fractional cent reached carrier",out)}
		delete(input,"expected_total")
		quote:=call(t,buyer.ID,"POST","/api/orders/quote",input,200)
		if quote["unit_price"]!=150000.03||quote["items_subtotal"]!=300000.06||quote["shipping_fee"]!=25000.0||quote["total_amount"]!=325000.06{t.Fatal("wrong exact total",quote)}
		input["expected_total"]=325000.05
		call(t,buyer.ID,"POST","/api/orders",input,409)
		// Requote when the carrier fee changes.
		carrier.same=25001
		input["expected_total"]=quote["total_amount"]
		call(t,buyer.ID,"POST","/api/orders",input,409)
		carrier.same=25000
		var count int64
		if err=db.Model(&models.Order{}).Where("user_id=? AND request_key=?",buyer.ID,key).Count(&count).Error;err!=nil||count!=0{t.Fatal("unconfirmed checkout wrote order",count,err)}
		if err=db.Take(&allocation,"id = ?",allocation.ID).Error;err!=nil||allocation.StockQuantity!=3{t.Fatal("unconfirmed checkout deducted stock",err)}
		input["price"],input["total_amount"],input["shipping_fee"]=1,1,0
		placed:=call(t,buyer.ID,"POST","/api/orders",input,201)
		id:=placed["order_id"].(string)
		var row models.Order
		if err=db.Take(&row,"id = ?",id).Error;err!=nil||row.TotalAmount!=325000.06||row.ItemsSubtotal==nil||*row.ItemsSubtotal!=300000.06||row.ShippingFee==nil||*row.ShippingFee!=25000{t.Fatal("client modified amount or rounding",row,err)}
		assertBusinessOrderState(t,db,id,"pending")
		var item models.OrderItem
		if err=db.Take(&item,"order_id = ?",id).Error;err!=nil||item.PriceAtPurchase!=150000.03||item.Quantity!=2{t.Fatal("wrong purchase snapshot",item,err)}
		var delivery models.OrderDelivery
		if err=db.Take(&delivery,"order_id = ?",id).Error;err!=nil||delivery.Shipping==nil||delivery.Shipping.TotalFee!=25000{t.Fatal("wrong shipping snapshot",err)}
		before=carrier.calls.Load()
		input["expected_total"]=325000.05
		out=call(t,buyer.ID,"POST","/api/orders",input,409)
		if out["error"]!="checkout_changed"||carrier.calls.Load()!=before{t.Fatal("replay accepted different confirmed amount",out)}
		input["expected_total"]=325000.06
		call(t,buyer.ID,"POST","/api/orders",input,201)
		if carrier.calls.Load()!=before{t.Fatal("replay called carrier")}
		call(t,seller.ID,"PATCH","/api/products/"+p.ID,gin.H{"price":90000},200)
		if err=db.Take(&item,"order_id = ?",id).Error;err!=nil||item.PriceAtPurchase!=150000.03{t.Fatal("catalog price changed old order",err)}
		if err=db.Take(&allocation,"id = ?",allocation.ID).Error;err!=nil||allocation.StockQuantity!=1{t.Fatal("wrong live stock",err)}
	})
	t.Run("carrier fee boundaries and zero total",func(t *testing.T){
		p:=product(t,seller.ID,3)
		input:=gin.H{"request_id":uuid.NewString(),"product_id":p.ID,"quantity":1,"payment_method":"manual","delivery":deliveryFixture,"expected_total":100}
		defer func(){carrier.same,carrier.other=0,0}()
		for _,fee:=range []int64{-1,1000000000001,1000000000000}{
			carrier.same=fee
			call(t,buyer.ID,"POST","/api/orders/quote",input,502)
			call(t,buyer.ID,"POST","/api/orders",input,502)
		}
		if stock(t,p.ID)!=3{t.Fatal("invalid fee deducted stock")}
		call(t,seller.ID,"PATCH","/api/products/"+p.ID,gin.H{"price":0},200)
		carrier.same=0
		input["expected_total"]=0
		out:=call(t,buyer.ID,"POST","/api/orders",input,201)
		if out["total_amount"]!=float64(0)||stock(t,p.ID)!=2{t.Fatal("valid zero total rejected",out)}
	})
	t.Run("concurrent retries create one delivery order", func(t *testing.T) {
		p := product(t, seller.ID, 2)
		encoded, _ := json.Marshal(gin.H{"product_id": p.ID, "quantity": 2, "payment_method": "cod", "delivery": deliveryFixture, "request_id": uuid.NewString(), "expected_total": 200})
		type result struct {
			code int
			id   string
		}
		results := make(chan result, 8)
		var wait sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wait.Add(1)
			go func() {
				defer wait.Done()
				<-start
				req, _ := http.NewRequest("POST", server.URL+"/api/orders", bytes.NewReader(encoded))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tokens[buyer.ID])
				response, err := client.Do(req)
				if err != nil {
					results <- result{}
					return
				}
				defer response.Body.Close()
				var body map[string]interface{}
				json.NewDecoder(response.Body).Decode(&body)
				id, _ := body["order_id"].(string)
				results <- result{response.StatusCode, id}
			}()
		}
		close(start)
		wait.Wait()
		close(results)
		first := ""
		for result := range results {
			if result.code != 201 || result.id == "" {
				t.Fatal("concurrent retry failed", result)
			}
			if first == "" {
				first = result.id
			}
			if first != result.id {
				t.Fatal("concurrent request created multiple orders")
			}
		}
		if stock(t, p.ID) != 0 {
			t.Fatal("concurrent retries deducted stock multiple times")
		}
		for _, model := range []any{&models.Payment{}, &models.OrderItem{}, &models.OrderDelivery{}} {
			var count int64
			if err := db.Model(model).Where("order_id = ?", first).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("idempotent order child count=%d err=%v", count, err)
			}
		}
		var count int64
		if err := db.Model(&models.Order{}).Where("id = ?", first).Count(&count).Error; err != nil || count != 1 {
			t.Fatal("committed order missing", count, err)
		}
	})

	t.Run("delivery validation and shipping policy ownership", func(t *testing.T) {
		p := product(t, seller.ID, 3)
		base := gin.H{"request_id": uuid.NewString(), "product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": nil}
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

	t.Run("upload product images without changing avatar and reject forged image files", func(t *testing.T) {
		png := testPNG(t)
		var before models.User
		db.First(&before, "id = ?", seller.ID)
		upload := func(actor, name string, data []byte, want int) map[string]string {
			t.Helper()
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			part, _ := form.CreateFormFile("file", name)
			part.Write(data)
			form.Close()
			req, _ := http.NewRequest("POST", server.URL+"/api/products/images", &body)
			req.Header.Set("Content-Type", form.FormDataContentType())
			if actor != "" {
				req.Header.Set("Authorization", "Bearer "+tokens[actor])
			}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var out map[string]string
			json.NewDecoder(response.Body).Decode(&out)
			if response.StatusCode != want {
				t.Fatalf("upload: %d %v", response.StatusCode, out)
			}
			return out
		}
		upload("", "photo.png", png, 401)
		upload(seller.ID, "fake.png", []byte("<svg onload='alert(1)'></svg>"), 400)
		upload(seller.ID, "empty.png", nil, 400)
		upload(seller.ID, "truncated.png", png[:8], 400)
		upload(seller.ID, "huge.png", make([]byte, (10<<20)+1), 413)
		out := upload(seller.ID, "../../photo.exe", png, 201)
		if !strings.HasPrefix(out["url"], "/uploads/products/") || !strings.HasSuffix(out["url"], ".png") {
			t.Fatal(out)
		}
		response, err := client.Get(server.URL + out["url"])
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		if !sameImage(data, png) {
			t.Fatal("image did not survive upload/download")
		}
		var after models.User
		db.First(&after, "id = ?", seller.ID)
		if after.Avatar != before.Avatar {
			t.Fatal("product upload changed seller avatar")
		}
		p := call(t, seller.ID, "POST", "/api/products", gin.H{"name": "Uploaded product", "price": 100, "stock_quantity": 2, "image_url": out["url"], "parcel": gin.H{"weight_grams": 500, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, 201)
		detail := call(t, "", "GET", "/api/products/"+p["id"].(string), nil, 200)
		if detail["image_url"] != out["url"] || detail["parcel"].(map[string]interface{})["weight_grams"] != float64(500) {
			t.Fatal(detail)
		}
	})

	t.Run("websocket creates products atomically and removal retains allocation history", func(t *testing.T) {
		ws := dialRealtime(t, server.URL, tokens[seller.ID])
		foreign := dialRealtime(t, server.URL, tokens[buyer.ID])
		liveID := ws.command(t, "live.create", gin.H{"title": "Inline products"}, 200)["id"].(string)
		payload := gin.H{"livestream_id": liveID, "product": gin.H{"name": "Inline " + uuid.NewString(), "price": 100, "stock_quantity": 4, "parcel": gin.H{"weight_grams": 500, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, "discount_price": 80, "stock_quantity": 5, "is_pinned": true}
		var before, after int64
		db.Model(&models.Product{}).Count(&before)
		ws.command(t, "live.products.create", payload, 409)
		db.Model(&models.Product{}).Count(&after)
		if before != after {
			t.Fatal("failed reservation left an orphan product")
		}
		payload["stock_quantity"] = 2
		foreign.command(t, "live.products.create", payload, 403)
		created := ws.command(t, "live.products.create", payload, 200)
		productID := created["product_id"].(string)
		if stock(t, productID) != 2 {
			t.Fatal("inline reserve was not atomic")
		}
		catalog := call(t, "", "GET", "/api/products?seller_id="+seller.ID+"&exclude_livestream_id="+liveID, nil, 200)
		for _, raw := range catalog["data"].([]interface{}) {
			if raw.(map[string]interface{})["id"] == productID {
				t.Fatal("already allocated product remained in picker")
			}
		}
		var allocation models.LivestreamProduct
		db.First(&allocation, "livestream_id = ? AND product_id = ?", liveID, productID)
		remove := gin.H{"livestream_id": liveID, "product_id": productID}
		ws.command(t, "live.products.remove", remove, 200)
		var kept models.LivestreamProduct
		db.First(&kept, "id = ?", allocation.ID)
		if kept.ID == "" || kept.Status != "removed" || kept.StockQuantity != 0 || stock(t, productID) != 4 {
			t.Fatal("removal deleted history or lost stock")
		}
		ws.command(t, "live.products.remove", remove, 200)
		if stock(t, productID) != 4 {
			t.Fatal("repeated removal restored stock twice")
		}
		ws.command(t, "live.products.add", gin.H{"livestream_id": liveID, "product_id": productID, "discount_price": 70, "stock_quantity": 1}, 200)
		db.First(&kept, "id = ?", allocation.ID)
		if kept.Status != "active" || kept.StockQuantity != 1 {
			t.Fatal("product cannot be added again after removal")
		}
		ws.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		if stock(t, productID) != 4 {
			t.Fatal("live end restored wrong stock")
		}
		ws.command(t, "live.products.create", payload, 409)
	})

	t.Run("soft deletion hides products while historical orders and stock restoration work", func(t *testing.T) {
		ws := dialRealtime(t, server.URL, tokens[seller.ID])
		liveID := ws.command(t, "live.create", gin.H{"title": "Archive history"}, 200)["id"].(string)
		p := product(t, seller.ID, 10)
		offlineID := order(t, p, nil, 1)
		ws.command(t, "live.products.add", gin.H{"livestream_id": liveID, "product_id": p.ID, "discount_price": 80, "stock_quantity": 6}, 200)
		liveOrder := order(t, p, &liveID, 2)
		call(t, seller.ID, "POST", "/api/sales/orders/"+liveOrder+"/pay", gin.H{"payment_method": "manual"}, 200)
		sub := ws.subscribe(t, "live.subscribe", gin.H{"livestream_id": liveID})
		ws.event(t, sub, "snapshot")
		call(t, seller.ID, "DELETE", "/api/products/"+p.ID, nil, 204)
		var archived models.Product
		db.Unscoped().First(&archived, "id = ?", p.ID)
		if !archived.DeletedAt.Valid {
			t.Fatal("product was hard deleted")
		}
		call(t, "", "GET", "/api/products/"+p.ID, nil, 404)
		call(t, buyer.ID, "POST", "/api/orders/quote", gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture}, 404)
		call(t, buyer.ID, "POST", "/api/orders/quote", gin.H{"product_id": p.ID, "livestream_id": liveID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture}, 404)
		pushed := ws.event(t, sub, "snapshot")["data"].(map[string]interface{})
		if pushed["products"].(map[string]interface{})["total"] != float64(0) {
			t.Fatal("archived product stayed visible in live")
		}
		call(t, seller.ID, "GET", "/api/sales/orders/"+offlineID, nil, 200)
		call(t, buyer.ID, "GET", "/api/orders/"+liveOrder, nil, 200)
		call(t, buyer.ID, "POST", "/api/orders/"+offlineID+"/cancel", nil, 200)
		ws.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		call(t, seller.ID, "POST", "/api/sales/orders/"+liveOrder+"/refund", gin.H{"refund_reason": "Archived product refund"}, 200)
		ws.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		db.Unscoped().First(&archived, "id = ?", p.ID)
		if archived.StockQuantity != 10 {
			t.Fatalf("archived stock restored incorrectly: %d", archived.StockQuantity)
		}
	})

	t.Run("live signal leases follow actual publisher media and logout pushes ended state", func(t *testing.T) {
		var mu sync.Mutex
		participant := gin.H{"identity": "", "state": "ACTIVE", "tracks": []gin.H{{"source": "CAMERA", "muted": true}}}
		participantRoom:=""
		present := true
		media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input map[string]string
			json.NewDecoder(r.Body).Decode(&input)
			token, err := jwt.Parse(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), func(*jwt.Token) (interface{}, error) { return []byte("lifecycle-test-secret"), nil })
			if err != nil || !token.Valid {
				t.Error("invalid control token")
				w.WriteHeader(401)
				return
			}
			grant := token.Claims.(jwt.MapClaims)["video"].(map[string]interface{})
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "ListParticipants") {
				if grant["roomAdmin"] != true || grant["room"] != input["room"] {
					t.Error("invalid room admin grant")
				}
				mu.Lock()
				defer mu.Unlock()
				participants := []gin.H{}
				if present && input["room"]==participantRoom {
					participants = append(participants, participant)
				}
				json.NewEncoder(w).Encode(gin.H{"participants": participants})
				return
			}
			if !strings.HasSuffix(r.URL.Path, "DeleteRoom") {
				t.Error("unexpected livekit mutation", r.URL.Path)
			}
			io.WriteString(w, "{}")
		}))
		defer media.Close()
		t.Setenv("LIVEKIT_URL", "wss://fixture.invalid")
		t.Setenv("LIVEKIT_API_URL", media.URL)
		t.Setenv("LIVEKIT_API_KEY", "fixture-key")
		t.Setenv("LIVEKIT_API_SECRET", "lifecycle-test-secret")
		ws := dialRealtime(t, server.URL, tokens[seller.ID])
		guest := dialRealtime(t, server.URL, "")
		title := "Lifecycle " + uuid.NewString()
		feed := guest.subscribe(t, "lives.subscribe", gin.H{"q": title, "status": "start"})
		guest.event(t, feed, "snapshot")
		liveID := ws.command(t, "live.create", gin.H{"title": title}, 200)["id"].(string)
		mediaIdentity:=func(raw string)string{
			t.Helper()
			token,err:=jwt.Parse(raw,func(*jwt.Token)(interface{},error){return []byte("lifecycle-test-secret"),nil},jwt.WithValidMethods([]string{"HS256"}))
			if err!=nil{t.Fatal(err)}
			return token.Claims.(jwt.MapClaims)["sub"].(string)
		}
		publisherID:=mediaIdentity(ws.command(t,"live.media",gin.H{"livestream_id":liveID,"role":"publisher"},200)["token"].(string))
		mu.Lock()
		participant["identity"]=publisherID
		participantRoom="livemart-"+liveID
		mu.Unlock()
		snapshot := guest.event(t, feed, "snapshot")["data"].(map[string]interface{})
		if snapshot["total"] != float64(1) {
			t.Fatal("creation was not pushed to guest feed")
		}
		p := product(t, seller.ID, 8)
		ws.command(t, "live.products.add", gin.H{"livestream_id": liveID, "product_id": p.ID, "discount_price": 80, "stock_quantity": 5}, 200)
		// Ignore unrelated active fixtures from preceding subtests.
		db.Model(&models.Livestream{}).Where("id <> ? AND status = ?", liveID, "start").Update("signal_expires_at", time.Now().Add(time.Hour))
		now := time.Now().Truncate(time.Second)
		db.Model(&models.Livestream{}).Where("id = ?", liveID).Update("signal_expires_at", now.Add(-time.Second))
		if err := services.ReconcileLivestreams(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		var live models.Livestream
		db.First(&live, "id = ?", liveID)
		if live.Status != "start" || live.LastSignalAt == nil || live.SignalExpiresAt.Sub(now) != 90*time.Second {
			t.Fatal("muted but published camera was not kept alive", live)
		}
		mu.Lock()
		present = false
		mu.Unlock()
		if err := services.ReconcileLivestreams(context.Background(), now.Add(89*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&live, "id = ?", liveID)
		if live.Status != "start" {
			t.Fatal("ended before grace period")
		}
		if err := services.ReconcileLivestreams(context.Background(), now.Add(91*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&live, "id = ?", liveID)
		if live.Status != "end" || live.EndedAt == nil || stock(t, p.ID) != 8 {
			t.Fatal("lost signal did not end live and restore stock")
		}
		endedAt := *live.EndedAt
		ws.command(t, "live.end", gin.H{"livestream_id": liveID}, 200)
		db.First(&live, "id = ?", liveID)
		if !endedAt.Equal(*live.EndedAt) || stock(t, p.ID) != 8 {
			t.Fatal("repeated end changed ended_at or stock")
		}
		// A chat session and an ACTIVE viewer cannot keep a stale publisher up.
		second := ws.command(t, "live.create", gin.H{"title": title + " viewer"}, 200)["id"].(string)
		viewerID:=mediaIdentity(call(t,buyer.ID,"POST","/api/livestreams/"+second+"/media-token",gin.H{"role":"viewer"},200)["token"].(string))
		mu.Lock()
		present = true
		participant["identity"] = viewerID
		participantRoom="livemart-"+second
		mu.Unlock()
		db.Model(&models.Livestream{}).Where("id = ?", second).Update("signal_expires_at", now.Add(-time.Second))
		if err := services.ReconcileLivestreams(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		detail := ws.command(t, "live.get", gin.H{"livestream_id": second}, 200)
		if detail["status"] != "end" {
			t.Fatal("viewer kept a ghost live active")
		}

		legacy := models.Livestream{ID: uuid.NewString(), SellerID: seller.ID, Title: "Legacy unstarted", Status: "start", StartedAt: now.Add(-time.Hour)}
		if err := db.Create(&legacy).Error; err != nil {
			t.Fatal(err)
		}
		if err := services.ReconcileLivestreams(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		db.First(&legacy, "id = ?", legacy.ID)
		firstDeadline := *legacy.SignalExpiresAt
		// A second process cycle receives no memory state from the first one.
		if err := services.ReconcileLivestreams(context.Background(), now.Add(60*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&legacy, "id = ?", legacy.ID)
		if !legacy.SignalExpiresAt.Equal(firstDeadline) || legacy.Status != "start" {
			t.Fatal("restart reset legacy grace or ended too soon")
		}
		if err := services.ReconcileLivestreams(context.Background(), now.Add(91*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&legacy, "id = ?", legacy.ID)
		if legacy.Status != "end" {
			t.Fatal("a live that never broadcast remained active")
		}
		third := ws.command(t, "live.create", gin.H{"title": title + " logout"}, 200)["id"].(string)
		liveSub := guest.subscribe(t, "live.subscribe", gin.H{"livestream_id": third})
		guest.event(t, liveSub, "snapshot")
		ws.command(t, "live.logout", gin.H{}, 200)
		updated := guest.event(t, liveSub, "snapshot")["data"].(map[string]interface{})["live"].(map[string]interface{})
		if updated["status"] != "end" {
			t.Fatal("logout did not push ended state")
		}
		guest.command(t, "live.logout", gin.H{}, 401)
		foreign := models.Livestream{ID: uuid.NewString(), SellerID: other.ID, Title: "Other seller", Status: "start", StartedAt: time.Now()}
		db.Create(&foreign)
		ws.command(t, "live.logout", gin.H{}, 200)
		db.First(&foreign, "id = ?", foreign.ID)
		if foreign.Status != "start" {
			t.Fatal("logout ended another seller live")
		}
	})

	t.Run("live admission quota serializes concurrent creation",func(t *testing.T){
		ctx:=context.Background()
		var sellerCount,globalCount int64
		if err:=db.Model(&models.Livestream{}).Where("status=? AND seller_id=?","start",seller.ID).Count(&sellerCount).Error;err!=nil{t.Fatal(err)}
		if err:=db.Model(&models.Livestream{}).Where("status=?","start").Count(&globalCount).Error;err!=nil{t.Fatal(err)}
		t.Setenv("LIVE_ACTIVE_SELLER_LIMIT",fmt.Sprint(sellerCount+1))
		t.Setenv("LIVE_ACTIVE_GLOBAL_LIMIT",fmt.Sprint(globalCount+2))
		type result struct{live *models.Livestream;err error}
		results:=make(chan result,8)
		var wg sync.WaitGroup
		for i:=0;i<8;i++{wg.Add(1);go func(){defer wg.Done();live,err:=services.CreateLivestream(ctx,seller.ID,"quota concurrent");results<-result{live,err}}()}
		wg.Wait();close(results)
		var created []*models.Livestream
		for res:=range results{
			if res.err==nil{created=append(created,res.live)}else if res.err.Error()!="live_seller_limit"{t.Fatal("wrong quota result",res.err)}
		}
		if len(created)!=1{t.Fatal("seller quota exceeded",len(created))}
		otherLive,err:=services.CreateLivestream(ctx,buyer.ID,"global quota")
		if err!=nil{t.Fatal(err)}
		if _,err:=services.CreateLivestream(ctx,other.ID,"global rejected");err==nil||err.Error()!="live_global_limit"{t.Fatal("global quota exceeded",err)}
		if _,err:=services.EndLivestream(seller.ID,created[0].ID);err!=nil{t.Fatal(err)}
		replacement,err:=services.CreateLivestream(ctx,seller.ID,"released quota")
		if err!=nil{t.Fatal("ended live did not release quota",err)}
		if _,err:=services.EndLivestream(seller.ID,replacement.ID);err!=nil{t.Fatal(err)}
		if _,err:=services.EndLivestream(buyer.ID,otherLive.ID);err!=nil{t.Fatal(err)}
	})
	t.Run("durable cleanup retry lease and reopened room sweep",func(t *testing.T){
		ctx:=context.Background()
		live,err:=services.CreateLivestream(ctx,seller.ID,"cleanup durable")
		if err!=nil{t.Fatal(err)}
		active,err:=services.CreateLivestream(ctx,seller.ID,"cleanup active")
		if err!=nil{t.Fatal(err)}
		p:=product(t,seller.ID,5)
		ws:=dialRealtime(t,server.URL,tokens[seller.ID]);defer ws.conn.Close()
		ws.command(t,"live.products.add",gin.H{"livestream_id":live.ID,"product_id":p.ID,"discount_price":100,"stock_quantity":2},200)
		room:="livemart-"+live.ID
		unknown:="livemart-"+uuid.NewString()
		var deletes atomic.Int64
		var failing atomic.Bool
		failing.Store(true)
		media:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
			var input map[string]string
			json.NewDecoder(r.Body).Decode(&input)
			token,err:=jwt.Parse(strings.TrimPrefix(r.Header.Get("Authorization"),"Bearer "),func(*jwt.Token)(interface{},error){return []byte("cleanup-test-secret"),nil},jwt.WithValidMethods([]string{"HS256"}))
			if err!=nil||!token.Valid{w.WriteHeader(401);return}
			grant:=token.Claims.(jwt.MapClaims)["video"].(map[string]interface{})
			switch{
			case strings.HasSuffix(r.URL.Path,"DeleteRoom"):
				if grant["roomCreate"]!=true{t.Error("wrong cleanup grant")}
				if input["room"]=="livemart-"+active.ID||input["room"]==unknown||input["room"]=="unrelated"{t.Error("unsafe room deletion",input["room"])}
				if input["room"]==room{deletes.Add(1);if failing.Load(){w.WriteHeader(503);return}}
				w.WriteHeader(200)
			case strings.HasSuffix(r.URL.Path,"ListRooms"):
				if grant["roomList"]!=true||grant["roomCreate"]!=nil{t.Error("wrong room list grant")}
				json.NewEncoder(w).Encode(gin.H{"rooms":[]gin.H{{"name":room},{"name":"livemart-"+active.ID},{"name":unknown},{"name":"unrelated"}}})
			default:w.WriteHeader(404)
			}
		}))
		defer media.Close()
		t.Setenv("LIVEKIT_URL","wss://fixture.invalid")
		t.Setenv("LIVEKIT_API_URL",media.URL)
		t.Setenv("LIVEKIT_API_KEY","fixture")
		t.Setenv("LIVEKIT_API_SECRET","cleanup-test-secret")
		path:="/api/livestreams/"+live.ID
		call(t,buyer.ID,"POST",path+"/media-token",gin.H{"role":"viewer"},200)
		call(t,buyer.ID,"POST","/api/livestreams/"+active.ID+"/media-token",gin.H{"role":"viewer"},200)
		out:=call(t,seller.ID,"POST",path+"/end",nil,200)
		if out["media_closed"]!=false||stock(t,p.ID)!=5||deletes.Load()!=1{t.Fatal("failed media close changed SQL end semantics",out)}
		read:=func()models.Livestream{t.Helper();var row models.Livestream;if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil{t.Fatal(err)};return row}
		row:=read()
		if row.Status!="end"||row.MediaCleanupAttempts!=1||row.MediaCleanupDoneAt!=nil||row.MediaCleanupDueAt==nil||row.MediaCleanupLeaseUntil!=nil{t.Fatal("cleanup job not durable",row)}
		failing.Store(false)
		// A future due time must not be retried immediately.
		if err:=db.Model(&row).Update("media_cleanup_due_at",gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 1 HOUR")).Error;err!=nil{t.Fatal(err)}
		if err:=services.ReconcileMediaCleanup(ctx);err!=nil{t.Fatal(err)}
		if deletes.Load()!=1{t.Fatal("retry ignored backoff")}
		// Simulate a crash after claim; no other worker may steal a live lease.
		if err:=db.Model(&row).Updates(map[string]any{"media_cleanup_due_at":gorm.Expr("UTC_TIMESTAMP(3)"),"media_cleanup_token":uuid.NewString(),"media_cleanup_lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 1 HOUR")}).Error;err!=nil{t.Fatal(err)}
		if err:=services.ReconcileMediaCleanup(ctx);err!=nil{t.Fatal(err)}
		if deletes.Load()!=1{t.Fatal("worker stole unexpired claim")}
		if err:=db.Model(&row).Update("media_cleanup_lease_until",gorm.Expr("UTC_TIMESTAMP(3) - INTERVAL 1 SECOND")).Error;err!=nil{t.Fatal(err)}
		var wg sync.WaitGroup
		errs:=make(chan error,2)
		for i:=0;i<2;i++{wg.Add(1);go func(){defer wg.Done();errs<-services.ReconcileMediaCleanup(ctx)}()}
		wg.Wait();close(errs);for err:=range errs{if err!=nil{t.Fatal(err)}}
		row=read()
		if deletes.Load()!=2||row.MediaCleanupDoneAt==nil||row.MediaCleanupToken!=nil||stock(t,p.ID)!=5{t.Fatal("cleanup recovery failed or duplicated",row,deletes.Load())}
		// A completed job must be requeued when a cached token recreates
		// the ended room. The sweep also removes obsolete bindings.
		if err:=db.Where("id=?","media_sweep").Delete(&models.LiveCoordination{}).Error;err!=nil{t.Fatal(err)}
		if err:=services.ReconcileMediaRegistry(ctx);err!=nil{t.Fatal(err)}
		row=read();if row.MediaCleanupDoneAt!=nil{t.Fatal("reopened room not queued")}
		var endedBindings,activeBindings int64
		if err:=db.Model(&models.LiveMediaBinding{}).Where("livestream_id=?",live.ID).Count(&endedBindings).Error;err!=nil{t.Fatal(err)}
		if err:=db.Model(&models.LiveMediaBinding{}).Where("livestream_id=?",active.ID).Count(&activeBindings).Error;err!=nil{t.Fatal(err)}
		if endedBindings!=0||activeBindings!=1{t.Fatal("incorrect registry GC",endedBindings,activeBindings)}
		if err:=services.ReconcileMediaCleanup(ctx);err!=nil{t.Fatal(err)}
		if deletes.Load()!=3||read().MediaCleanupDoneAt==nil{t.Fatal("reopened room not closed")}
		if _,err:=services.EndLivestream(seller.ID,active.ID);err!=nil{t.Fatal(err)}
	})
	t.Run("password reset uses a separate expiring single-use OTP", func(t *testing.T) {
		call(t, "", "POST", "/api/users/password/reset-request", gin.H{"email": "missing-" + uuid.NewString() + "@example.invalid"}, 200)
		call(t, "", "POST", "/api/users/password/reset-request", gin.H{"email": buyer.Email}, 200)
		var before models.User
		db.First(&before, "id = ?", buyer.ID)
		if before.PasswordResetCodeHash == "" || before.PasswordResetExpiresAt == nil {
			t.Fatal("reset request did not save an expiring hashed OTP")
		}
		otpHash, _ := bcrypt.GenerateFromPassword([]byte("123456"), bcrypt.MinCost)
		db.Model(&models.User{}).Where("id = ?", buyer.ID).Updates(map[string]interface{}{"password_reset_code_hash": string(otpHash), "password_reset_expires_at": time.Now().Add(-time.Minute)})
		payload := gin.H{"email": buyer.Email, "code": "123456", "new_password": "New-local-test-password"}
		call(t, "", "POST", "/api/users/password/reset", payload, 400)
		db.Model(&models.User{}).Where("id = ?", buyer.ID).Update("password_reset_expires_at", time.Now().Add(time.Minute))
		call(t, "", "POST", "/api/users/password/reset", gin.H{"email": buyer.Email, "code": "000000", "new_password": "New-local-test-password"}, 400)
		call(t, "", "POST", "/api/users/verify", gin.H{"email": buyer.Email, "code": "123456"}, 400)
		call(t, "", "POST", "/api/users/password/reset", payload, 200)
		call(t, "", "POST", "/api/users/password/reset", payload, 400)
		call(t, "", "POST", "/api/users/login", gin.H{"email": buyer.Email, "password": password}, 401)
		call(t, "", "POST", "/api/users/login", gin.H{"email": buyer.Email, "password": "New-local-test-password"}, 200)
	})
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	img:=image.NewRGBA(image.Rect(0,0,2,2))
	img.Set(0,0,color.RGBA{R:200,A:255})
	var b bytes.Buffer
	if err:=png.Encode(&b,img);err!=nil{t.Fatal(err)}
	return b.Bytes()
}
func sameImage(a,b []byte)bool{
	x,_,err:=image.Decode(bytes.NewReader(a));if err!=nil{return false}
	y,_,err:=image.Decode(bytes.NewReader(b));if err!=nil||x.Bounds()!=y.Bounds(){return false}
	for i:=x.Bounds().Min.X;i<x.Bounds().Max.X;i++{for j:=x.Bounds().Min.Y;j<x.Bounds().Max.Y;j++{
		r,g,bl,al:=x.At(i,j).RGBA();rr,gg,bb,aa:=y.At(i,j).RGBA();if r!=rr||g!=gg||bl!=bb||al!=aa{return false}
	}}
	return true
}
