package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// AuthMiddleware remains a complete authentication middleware retained for
// backward compatibility with callers that do not insert intermediate limits.
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if verifyRequest(c) && requireAccount(c, loadActiveAccount) {
			c.Next()
		}
	}
}

// UserIdentifier returns the authenticated user ID stored after account lookup.
// Production routes now use VerifiedUserIdentifier before account lookup.
func UserIdentifier(c *gin.Context) string {
	value, exists := c.Get("userID")
	if !exists {
		return ""
	}
	id, ok := value.(uuid.UUID)
	if !ok || id == uuid.Nil {
		return ""
	}
	return id.String()
}
