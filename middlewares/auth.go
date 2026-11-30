package middlewares

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"livesteam_app/config"
	"livesteam_app/models"
)

var ErrNoJWTSecret = errors.New("JWT_SECRET not set")

// Verified token identity is distinct from an authenticated account.
// Only signature- and expiry-checked JWTs can populate this context value.
const verifiedTokenKey = "middlewares.verifiedJWT"

type verifiedToken struct {
	id     uuid.UUID
	expiry time.Time
}

func verifyToken(tokenString string) (verifiedToken, error) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return verifiedToken{}, ErrNoJWTSecret
	}
	token, err := jwt.Parse(tokenString, func(*jwt.Token) (any, error) { return []byte(secret), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return verifiedToken{}, errors.New("Invalid token")
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return verifiedToken{}, errors.New("Invalid token claims")
	}
	userID, _ := claims["user_id"].(string)
	id, err := uuid.Parse(userID)
	if err != nil || id == uuid.Nil {
		return verifiedToken{}, errors.New("Invalid user ID in token")
	}
	expiry, err := claims.GetExpirationTime()
	if err != nil || expiry == nil {
		return verifiedToken{}, errors.New("Invalid token")
	}
	return verifiedToken{id: id, expiry: expiry.Time}, nil
}

func loadActiveAccount(ctx context.Context, id uuid.UUID) (*models.User, error) {
	if config.DB == nil {
		return nil, errors.New("Database not initialized")
	}
	var user models.User
	if err := config.DB.WithContext(ctx).First(&user, "id = ?", id.String()).Error; err != nil {
		return nil, errors.New("User not found")
	}
	if !user.IsVerified {
		return nil, errors.New("User not verified")
	}
	if user.Status != "active" {
		return nil, errors.New("User is not active")
	}
	return &user, nil
}

// Authenticate retains full authentication for WebSocket and other callers.
func Authenticate(ctx context.Context, tokenString string) (*models.User, time.Time, error) {
	token, err := verifyToken(tokenString)
	if err != nil {
		return nil, time.Time{}, err
	}
	user, err := loadActiveAccount(ctx, token.id)
	if err != nil {
		return nil, time.Time{}, err
	}
	return user, token.expiry, nil
}

func authFailure(c *gin.Context, err error) {
	status := http.StatusUnauthorized
	if errors.Is(err, ErrNoJWTSecret) {
		status = http.StatusInternalServerError
	}
	c.AbortWithStatusJSON(status, gin.H{"error": err.Error()})
}

func verifyRequest(c *gin.Context) bool {
	token := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	if token == "" {
		token = c.Query("token")
	}
	if token == "" {
		authFailure(c, errors.New("Authorization token missing"))
		return false
	}
	verified, err := verifyToken(token)
	if err != nil {
		authFailure(c, err)
		return false
	}
	c.Set(verifiedTokenKey, verified)
	return true
}

// VerifiedUserIdentifier is only for rate limiting before the account lookup.
// It is not evidence that an account exists, is active or is authorized.
func VerifiedUserIdentifier(c *gin.Context) string {
	value, _ := c.Get(verifiedTokenKey)
	token, ok := value.(verifiedToken)
	if !ok || token.id == uuid.Nil || !time.Now().Before(token.expiry) {
		return ""
	}
	return token.id.String()
}

type accountLoader func(context.Context, uuid.UUID) (*models.User, error)

func requireAccount(c *gin.Context, load accountLoader) bool {
	value, _ := c.Get(verifiedTokenKey)
	token, ok := value.(verifiedToken)
	if !ok || token.id == uuid.Nil || !time.Now().Before(token.expiry) {
		authFailure(c, errors.New("Invalid token"))
		return false
	}
	user, err := load(c.Request.Context(), token.id)
	if err != nil {
		authFailure(c, err)
		return false
	}
	// Keep the established controller context contract; never use JWT roles
	// or usernames in place of the current database account.
	c.Set("userID", token.id)
	c.Set("username", user.Username)
	c.Set("user", *user)
	return true
}

// AuthenticatedHandlers constructs a complete protected HTTP chain. Limits
// must use VerifiedUserIdentifier and run before the mandatory account lookup.
func AuthenticatedHandlers(limits ...gin.HandlerFunc) []gin.HandlerFunc {
	return authenticatedHandlers(loadActiveAccount, limits...)
}

func authenticatedHandlers(load accountLoader, limits ...gin.HandlerFunc) []gin.HandlerFunc {
	handlers := []gin.HandlerFunc{func(c *gin.Context) {
		if verifyRequest(c) {
			c.Next()
		}
	}}
	handlers = append(handlers, limits...)
	return append(handlers, func(c *gin.Context) {
		if requireAccount(c, load) {
			c.Next()
		}
	})
}

// AuthMiddleware remains a complete authentication middleware for callers
// that do not need a user rate limiter between verification and lookup.
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if verifyRequest(c) && requireAccount(c, loadActiveAccount) {
			c.Next()
		}
	}
}
