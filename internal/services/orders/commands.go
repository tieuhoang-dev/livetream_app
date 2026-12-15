package orders

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/products"
	"livesteam_app/internal/services/shipping"
)

const lockedOrderColumns = "orders.id, orders.user_id, orders.livestream_id, orders.status, orders.refund_reason"

func OrderProduct(ctx context.Context, userID string, raw OrderInput) (*models.Order, error) {
	input, hash, err := normalizeOrderInput(raw)
	if err != nil {
		return nil, err
	}
	db := database.DB.WithContext(ctx)
	if existing, err := replayOrder(db, userID, input.RequestID, hash); existing != nil || err != nil {
		return existing, err
	}
	prepared, err := prepareCheckout(ctx, db, userID, input)
	if err != nil {
		return nil, err
	}
	var order models.Order
	var replayed bool
	err = db.Transaction(func(tx *gorm.DB) error {
		info, err := checkoutProduct(tx, userID, input, true)
		if err != nil {
			return err
		}
		if existing, err := replayOrder(tx.Clauses(clause.Locking{Strength: "UPDATE"}), userID, input.RequestID, hash); existing != nil || err != nil {
			if existing != nil {
				order = *existing
				replayed = true
			}
			return err
		}
		pickup, err := shipping.LookupOriginAddress(tx, input.LivestreamID, info.SellerID, true)
		if err != nil {
			return err
		}
		if checkoutVersion(info, pickup) != prepared.Version {
			return errors.New("checkout_changed")
		}
		quote := prepared.Quote
		if input.ExpectedTotal != nil {
			expected, _ := common.MoneyCents(*input.ExpectedTotal)
			actual, _ := common.MoneyCents(quote.TotalAmount)
			if expected != actual {
				return errors.New("checkout_changed")
			}
		}
		order = models.Order{
			ID: uuid.NewString(), UserID: userID, LivestreamID: input.LivestreamID,
			TotalAmount: quote.TotalAmount, ItemsSubtotal: &quote.ItemsSubtotal, ShippingFee: &quote.ShippingFee,
			Status: "pending", CreatedAt: time.Now(), RequestHash: hash,
		}
		if input.RequestID != "" {
			order.RequestKey = &input.RequestID
		}
		if err := tx.Create(&order).Error; err != nil {
			return err
		}
		delivery := models.OrderDelivery{OrderID: order.ID, Recipient: prepared.Recipient, Pickup: prepared.Pickup, Note: input.Note, Shipping: quote.Shipping}
		if err := tx.Create(&delivery).Error; err != nil {
			return err
		}
		item := models.OrderItem{ID: uuid.NewString(), OrderID: order.ID, ProductID: input.ProductID, Quantity: input.Quantity, PriceAtPurchase: quote.UnitPrice, CreatedAt: time.Now()}
		if err := tx.Create(&item).Error; err != nil {
			return err
		}
		payment := models.Payment{ID: uuid.NewString(), OrderID: order.ID, Amount: order.TotalAmount, PaymentMethod: input.PaymentMethod, Status: "pending", CreatedAt: time.Now()}
		if err := tx.Create(&payment).Error; err != nil {
			return err
		}
		return tx.Model(info.Target).Update("stock_quantity", info.Stock-input.Quantity).Error
	})
	if err != nil {
		// A concurrent insert of the same request can lose the unique-key race.
		// Its transaction rolls back; return the committed order without charging stock twice.
		if input.RequestID != "" {
			if existing, replayErr := replayOrder(db, userID, input.RequestID, hash); existing != nil || replayErr != nil {
				return existing, replayErr
			}
		}
		return nil, err
	}
	if replayed {
		common.NotifyOrderChanged(order)
	} else {
		common.NotifyOrderChanged(order, prepared.Info.SellerID)
	}
	return &order, nil
}

func lockOrder(scope *gorm.DB, orderID string) (*models.Order, error) {
	var order models.Order
	if err := scope.Clauses(clause.Locking{Strength: "UPDATE"}).Select(lockedOrderColumns).Take(&order, "orders.id = ?", orderID).Error; err != nil {
		return nil, common.LookupError(err, "order_not_found")
	}
	return &order, nil
}

func lockSellerOrder(tx *gorm.DB, sellerID, orderID string) (*models.Order, error) {
	order, err := lockOrder(sellerOrders(tx, sellerID), orderID)
	if err != nil {
		if err.Error() == "order_not_found" {
			var buyerOrder models.Order
			buyerErr := buyerOrders(tx, sellerID).Select("id").Take(&buyerOrder, "orders.id = ?", orderID).Error
			if buyerErr == nil {
				return nil, errors.New("forbidden")
			}
			if !errors.Is(buyerErr, gorm.ErrRecordNotFound) {
				return nil, buyerErr
			}
		}
		return nil, err
	}
	if order.UserID == sellerID {
		return nil, errors.New("forbidden")
	}
	return order, nil
}

