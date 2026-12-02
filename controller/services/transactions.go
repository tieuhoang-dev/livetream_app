package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"livesteam_app/config"
	"livesteam_app/internal/finance"
	"unicode/utf8"
	"livesteam_app/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func lookupError(err error, missing string) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.New(missing)
	}
	return err
}

func OrderProduct(ctx context.Context, userID string, raw OrderInput) (*models.Order, error) {
	input, hash, err := normalizeOrderInput(raw)
	if err != nil {
		return nil, err
	}
	db := config.DB.WithContext(ctx)
	if existing, err := replayOrder(db, userID, input.RequestID, hash, input.ExpectedTotal); existing != nil || err != nil {
		return existing, err
	}
	prepared, err := prepareCheckout(ctx, db, userID, input)
	if err != nil {
		// A duplicate may have committed between the first lookup and
		// checkout (including the last available unit).
		return replayAfterCheckoutError(db, userID, input.RequestID, hash, input.ExpectedTotal, err)
	}
	var order models.Order
	created := false
	err = businessTransaction(db, func(tx *gorm.DB) error {
		order = models.Order{}
		created = false
		// Plain READ COMMITTED lookup: do not lock an existing Order
		// after locking stock. Unique index arbitrates concurrent inserts.
		if existing, err := replayOrder(tx, userID, input.RequestID, hash, input.ExpectedTotal); existing != nil || err != nil {
			if existing != nil { order = *existing }
			return err
		}
		info, err := checkoutProduct(tx, userID, input, true)
		if err != nil {
			return err
		}
		if existing, err := replayOrder(tx, userID, input.RequestID, hash, input.ExpectedTotal); existing != nil || err != nil {
			if existing != nil {
				order = *existing
			}
			return err
		}
		pickup, err := checkoutPickup(tx, input, info.SellerID, true)
		if err != nil {
			return err
		}
		if checkoutVersion(info, pickup) != prepared.Version {
			return errors.New("checkout_changed")
		}
		quote := prepared.Quote
		expected, err := moneyCents(*input.ExpectedTotal)
		if err != nil || expected != prepared.TotalMinor {
			return errors.New("checkout_changed")
		}
		order = models.Order{ID: uuid.NewString(), UserID: userID, LivestreamID: input.LivestreamID,
			TotalAmount: quote.TotalAmount, ItemsSubtotal: &quote.ItemsSubtotal, ShippingFee: &quote.ShippingFee,
			Status: string(finance.Pending), CreatedAt: time.Now(), RequestHash: hash,
		}
		order.RequestKey = &input.RequestID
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
		payment := models.Payment{ID: uuid.NewString(), OrderID: order.ID, Amount: order.TotalAmount, PaymentMethod: input.PaymentMethod, Status: string(finance.Pending), CreatedAt: time.Now()}
		if err := tx.Create(&payment).Error; err != nil {
			return err
		}
		result := tx.Model(info.Target).Where("stock_quantity >= ?", input.Quantity).Update("stock_quantity", info.Stock-input.Quantity)
		if result.Error != nil { return result.Error }
		if result.RowsAffected != 1 { return errors.New("insufficient_stock") }
		created = true
		return nil
	})
	if err != nil {
		return replayAfterCheckoutError(db, userID, input.RequestID, hash, input.ExpectedTotal, err)
	}
	if created { orderChanged(order.ID) }
	return &order, nil
}

func replayAfterCheckoutError(db *gorm.DB, userID, key, hash string, expected *float64, original error) (*models.Order, error) {
	// Do not replace a domain error with a secondary database outage.
	// A confirmed conflict is authoritative; a confirmed committed order
	// resolves even an ambiguous commit error. No new mutation is attempted.
	existing, err := replayOrder(db, userID, key, hash, expected)
	if existing != nil || (err != nil && (err.Error() == "duplicate_request_conflict" || err.Error() == "checkout_changed")) {
		return existing, err
	}
	return nil, original
}

