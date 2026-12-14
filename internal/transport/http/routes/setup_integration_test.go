package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"livesteam_app/internal/migrations"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/auth"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/platform/shipping"
	"livesteam_app/internal/testsupport"
	"livesteam_app/internal/transport/http/routes"
)

type apiHarness struct {
	db              *gorm.DB
	carrier         *quoteFixture
	seller          models.User
	buyer           models.User
	other           models.User
	password        string
	deliveryFixture gin.H
	tokens          map[string]string
	server          *httptest.Server
	client          *http.Client
}

// newAPIHarness uses an explicitly supplied disposable MySQL database. Every
// fixture is scoped to fresh UUIDs and removed on cleanup.
func newAPIHarness(t *testing.T) *apiHarness {
	t.Helper()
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
	if err := migrations.MigrateAll(db); err != nil {
		t.Fatal(err)
	}
	// Business integration tests are independent of rate-limit quotas.
	oldRedis := database.RedisClient
	database.RedisClient = testsupport.RateLimitRedis(func(string) int64 { return 1 })
	t.Cleanup(func() { database.RedisClient.Close(); database.RedisClient = oldRedis })

	oldDB := database.DB
	oldShipping := shipping.OverrideProvider
	carrier := &quoteFixture{}
	shipping.OverrideProvider = carrier
	database.DB = db
	t.Cleanup(func() {
		database.DB = oldDB
		shipping.OverrideProvider = oldShipping
		sqlDB, _ := db.DB()
		sqlDB.Close()
	})
	if uri := os.Getenv("TEST_MONGO_URI"); uri != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mongoClient, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
		if err != nil {
			t.Fatal(err)
		}
		if err := mongoClient.Ping(ctx, nil); err != nil {
			t.Fatal(err)
		}
		collection := mongoClient.Database("live_comment_http_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]).Collection("chat_logs")
		oldCollection := database.ChatCollection
		database.ChatCollection = collection
		t.Cleanup(func() {
			database.ChatCollection = oldCollection
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			collection.Database().Drop(ctx)
			mongoClient.Disconnect(ctx)
		})
		if err := database.EnsureMongoIndexes(context.Background()); err != nil {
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
		db.Exec("DELETE FROM livestream_pickups WHERE livestream_id IN (SELECT id FROM livestreams WHERE seller_id IN ?)", ids)
		db.Exec("DELETE FROM order_deliveries WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Where("seller_id IN ?", ids).Delete(&models.ShippingSettings{})
		db.Exec("DELETE FROM payments WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Exec("DELETE FROM order_items WHERE order_id IN (SELECT id FROM orders WHERE user_id IN ?)", ids)
		db.Where("user_id IN ?", ids).Delete(&models.Order{})
		db.Exec("DELETE FROM livestream_products WHERE livestream_id IN (SELECT id FROM livestreams WHERE seller_id IN ?)", ids)
		db.Where("seller_id IN ?", ids).Delete(&models.Livestream{})
		db.Unscoped().Where("seller_id IN ?", ids).Delete(&models.Product{})
		db.Where("id IN ?", ids).Delete(&models.User{})
	})
	tokens := map[string]string{}
	for _, u := range []models.User{seller, buyer, other} {
		token, err := auth.GenerateJWT(u.ID, u.Role, u.Username)
		if err != nil {
			t.Fatal(err)
		}
		tokens[u.ID] = token
	}
	r := gin.New()
	r.Use(gin.Recovery())
	r.Static("/uploads", "./uploads")
	oldRealtime := realtime.Bus
	routes.Setup(r)
	hub := realtime.Bus
	t.Cleanup(func() { hub.Close(); realtime.Bus = oldRealtime })
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)

	return &apiHarness{
		db:              db,
		carrier:         carrier,
		seller:          seller,
		buyer:           buyer,
		other:           other,
		password:        password,
		deliveryFixture: deliveryFixture,
		tokens:          tokens,
		server:          server,
		client:          &http.Client{Timeout: 10 * time.Second},
	}
}

func (h *apiHarness) call(t *testing.T, actor, method, path string, payload interface{}, want int) map[string]interface{} {
	t.Helper()
	if values, ok := payload.(gin.H); ok {
		copied := gin.H{}
		for k, v := range values {
			copied[k] = v
		}
		for _, field := range []string{"delivery", "pickup_address"} {
			if address, ok := copied[field].(gin.H); ok {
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
				copied[field] = cloned
			}
		}
		payload = copied
	}
	if method == "POST" && (path == "/api/orders" || path == "/api/orders/quote") {
		if values, ok := payload.(gin.H); ok {
			cloned := gin.H{}
			for key, value := range values {
				cloned[key] = value
			}
			if _, ok := cloned["delivery"]; !ok {
				cloned["delivery"] = h.deliveryFixture
			}
			payload = cloned
		}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(method, h.server.URL+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if actor != "" {
		req.Header.Set("Authorization", "Bearer "+h.tokens[actor])
	}
	res, err := h.client.Do(req)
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

func (h *apiHarness) stock(t *testing.T, productID string) int {
	t.Helper()
	var p models.Product
	if err := h.db.First(&p, "id = ?", productID).Error; err != nil {
		t.Fatal(err)
	}
	return p.StockQuantity
}

func (h *apiHarness) product(t *testing.T, owner string, quantity int) models.Product {
	t.Helper()
	out := h.call(t, owner, "POST", "/api/products", gin.H{"name": "Test product", "price": 100, "stock_quantity": quantity, "image_url": "/uploads/test.png", "description": "Fixture", "parcel": models.ProductParcel{WeightGrams: 500, LengthCM: 20, WidthCM: 15, HeightCM: 10}}, 201)
	data, _ := json.Marshal(out)
	var p models.Product
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (h *apiHarness) order(t *testing.T, p models.Product, liveID *string, qty int) string {
	t.Helper()
	out := h.call(t, h.buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": qty, "livestream_id": liveID, "payment_method": "manual"}, 201)
	return out["order_id"].(string)
}

func (h *apiHarness) rpc(t *testing.T, actor, kind string, payload interface{}, want int) map[string]interface{} {
	t.Helper()
	return dialRealtime(t, h.server.URL, h.tokens[actor]).command(t, kind, payload, want)
}
