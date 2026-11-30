package models

import "time"

// UploadAllocation accounts for newly allocated public image storage. Old
// files pre-dating the ledger are not included.
type UploadAllocation struct {
	ID string `gorm:"type:char(36);primaryKey" json:"-"`
	UserID string `gorm:"type:char(36);not null;index" json:"-"`
	Path string `gorm:"size:255;not null;uniqueIndex" json:"-"`
	Bytes int64 `gorm:"not null" json:"-"`
	CreatedAt time.Time `json:"-"`
}

// One shared SQL row serializes reservations across backend instances.
type UploadQuotaLock struct {
	ID string `gorm:"size:16;primaryKey"`
}
