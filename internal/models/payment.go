package models

import "time"

type Payment struct {
	ID            string  `gorm:"type:char(36);primary_key" json:"id"`
	OrderID       string  `gorm:"type:char(36);not null;index:idx_payments_order_created,priority:1" json:"order_id"`
	PaymentMethod string  `gorm:"size:50;not null" json:"payment_method"`
	Amount        float64 `gorm:"type:decimal(15,2);not null" json:"amount"`
	Status        string  `gorm:"size:50;not null" json:"status"`
	// Legacy gateway column retained for schema compatibility.
	TransactionID string    `gorm:"size:255" json:"transaction_id"`
	CreatedAt     time.Time `gorm:"index:idx_payments_order_created,priority:2" json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`

	Order Order `gorm:"foreignKey:OrderID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"order"`
}
