package middlewares

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/utils"
	"livesteam_app/internal/session"
)

var ErrNoJWTSecret = errors.New("JWT_SECRET not set")

// Verified token identity is distinct from an authenticated account.
// Only signature- and expiry-checked JWTs can populate this context value.
const verifiedTokenKey = "middlewares.verifiedJWT"

type verifiedToken struct {
	id uuid.UUID
	expiry time.Time
	claims *utils.AccessClaims
}

func verifyToken(raw string)(verifiedToken,error){
	claims,err:=utils.ParseAccessToken(raw)
	if err!=nil{return verifiedToken{},errors.New("Invalid token")}
	return verifiedToken{id:uuid.MustParse(claims.UserID),expiry:claims.ExpiresAt.Time,claims:claims},nil
}

func AuthenticateSession(ctx context.Context, raw string)(*utils.AccessClaims,error){
	t,err:=verifyToken(raw);if err!=nil{return nil,err}
	if err=session.Validate(ctx,t.id.String(),t.claims.SessionID);err!=nil{return nil,err}
	return t.claims,nil
}
func SessionIdentifier(c *gin.Context) string {
	v,_:=c.Get(verifiedTokenKey)
	t,ok:=v.(verifiedToken);if !ok||t.claims==nil{return ""}
	return t.claims.SessionID
}
func RequireLiveSession(c *gin.Context){
	if err:=session.Validate(c.Request.Context(),VerifiedUserIdentifier(c),SessionIdentifier(c));err!=nil{
		status:=401;if errors.Is(err,session.ErrUnavailable){status=503}
		c.AbortWithStatusJSON(status,gin.H{"error":err.Error()});return
	}
	c.Next()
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
	if err := session.Validate(ctx,token.id.String(),token.claims.SessionID);err!=nil{return nil,time.Time{},err}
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
	fields := strings.Fields(c.GetHeader("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0],"Bearer") {
		authFailure(c, errors.New("Authorization token missing"))
		return false
	}
	verified, err := verifyToken(fields[1])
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
	if token.claims==nil { authFailure(c,errors.New("Invalid token"));return false }
	user:=&models.User{ID:token.id.String(),Username:token.claims.Username,Avatar:token.claims.Avatar,Role:token.claims.Role,IsVerified:true,Status:"active"}
	if load!=nil {
		var err error
		user,err=load(c.Request.Context(),token.id)
		if err!=nil{authFailure(c,err);return false}
	}
	c.Set("userID", token.id)
	c.Set("username", user.Username)
	c.Set("user", *user)
	return true
}

// AuthenticatedHandlers verifies signed access claims before rate limits.
// Sensitive routes append RequireLiveSession after these handlers.
func AuthenticatedHandlers(limits ...gin.HandlerFunc) []gin.HandlerFunc {
	return authenticatedHandlers(nil, limits...)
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

// AuthMiddleware validates signed access claims without a database lookup.
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if verifyRequest(c) && requireAccount(c, nil) {
			c.Next()
		}
	}
}
