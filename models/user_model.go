package models

import "time"

type User struct {
	ID                     string     `gorm:"type:char(36);primary_key" json:"id"`
	Username               string     `gorm:"size:255;unique;not null" json:"username"`
	Fullname               string     `gorm:"size:255;not null" json:"-"`
	Email                  string     `gorm:"size:255;unique;not null" json:"-"`
	PasswordHash           string     `gorm:"size:255;not null" json:"-"`
	Avatar                 string     `gorm:"size:255" json:"avatar"`
	Role                   string     `gorm:"size:50;not null" json:"-"`
	IsVerified             bool       `gorm:"not null" json:"-"`
	VerificationCodeHash   string     `gorm:"size:255" json:"-"`
	VerificationExpiresAt  *time.Time `json:"-"`
	PasswordResetCodeHash  string     `gorm:"size:255" json:"-"`
	PasswordResetExpiresAt *time.Time `json:"-"`
	Status                 string     `gorm:"size:50;not null" json:"-"`
	CreatedAt              time.Time  `json:"-"`
	UpdatedAt              time.Time  `json:"-"`

	//relationships
	Wallet []Wallet `gorm:"foreignKey:UserID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;" json:"-"`
}

var RegisterInput struct {
	Username string `json:"username" binding:"required"`
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

// PublicUser is the allowlisted profile shape for public API responses.
type PublicUser struct {
	ID string `json:"id"`
	Username string `json:"username"`
	Avatar string `json:"avatar"`
}

func (u User) PublicProfile() PublicUser {
	return PublicUser{ID: u.ID, Username: u.Username, Avatar: u.Avatar}
}
