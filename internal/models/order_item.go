package models

import "time"

type OrderItem struct {
	ID              string    `gorm:"type:char(36);primary_key" json:"id"`
	OrderID         string    `gorm:"type:char(36);not null;index:idx_order_items_order_product,priority:1;index:idx_order_items_product_order,priority:2;index:idx_order_items_order_created,priority:1" json:"order_id"`
	ProductID       string    `gorm:"type:char(36);not null;index:idx_order_items_order_product,priority:2;index:idx_order_items_product_order,priority:1" json:"product_id"`
	Quantity        int       `gorm:"type:int;not null" json:"quantity"`
	PriceAtPurchase float64   `gorm:"type:decimal(10,2);not null" json:"price_at_purchase"`
	CreatedAt       time.Time `gorm:"index:idx_order_items_order_created,priority:2" json:"created_at"`
	Order           Order     `gorm:"foreignKey:OrderID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"order"`
	Product         Product   `gorm:"foreignKey:ProductID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"product"`
}
