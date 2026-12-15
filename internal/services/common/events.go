package common

import (
	"gorm.io/gorm"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
)

func LiveChanged(id string) {
	realtime.Bus.Publish("lives", "live.changed", nil)
	if id != "" {
		realtime.Bus.Publish("live:"+id, "live.changed", nil)
	}
}

func TransactLive(id string, fn func(*gorm.DB) error) error {
	err := database.DB.Transaction(fn)
	if err == nil {
		LiveChanged(id)
	}
	return err
}

func TransactOrder(id string, fn func(*gorm.DB) error) error {
	err := database.DB.Transaction(fn)
	if err == nil {
		OrderChanged(id)
	}
	return err
}

// NotifyOrderChanged publishes order/live events using in-memory order metadata
// from the just-committed transaction, avoiding redundant post-commit SQL reads.
func NotifyOrderChanged(order models.Order, knownSellers ...string) {
	payload := map[string]string{"order_id": order.ID, "status": order.Status}
	realtime.Bus.Publish("user:"+order.UserID, "order.changed", payload)
	sellers := knownSellers
	if len(sellers) == 0 {
		database.DB.Unscoped().Model(&models.Product{}).
			Joins("JOIN order_items ON order_items.product_id = products.id").
			Where("order_items.order_id = ?", order.ID).
			Distinct().Pluck("products.seller_id", &sellers)
	}
	for _, seller := range sellers {
		if seller != "" && seller != order.UserID {
			realtime.Bus.Publish("user:"+seller, "order.changed", payload)
		}
	}
	if order.LivestreamID != nil {
		LiveChanged(*order.LivestreamID)
	}
}

func OrderChanged(id string) {
	var order models.Order
	if database.DB.Select("id", "user_id", "livestream_id", "status").Take(&order, "id = ?", id).Error != nil {
		return
	}
	NotifyOrderChanged(order)
}

func ShippingChanged(liveID string) {
	realtime.Bus.Publish("shipping:"+liveID, "shipping.changed", nil)
}

func SellerShippingChanged(sellerID string) {
	var ids []string
	database.DB.Model(&models.Livestream{}).Where("seller_id = ? AND status = ?", sellerID, "start").Pluck("id", &ids)
	for _, id := range ids {
		LiveChanged(id)
		ShippingChanged(id)
	}
}

func ProductShippingChanged(productID string) {
	var ids []string
	database.DB.Model(&models.LivestreamProduct{}).Where("product_id = ?", productID).Distinct().Pluck("livestream_id", &ids)
	for _, id := range ids {
		ShippingChanged(id)
	}
}
