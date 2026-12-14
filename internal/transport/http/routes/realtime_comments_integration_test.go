package routes_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
)

func TestConnectedRealtimeAndComments(t *testing.T) {
	h := newAPIHarness(t)
	db, seller, buyer, other, deliveryFixture, tokens, server, client := h.db, h.seller, h.buyer, h.other, h.deliveryFixture, h.tokens, h.server, h.client
	call, product := h.call, h.product

	t.Run("shared websocket supports guest lists, room snapshots and independent authenticated sessions", func(t *testing.T) {
		first, second := dialRealtime(t, server.URL, ""), dialRealtime(t, server.URL, "")
		authSession, otherSession := dialRealtime(t, server.URL, tokens[seller.ID]), dialRealtime(t, server.URL, tokens[seller.ID])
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
		idA := authSession.command(t, "live.create", gin.H{"title": prefix + "_A"}, 200)["id"].(string)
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
		authSession.command(t, "live.end", gin.H{"livestream_id": idA}, 200)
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
		if err := database.ChatCollection.FindOne(context.Background(), bson.M{"_id": "live-comment:" + liveID + ":" + first["id"].(string)}).Decode(&doc); err != nil {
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
		placed := call(t, buyer.ID, "POST", "/api/orders", gin.H{"product_id": p.ID, "quantity": 1, "livestream_id": liveID, "payment_method": "cod", "delivery": deliveryFixture}, 201)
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
}
