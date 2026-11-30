package models

import "time"

type Session struct {
	ID string `gorm:"type:char(36);primaryKey" json:"id"`
	UserID string `gorm:"type:char(36);not null;index" json:"-"`
	UserAgent string `gorm:"size:512" json:"user_agent"`
	IPAddress string `gorm:"size:64" json:"ip_address"`
	CreatedAt time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt time.Time `gorm:"not null;index" json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	RevokeReason string `gorm:"size:32" json:"-"`
}

type RefreshToken struct {
	ID string `gorm:"type:char(36);primaryKey" json:"-"`
	SessionID string `gorm:"type:char(36);not null;index" json:"-"`
	TokenHash []byte `gorm:"type:binary(32);not null;uniqueIndex" json:"-"`
	CreatedAt time.Time `json:"-"`
	ExpiresAt time.Time `gorm:"not null;index" json:"-"`
	UsedAt *time.Time `json:"-"`
}