func ownedLivestream(tx *gorm.DB, userID, livestreamID string) (*models.Livestream, error) {
	var live models.Livestream
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&live, "id = ?", livestreamID).Error; err != nil {
		return nil, lookupError(err, "livestream_not_found")
	}
	if live.SellerID != userID {
		return nil, errors.New("forbidden")
	}
	return &live, nil
}

// Reserve stock for the live so ordinary and live orders cannot sell the same
// units. Removing the live product returns its unsold stock to the product.
func AddProductToLivestream(userID, livestreamID, productID string, discountPrice float64, stockQuantity int, isPinned bool) error {
	return transactLive(livestreamID, func(tx *gorm.DB) error {
		live, err := ownedLivestream(tx, userID, livestreamID)
		if err != nil {
			return err
		}
		return attachProduct(tx, live, userID, productID, discountPrice, stockQuantity, isPinned)
	})
}

// Create and reserve in the same transaction; a failed live attachment leaves no
// orphan catalog product and cannot deduct stock twice.
func CreateLivestreamProduct(ctx context.Context, userID, liveID string, input CreateProductInput, discount float64, quantity int, pinned bool) (*models.Product, error) {
	var product *models.Product
	err := businessTransaction(config.DB.WithContext(ctx), func(tx *gorm.DB) error {
		live, err := ownedLivestream(tx, userID, liveID)
		if err != nil {
			return err
		}
		if live.Status != "start" {
			return errors.New("livestream_not_active")
		}
		product, err = createProduct(tx, userID, input)
		if err != nil {
			return err
		}
		return attachProduct(tx, live, userID, product.ID, discount, quantity, pinned)
	})
	if err != nil {
		return nil, err
	}
	liveChanged(liveID)
	return product, nil
}

func attachProduct(tx *gorm.DB, live *models.Livestream, userID, productID string, discount float64, quantity int, pinned bool) error {
	if live.Status != "start" {
		return errors.New("livestream_not_active")
	}
	if quantity <= 0 {
		return errors.New("invalid_quantity")
	}
	// Live sale price is independent of catalog price (including higher prices).
	price, err := productPrice(discount)
	if err != nil {
		return err
	}
	var old models.LivestreamProduct
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("livestream_id = ? AND product_id = ?", live.ID, productID).Take(&old).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err == nil && old.Status != removedLivestreamProduct {
		return errors.New("product_already_in_livestream")
	}
	product, err := ownedProduct(tx, userID, productID)
	if err != nil {
		return err
	}
	if product.StockQuantity < quantity {
		return errors.New("insufficient_stock")
	}
	allocation := models.LivestreamProduct{
		ID: uuid.NewString(), LivestreamID: live.ID, ProductCode: productID,
		DiscountPrice: price, PriceAtPurchase: product.Price,
		ProductName: product.Name, ProductImage: product.ImageURL, Description: product.Description,
		StockQuantity: quantity, IsPinned: pinned, Status: "active",
	}
	if old.ID != "" {
		allocation.ID = old.ID
		err = tx.Save(&allocation).Error
	} else {
		err = tx.Create(&allocation).Error
	}
	if err != nil {
		return err
	}
	return tx.Model(product).Update("stock_quantity", product.StockQuantity-quantity).Error
}

const closedLivestreamProduct = "closed"
const removedLivestreamProduct = "removed"

// EndLivestream returns unreserved stock to the catalog and keeps allocations
// for orders that may still be cancelled or refunded after the live ends.
func EndLivestream(userID, livestreamID string) (*models.Livestream, error) {
	var live *models.Livestream
	err := businessTransaction(config.DB, func(tx *gorm.DB) error {
		var err error
		live, err = ownedLivestream(tx, userID, livestreamID)
		if err != nil {
			return err
		}
		return finishLivestream(tx, live)
	})
	if err != nil {
		return nil, err
	}
	liveChanged(live.ID)
	shippingChanged(live.ID)
	return live, nil
}

