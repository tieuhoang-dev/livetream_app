package models

import "time"

type Livestream struct {
	ID              string     `gorm:"type:char(36);primary_key" json:"id"`
	SellerID        string     `gorm:"type:char(36);not null;index:idx_livestreams_seller_started,priority:1" json:"seller_id"`
	Title           string     `gorm:"size:255;not null" json:"title"`
	Status          string     `gorm:"size:50;not null;index:idx_livestreams_status_started,priority:1;index:idx_live_check_due,priority:1;index:idx_live_cleanup_due,priority:1" json:"status"`
	StreamURL       string     `gorm:"size:255;not null" json:"-"`
	StartedAt       time.Time  `gorm:"index:idx_livestreams_status_started,priority:2;index:idx_livestreams_seller_started,priority:2" json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
	LastSignalAt    *time.Time `json:"-"`
	SignalExpiresAt *time.Time `gorm:"index" json:"-"`

	MediaCheckDueAt *time.Time `gorm:"index:idx_live_check_due,priority:2" json:"-"`
 MediaCheckLeaseUntil *time.Time `json:"-"`
 MediaCheckToken *string `gorm:"type:char(36)" json:"-"`
 MediaCleanupDueAt *time.Time `gorm:"index:idx_live_cleanup_due,priority:3" json:"-"`
 MediaCleanupDoneAt *time.Time `gorm:"index:idx_live_cleanup_due,priority:2" json:"-"`
 MediaCleanupLeaseUntil *time.Time `json:"-"`
 MediaCleanupToken *string `gorm:"type:char(36)" json:"-"`
 MediaCleanupAttempts int `gorm:"not null;default:0" json:"-"`

	MediaPublisherBindingID *string `gorm:"type:char(36)" json:"-"`
	MediaPublisherGeneration *string `gorm:"type:char(36)" json:"-"`

	User User `gorm:"foreignKey:SellerID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"-"`
}
