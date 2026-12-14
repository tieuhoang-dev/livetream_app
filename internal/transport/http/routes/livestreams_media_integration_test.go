package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"livesteam_app/internal/models"
	"livesteam_app/internal/workers"
)

func TestConnectedLivestreamsAndMedia(t *testing.T) {
	h := newAPIHarness(t)
	db, seller, buyer, other, tokens, server := h.db, h.seller, h.buyer, h.other, h.tokens, h.server
	call, stock, product, order := h.call, h.stock, h.product, h.order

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
		call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 1, "livestream_id": liveID, "payment_method": "manual"}, 409)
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
		offline := call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 4, "payment_method": "manual"}, 201)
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
		if receive(seller.ID, publisher, true) != "seller-"+seller.ID {
			t.Fatal("publisher identity changed")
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

	t.Run("live signal leases follow actual publisher media and logout pushes ended state", func(t *testing.T) {
		var mu sync.Mutex
		participant := gin.H{"identity": "seller-" + seller.ID, "state": "ACTIVE", "tracks": []gin.H{{"source": "CAMERA", "muted": true}}}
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
				if present {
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
		snapshot := guest.event(t, feed, "snapshot")["data"].(map[string]interface{})
		if snapshot["total"] != float64(1) {
			t.Fatal("creation was not pushed to guest feed")
		}
		p := product(t, seller.ID, 8)
		ws.command(t, "live.products.add", gin.H{"livestream_id": liveID, "product_id": p.ID, "discount_price": 80, "stock_quantity": 5}, 200)
		db.Model(&models.Livestream{}).Where("id <> ? AND status = ?", liveID, "start").Update("signal_expires_at", time.Now().Add(time.Hour))
		now := time.Now().Truncate(time.Second)
		db.Model(&models.Livestream{}).Where("id = ?", liveID).Update("signal_expires_at", now.Add(-time.Second))
		if err := workers.ReconcileLivestreams(context.Background(), now); err != nil {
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
		if err := workers.ReconcileLivestreams(context.Background(), now.Add(89*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&live, "id = ?", liveID)
		if live.Status != "start" {
			t.Fatal("ended before grace period")
		}
		if err := workers.ReconcileLivestreams(context.Background(), now.Add(91*time.Second)); err != nil {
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
		mu.Lock()
		present = true
		participant["identity"] = "viewer-" + buyer.ID
		mu.Unlock()
		second := ws.command(t, "live.create", gin.H{"title": title + " viewer"}, 200)["id"].(string)
		db.Model(&models.Livestream{}).Where("id = ?", second).Update("signal_expires_at", now.Add(-time.Second))
		if err := workers.ReconcileLivestreams(context.Background(), now); err != nil {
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
		if err := workers.ReconcileLivestreams(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		db.First(&legacy, "id = ?", legacy.ID)
		firstDeadline := *legacy.SignalExpiresAt
		if err := workers.ReconcileLivestreams(context.Background(), now.Add(60*time.Second)); err != nil {
			t.Fatal(err)
		}
		db.First(&legacy, "id = ?", legacy.ID)
		if !legacy.SignalExpiresAt.Equal(firstDeadline) || legacy.Status != "start" {
			t.Fatal("restart reset legacy grace or ended too soon")
		}
		if err := workers.ReconcileLivestreams(context.Background(), now.Add(91*time.Second)); err != nil {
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
}