func finishLivestream(tx *gorm.DB, live *models.Livestream) error {
	var products []models.LivestreamProduct
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("livestream_id = ? AND status NOT IN ?", live.ID, []string{closedLivestreamProduct, removedLivestreamProduct}).
		Order("product_id ASC, id ASC").Find(&products).Error; err != nil {
		return err
	}
	for _, product := range products {
		if err := restoreCatalogStock(tx, product.ProductCode, product.StockQuantity); err != nil {
			return err
		}
		if err := tx.Model(&product).Updates(map[string]interface{}{
			"stock_quantity": 0, "status": closedLivestreamProduct,
		}).Error; err != nil {
			return err
		}
	}
	if live.Status == "end" && live.EndedAt != nil {
		return nil
	}
	endedAt := time.Now()
	live.Status, live.EndedAt = "end", &endedAt
	return tx.Model(live).Updates(map[string]interface{}{"status": live.Status, "ended_at": endedAt, "signal_expires_at": nil,
 "media_cleanup_due_at":gorm.Expr("UTC_TIMESTAMP(3)"),"media_cleanup_done_at":nil,"media_cleanup_attempts":0,
 "media_cleanup_token":nil,"media_cleanup_lease_until":nil,"media_check_token":nil,"media_check_lease_until":nil}).Error
}

func restoreCatalogStock(tx *gorm.DB, productID string, quantity int) error {
	if quantity == 0 {
		return nil
	}
	result := tx.Unscoped().Model(&models.Product{}).Where("id = ?", productID).
		UpdateColumn("stock_quantity", gorm.Expr("stock_quantity + ?", quantity))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("product_not_found")
	}
	return nil
}

func RemoveProductFromLivestream(userID, livestreamID, productID string) error {
	return transactLive(livestreamID, func(tx *gorm.DB) error {
		if _, err := ownedLivestream(tx, userID, livestreamID); err != nil {
			return err
		}
		var liveProduct models.LivestreamProduct
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("livestream_id = ? AND product_id = ?", livestreamID, productID).First(&liveProduct).Error; err != nil {
			return lookupError(err, "product_not_found_in_livestream")
		}
		var activeOrders int64
		if err := tx.Model(&models.Order{}).Joins("JOIN order_items ON order_items.order_id = orders.id").
			Where("orders.livestream_id = ? AND order_items.product_id = ? AND orders.status IN ?", livestreamID, productID, []string{"pending", "paid"}).Count(&activeOrders).Error; err != nil {
			return err
		}
		if activeOrders > 0 {
			return errors.New("product_has_active_orders")
		}
		if err := restoreCatalogStock(tx, productID, liveProduct.StockQuantity); err != nil {
			return err
		}
		return tx.Model(&liveProduct).Updates(map[string]any{"status": removedLivestreamProduct, "stock_quantity": 0, "is_pinned": false}).Error
	})
}

// Discover the immutable live reference using an authorized, non-locking
// read, then acquire Live -> Order. Recheck ownership after acquiring locks.
// All live inventory mutations serialize on the live row before allocations.
func lockOrder(tx *gorm.DB, scope func(*gorm.DB) *gorm.DB, orderID string) (*models.Order, error) {
	var locator models.Order
	if err := scope(tx).Select("orders.id", "orders.livestream_id").Take(&locator, "orders.id = ?", orderID).Error; err != nil {
		return nil, lookupError(err, "order_not_found")
	}
	if locator.LivestreamID != nil {
		var live models.Livestream
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&live, "id = ?", *locator.LivestreamID).Error; err != nil {
			return nil, lookupError(err, "livestream_not_found")
		}
	}
	var order models.Order
	if err := scope(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&order, "orders.id = ?", orderID).Error; err != nil {
		return nil, lookupError(err, "order_not_found")
	}
	if (locator.LivestreamID == nil) != (order.LivestreamID == nil) ||
		(locator.LivestreamID != nil && *locator.LivestreamID != *order.LivestreamID) {
		return nil, errors.New("checkout_changed")
	}
	return &order, nil
}

