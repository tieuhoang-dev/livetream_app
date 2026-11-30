package utils

import (
	"errors"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const AccessTokenTTL = 5*time.Minute
const AccessIssuer = "livemart-api"
const AccessAudience = "livemart-client"

type AccessClaims struct {
	SessionID string `json:"sid"`
	UserID string `json:"user_id"`
	Role string `json:"role"`
	Username string `json:"username"`
	Avatar string `json:"avatar,omitempty"`
	jwt.RegisteredClaims
}

func GenerateAccessToken(userID, sessionID, role, username, avatar string, sessionExpiry time.Time) (string, time.Time, error) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" { return "", time.Time{}, errors.New("JWT_SECRET is not set") }
	now := time.Now().UTC().Truncate(time.Second)
	expiry := now.Add(AccessTokenTTL)
	if sessionExpiry.Before(expiry) { expiry = sessionExpiry.Truncate(time.Second) }
	if !expiry.After(now) { return "", time.Time{}, errors.New("session expired") }
	claims := AccessClaims{SessionID:sessionID, UserID:userID, Role:role, Username:username, Avatar:avatar,
		RegisteredClaims:jwt.RegisteredClaims{Subject:userID, Issuer:AccessIssuer, Audience:jwt.ClaimStrings{AccessAudience}, ID:uuid.NewString(), IssuedAt:jwt.NewNumericDate(now), ExpiresAt:jwt.NewNumericDate(expiry)}}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	return raw, expiry, err
}

// GenerateJWT is retained for existing callers, but signs only a short-lived
// access token. Production login uses a persisted session via session.Create.
// A standalone token cannot pass a session-backed sensitive operation.
func GenerateJWT(userID, role, username string) (string, error) {
	raw, _, err := GenerateAccessToken(userID, uuid.NewString(), role, username, "", time.Now().Add(AccessTokenTTL))
	return raw, err
}

func ParseAccessToken(raw string) (*AccessClaims, error) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" { return nil, errors.New("JWT_SECRET is not set") }
	claims := new(AccessClaims)
	token, err := jwt.ParseWithClaims(raw, claims, func(*jwt.Token)(any,error){return []byte(secret),nil},
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuer(AccessIssuer), jwt.WithAudience(AccessAudience), jwt.WithIssuedAt())
	if err != nil || !token.Valid || claims.IssuedAt == nil || claims.ExpiresAt == nil ||
		claims.Subject != claims.UserID || claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > AccessTokenTTL ||
		!claims.ExpiresAt.Time.After(claims.IssuedAt.Time) {
		return nil, errors.New("invalid access token")
	}
	for _, v := range []string{claims.Subject,claims.SessionID,claims.ID} {
		id, err := uuid.Parse(v)
		if err != nil || id == uuid.Nil || id.String() != v { return nil, errors.New("invalid access token") }
	}
	return claims,nil
}
