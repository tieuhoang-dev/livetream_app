package models

import "time"

// Shared SQL coordination row. Admission uses a short row lock; the
// maintenance sweep uses a time-limited, fenced lease without holding SQL
// locks across media calls.
type LiveCoordination struct{
 ID string `gorm:"size:32;primaryKey" json:"-"`
 LeaseToken *string `gorm:"type:char(36)" json:"-"`
 LeaseUntil *time.Time `json:"-"`
}
