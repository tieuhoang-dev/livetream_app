package routes_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/internal/models"
)

func TestConnectedOrdersAndCheckout(t *testing.T) {
	h := newAPIHarness(t)
	db, carrier, seller, buyer, other, deliveryFixture, tokens, server, client := h.db, h.carrier, h.seller, h.buyer, h.other, h.deliveryFixture, h.tokens, h.server, h.client
	call, stock, product, order := h.call, h.stock, h.product, h.order

	t.Run("order ownership, state transitions and stock", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		call(t, buyer.ID, "POST", "/api/orders/not-a-uuid/pay", gin.H{"payment_method": "manual"}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 1}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": -1, "payment_method": "manual"}, 400)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 6, "payment_method": "manual"}, 409)
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": uuid.NewString(), "quantity": 1, "payment_method": "manual"}, 404)
		call(t, seller.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "manual"}, 403)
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
		call(t, seller.ID, "GET", sale, nil, 200)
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
				encoded, _ := json.Marshal(gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "manual", "delivery": deliveryFixture})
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

	t.Run("parcel validation and quote snapshot changes are checked before mutation", func(t *testing.T) {
		p := product(t, seller.ID, 5)
		call(t, seller.ID, "PATCH", "/api/products/"+p.ID, gin.H{"parcel": gin.H{"weight_grams": 0, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, 400)
		call(t, buyer.ID, "PATCH", "/api/products/"+p.ID, gin.H{"parcel": gin.H{"weight_grams": 600, "length_cm": 20, "width_cm": 15, "height_cm": 10}}, 403)
		input := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture}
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
		input := gin.H{"product_id": p.ID, "quantity": 1, "payment_method": "cod", "delivery": deliveryFixture, "request_id": uuid.NewString()}
		created := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		before := carrier.calls.Load()
		carrier.failure = errors.New("shipping_unavailable")
		defer func() { carrier.failure = nil }()
		again := call(t, buyer.ID, "POST", "/api/orders", input, 201)
		if created["order_id"] != again["order_id"] || carrier.calls.Load() != before || stock(t, p.ID) != 1 {
			t.Fatal("retry duplicated carrier call/order")
		}
	})

	t.Run("concurrent retries create one delivery order", func(t *testing.T) {
		p := product(t, seller.ID, 4)
		encoded, _ := json.Marshal(gin.H{"product_id": p.ID, "quantity": 2, "payment_method": "cod", "delivery": deliveryFixture, "request_id": uuid.NewString()})
		type result struct {
			code int
			id   string
		}
		results := make(chan result, 8)
		var wait sync.WaitGroup
		for i := 0; i < 8; i++ {
			wait.Add(1)
			go func() {
				defer wait.Done()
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
		if stock(t, p.ID) != 2 {
			t.Fatal("concurrent retries deducted stock multiple times")
		}
	})
}
