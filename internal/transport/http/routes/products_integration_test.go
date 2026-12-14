package routes_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/internal/models"
)

func TestConnectedProducts(t *testing.T) {
	h := newAPIHarness(t)
	db, seller, buyer, deliveryFixture, tokens, server, client := h.db, h.seller, h.buyer, h.deliveryFixture, h.tokens, h.server, h.client
	call, stock, product, order := h.call, h.stock, h.product, h.order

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

	t.Run("upload product images without changing avatar and reject forged image files", func(t *testing.T) {
		png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j1ioAAAAASUVORK5CYII=")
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
		if !bytes.Equal(data, png) {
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
}