func CancelOrder(buyerID, orderID string) error {
	var committed models.Order
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		order, err := lockOrder(buyerOrders(tx, buyerID), orderID)
		if err != nil {
			return err
		}
		if order.Status != "pending" {
			return errors.New("order_not_pending")
		}
		order.Status = "cancelled"
		if err := closeOrderAndRestoreStock(tx, order, "pending"); err != nil {
			return err
		}
		committed = *order
		return nil
	})
	if err == nil {
		common.NotifyOrderChanged(committed)
	}
	return err
}

func RefundOrder(sellerID, orderID, refundReason string) error {
	refundReason = strings.TrimSpace(refundReason)
	if refundReason == "" {
		return errors.New("invalid_refund_reason")
	}
	var committed models.Order
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		order, err := lockSellerOrder(tx, sellerID, orderID)
		if err != nil {
			return err
		}
		if order.Status != "paid" {
			return errors.New("order_not_paid")
		}
		order.Status, order.RefundReason = "refunded", refundReason
		if err := closeOrderAndRestoreStock(tx, order, "paid"); err != nil {
			return err
		}
		committed = *order
		return nil
	})
	if err == nil {
		common.NotifyOrderChanged(committed, sellerID)
	}
	return err
}

func closeOrderAndRestoreStock(tx *gorm.DB, order *models.Order, paymentStatus string) error {
	var payment models.Payment
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status").
		Order("created_at ASC, id ASC").Take(&payment, "order_id = ?", order.ID).Error; err != nil {
		return common.LookupError(err, "payment_not_found")
	}
	if payment.Status != paymentStatus {
		return errors.New("order_already_processed")
	}
	if err := tx.Model(&payment).Update("status", order.Status).Error; err != nil {
		return err
	}
	if err := tx.Model(order).Updates(map[string]interface{}{"status": order.Status, "refund_reason": order.RefundReason}).Error; err != nil {
		return err
	}
	if order.LivestreamID != nil {
		var live models.Livestream
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Take(&live, "id = ?", *order.LivestreamID).Error; err != nil {
			return common.LookupError(err, "livestream_not_found")
		}
	}
	var items []models.OrderItem
	if err := tx.Select("id", "product_id", "quantity").Where("order_id = ?", order.ID).Order("product_id ASC, id ASC").Find(&items).Error; err != nil {
		return err
	}
	for _, item := range items {
		if err := restoreOrderItemStock(tx, order.LivestreamID, item); err != nil {
			return err
		}
	}
	return nil
}

func restoreOrderItemStock(tx *gorm.DB, livestreamID *string, item models.OrderItem) error {
	if livestreamID == nil {
		return products.RestoreCatalogStockTx(tx, item.ProductID, item.Quantity)
	}
	var liveProduct models.LivestreamProduct
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status").
		Take(&liveProduct, "livestream_id = ? AND product_id = ?", *livestreamID, item.ProductID).Error; err != nil {
		return common.LookupError(err, "product_not_found_in_livestream")
	}
	if liveProduct.Status == common.ClosedLivestreamProductStatus || liveProduct.Status == common.RemovedLivestreamProductStatus {
		return products.RestoreCatalogStockTx(tx, item.ProductID, item.Quantity)
	}
	return tx.Model(&liveProduct).UpdateColumn("stock_quantity", gorm.Expr("stock_quantity + ?", item.Quantity)).Error
}

// PayOrder records internal payment status; it does not charge an external payment gateway.
func PayOrder(sellerID, orderID, paymentMethod string) error {
	var committed models.Order
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		order, err := lockSellerOrder(tx, sellerID, orderID)
		if err != nil {
			return err
		}
		if order.Status != "pending" {
			return errors.New("order_not_pending")
		}
		var payment models.Payment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status").
			Order("created_at ASC, id ASC").Take(&payment, "order_id = ?", orderID).Error; err != nil {
			return common.LookupError(err, "payment_not_found")
		}
		if payment.Status != "pending" {
			return errors.New("order_already_paid")
		}
		if err := tx.Model(&payment).Updates(map[string]interface{}{"payment_method": paymentMethod, "status": "paid"}).Error; err != nil {
			return err
		}
		order.Status = "paid"
		if err := tx.Model(order).Update("status", "paid").Error; err != nil {
			return err
		}
		committed = *order
		return nil
	})
	if err == nil {
		common.NotifyOrderChanged(committed, sellerID)
	}
	return err
}
