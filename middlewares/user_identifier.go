package middlewares

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// UserIdentifier returns the authenticated user ID stored by AuthMiddleware.
// An empty result causes RateLimit to reject unauthenticated requests.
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
