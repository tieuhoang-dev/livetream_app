package models

import "time"

// One durable opaque binding per app session per room. Viewer tabs have
// separate signed identities derived from this binding, not separate rows.
type LiveMediaBinding struct {
	ID string `gorm:"type:char(36);primaryKey" json:"-"`
	LivestreamID string `gorm:"type:char(36);not null;uniqueIndex:uq_live_media_session,priority:1" json:"-"`
	SessionID string `gorm:"type:char(36);not null;uniqueIndex:uq_live_media_session,priority:2;index" json:"-"`
	UserID string `gorm:"type:char(36);not null" json:"-"`
	CreatedAt time.Time `json:"-"`
}
