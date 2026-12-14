package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupDeliveryRoutes(r *gin.Engine) {
	delivery := protected(r.Group("/api/delivery"),
		middleware.RateLimit(database.RedisClient, "reverse_geocode", 3, 0.2, middleware.VerifiedUserIdentifier),
	)
	delivery.handle("POST", "/reverse-geocode", handlers.ReverseGeocode)
}
