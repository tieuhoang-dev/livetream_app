package models

import (
	"time"

	"gorm.io/gorm"
)

type Product struct {
	Parcel    ProductParcel `json:"parcel" gorm:"embedded;embeddedPrefix:parcel_"`
	ID        string        `gorm:"type:char(36);primary_key" json:"id"`
	SellerID  string        `gorm:"type:char(36);not null;index:idx_products_seller_deleted_created,priority:1" json:"seller_id"`
	Name      string        `gorm:"size:255;not null" json:"name"`
	Price     float64       `gorm:"type:decimal(10,2);not null" json:"price"`
	// Legacy column retained for schema compatibility; purchase snapshots live on OrderItem and LivestreamProduct.
	PriceAtPurchase float64        `gorm:"type:decimal(10,2);not null" json:"price_at_purchase"`
	ImageURL        string         `gorm:"size:255;not null" json:"image_url"`
	StockQuantity   int            `gorm:"type:int;not null" json:"stock_quantity"`
	Description     string         `gorm:"size:255;not null" json:"description"`
	CreatedAt       time.Time      `gorm:"index:idx_products_seller_deleted_created,priority:3;index:idx_products_deleted_created,priority:2" json:"created_at"`
	DeletedAt       gorm.DeletedAt `gorm:"index;index:idx_products_seller_deleted_created,priority:2;index:idx_products_deleted_created,priority:1" json:"-"`

	User User `gorm:"foreignKey:SellerID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"user"`
}