func lockSellerOrder(tx *gorm.DB, sellerID, orderID string) (*models.Order, error) {
	order, err := lockOrder(tx, func(db *gorm.DB) *gorm.DB { return sellerOrders(db, sellerID) }, orderID)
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
	return CancelOrderContext(context.Background(), buyerID, orderID)
}
func CancelOrderContext(ctx context.Context, buyerID, orderID string) error {
	return financialMutation(ctx, buyerID, orderID, func(tx *gorm.DB) error {
		order, err := lockOrder(tx, func(db *gorm.DB) *gorm.DB { return buyerOrders(db, buyerID) }, orderID)
		if err != nil {
			return err
		}
		if !finance.CanTransition(finance.State(order.Status),finance.Cancelled) {
			return errors.New("order_not_pending")
		}
		return closeOrderAndRestoreStock(tx, order, finance.Cancelled, "")
	})
}

func RefundOrder(sellerID, orderID, refundReason string) error {
	return RefundOrderContext(context.Background(), sellerID, orderID, refundReason)
}
func RefundOrderContext(ctx context.Context, sellerID, orderID, refundReason string) error {
	refundReason = strings.TrimSpace(refundReason)
	if refundReason == "" || utf8.RuneCountInString(refundReason)>255 {
		return errors.New("invalid_refund_reason")
	}
	return financialMutation(ctx, sellerID, orderID, func(tx *gorm.DB) error {
		order, err := lockSellerOrder(tx, sellerID, orderID)
		if err != nil {
			return err
		}
		if !finance.CanTransition(finance.State(order.Status),finance.Refunded) {
			return errors.New("order_not_paid")
		}
		return closeOrderAndRestoreStock(tx, order, finance.Refunded, refundReason)
	})
}

func closeOrderAndRestoreStock(tx *gorm.DB, order *models.Order, next finance.State, reason string) error {
	snapshot,err:=lockFinancialSnapshot(tx,order)
	if err!=nil{return err}
	if err:=tx.Model(snapshot.Payment).Update("status",string(next)).Error;err!=nil{return err}
	if err:=tx.Model(order).Updates(map[string]interface{}{"status":string(next),"refund_reason":reason}).Error;err!=nil{return err}
	for _,item:=range snapshot.Items{
		if err:=restoreOrderItemStock(tx,order.LivestreamID,item);err!=nil{return err}
	}
	return nil
}

func restoreOrderItemStock(tx *gorm.DB, livestreamID *string, item models.OrderItem) error {
	if livestreamID == nil {
		return restoreCatalogStock(tx, item.ProductID, item.Quantity)
	}
	var liveProduct models.LivestreamProduct
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Take(&liveProduct, "livestream_id = ? AND product_id = ?", *livestreamID, item.ProductID).Error; err != nil {
		return lookupError(err, "product_not_found_in_livestream")
	}
	if liveProduct.Status == closedLivestreamProduct || liveProduct.Status == removedLivestreamProduct {
		return restoreCatalogStock(tx, item.ProductID, item.Quantity)
	}
	return tx.Model(&liveProduct).UpdateColumn("stock_quantity", gorm.Expr("stock_quantity + ?", item.Quantity)).Error
}

// This records the internal payment status; it does not charge a payment gateway.
func PayOrder(sellerID, orderID, paymentMethod string) error {
	return PayOrderContext(context.Background(), sellerID, orderID, paymentMethod)
}
func PayOrderContext(ctx context.Context, sellerID, orderID, paymentMethod string) error {
	method,ok:=finance.PaymentMethod(paymentMethod)
	if !ok{return errors.New("invalid_payment_method")}
	return financialMutation(ctx, sellerID, orderID, func(tx *gorm.DB) error {
		order, err := lockSellerOrder(tx, sellerID, orderID)
		if err != nil {
			return err
		}
		if !finance.CanTransition(finance.State(order.Status),finance.Paid) {
			return errors.New("order_not_pending")
		}
		snapshot,err:=lockFinancialSnapshot(tx,order)
		if err!=nil{return err}
		// Record actual supported method without changing amounts or quote.
		if err := tx.Model(snapshot.Payment).Updates(map[string]interface{}{"payment_method": method, "status": string(finance.Paid)}).Error; err != nil {
			return err
		}
		return tx.Model(order).Update("status", string(finance.Paid)).Error
	})
}
