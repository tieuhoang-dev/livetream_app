package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupDeliveryRoutes(r *gin.Engine) {
	delivery := protected(r.Group("/api/delivery"),
		middlewares.RateLimit(config.RedisClient, "reverse_geocode", 3, 0.2, middlewares.VerifiedUserIdentifier),
	)
	delivery.handle("POST", "/reverse-geocode", controllers.ReverseGeocode)
}
