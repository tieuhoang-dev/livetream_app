package orders

import (
	"database/sql"
	"time"

	"gorm.io/gorm"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
)

const orderViewColumns = "orders.id, orders.livestream_id, orders.total_amount, orders.items_subtotal, orders.shipping_fee, orders.status, orders.refund_reason, orders.created_at, orders.updated_at"

type OrderQuery struct {
	common.Pagination
	Channel string `form:"channel" binding:"omitempty,oneof=offline live"`
	Status  string `form:"status" binding:"omitempty,oneof=pending paid cancelled refunded"`
}

type OrderView struct {
	ID            string    `json:"id"`
	LivestreamID  *string   `json:"livestream_id"`
	TotalAmount   float64   `json:"total_amount"`
	ItemsSubtotal *float64  `json:"items_subtotal"`
	ShippingFee   *float64  `json:"shipping_fee"`
	Status        string    `json:"status"`
	RefundReason  string    `json:"refund_reason"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type OrderItemView struct {
	ProductID       string  `json:"product_id"`
	Name            string  `json:"name"`
	ImageURL        string  `json:"image_url"`
	Quantity        int     `json:"quantity"`
	PriceAtPurchase float64 `json:"price_at_purchase"`
}

type OrderPaymentView struct {
	Method string  `json:"payment_method" gorm:"column:payment_method"`
	Status string  `json:"status"`
	Amount float64 `json:"amount"`
}

type OrderDetail struct {
	OrderView
	Items    []OrderItemView       `json:"items"`
	Payment  *OrderPaymentView     `json:"payment"`
	Delivery *models.OrderDelivery `json:"delivery"`
}

func buyerOrders(db *gorm.DB, buyerID string) *gorm.DB {
	return db.Model(&models.Order{}).Where("orders.user_id = ?", buyerID)
}

func sellerOrders(db *gorm.DB, sellerID string) *gorm.DB {
	// Include products.seller_id = ? in the positive EXISTS subquery so MySQL's
	// semi-join optimizer can drive from this seller's products -> order_items -> orders
	// instead of scanning every order across all sellers. Logically identical to
	// EXISTS(order_items) AND NOT EXISTS(non-seller/missing product items).
	sellerItems := db.Model(&models.OrderItem{}).Select("1").
		Joins("JOIN products ON products.id = order_items.product_id").
		Where("order_items.order_id = orders.id AND products.seller_id = ?", sellerID)
	otherItems := db.Model(&models.OrderItem{}).Select("1").
		Joins("LEFT JOIN products ON products.id = order_items.product_id").
		Where("order_items.order_id = orders.id AND (products.id IS NULL OR products.seller_id <> ?)", sellerID)
	live := db.Model(&models.Livestream{}).Select("1").
		Where("livestreams.id = orders.livestream_id AND livestreams.seller_id = ?", sellerID)
	return db.Model(&models.Order{}).Where("(orders.livestream_id IS NULL OR EXISTS (?))", live).
		Where("EXISTS (?) AND NOT EXISTS (?)", sellerItems, otherItems)
}

func filterOrderChannel(query *gorm.DB, channel string) *gorm.DB {
	switch channel {
	case "offline":
		return query.Where("orders.livestream_id IS NULL")
	case "live":
		return query.Where("orders.livestream_id IS NOT NULL")
	}
	return query
}

func ListOrders(buyerID string, input OrderQuery) ([]OrderView, int64, error) {
	return listOrders(filterOrderChannel(buyerOrders(database.DB, buyerID), input.Channel), input.Pagination, input.Status)
}

func ListSellerOrders(sellerID string, input OrderQuery) ([]OrderView, int64, error) {
	query := sellerOrders(database.DB, sellerID).Where("orders.user_id <> ?", sellerID)
	return listOrders(filterOrderChannel(query, input.Channel), input.Pagination, input.Status)
}

func ListOfflineSales(sellerID string, page common.Pagination, status string) ([]OrderView, int64, error) {
	return listOrders(filterOrderChannel(sellerOrders(database.DB, sellerID), "offline"), page, status)
}

func listOrders(query *gorm.DB, page common.Pagination, status string) ([]OrderView, int64, error) {
	if status != "" {
		query = query.Where("orders.status = ?", status)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	items := make([]OrderView, 0)
	if total == 0 || int64(page.Offset()) >= total {
		return items, total, nil
	}
	err := query.Select(orderViewColumns).Order("orders.created_at DESC, orders.id DESC").Offset(page.Offset()).Limit(page.PageSize).Find(&items).Error
	return items, total, err
}

func GetOrder(buyerID, orderID string) (*OrderDetail, error) {
	return getOrder(orderID, func(tx *gorm.DB) *gorm.DB { return buyerOrders(tx, buyerID) })
}

func GetOfflineSale(sellerID, orderID string) (*OrderDetail, error) {
	return getOrder(orderID, func(tx *gorm.DB) *gorm.DB {
		return filterOrderChannel(sellerOrders(tx, sellerID), "offline")
	})
}

func GetSellerOrder(sellerID, orderID string) (*OrderDetail, error) {
	return getOrder(orderID, func(tx *gorm.DB) *gorm.DB {
		return sellerOrders(tx, sellerID).Where("orders.user_id <> ?", sellerID)
	})
}

func getOrder(orderID string, scope func(*gorm.DB) *gorm.DB) (*OrderDetail, error) {
	detail := OrderDetail{Items: make([]OrderItemView, 0)}
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		if err := scope(tx).Select(orderViewColumns).Where("orders.id = ?", orderID).Take(&detail.OrderView).Error; err != nil {
			return common.LookupError(err, "order_not_found")
		}
		if err := tx.Model(&models.OrderItem{}).Where("order_items.order_id = ?", orderID).
			Joins("LEFT JOIN products ON products.id = order_items.product_id").
			Select(`order_items.product_id, order_items.quantity, order_items.price_at_purchase,
				COALESCE(products.name, '') AS name, COALESCE(products.image_url, '') AS image_url`).
			Order("order_items.created_at ASC, order_items.id ASC").Find(&detail.Items).Error; err != nil {
			return err
		}
		var payments []OrderPaymentView
		if err := tx.Model(&models.Payment{}).Select("payment_method, status, amount").Where("order_id = ?", orderID).
			Order("created_at ASC, id ASC").Limit(1).Find(&payments).Error; err != nil {
			return err
		}
		if len(payments) > 0 {
			detail.Payment = &payments[0]
		}
		var delivery []models.OrderDelivery
		if err := tx.Where("order_id = ?", orderID).Limit(1).Find(&delivery).Error; err != nil {
			return err
		}
		if len(delivery) > 0 {
			detail.Delivery = &delivery[0]
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return &detail, nil
}
