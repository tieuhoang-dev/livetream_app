package routes

import (
	"livesteam_app/config"
	"github.com/gin-gonic/gin"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupDeliveryRoutes(r *gin.Engine) {
	r.POST("/api/delivery/reverse-geocode", middlewares.AuthMiddleware(),
		middlewares.RateLimit(config.RedisClient, "reverse_geocode", 3, 0.2, middlewares.UserIdentifier),
		controllers.ReverseGeocode,
	)
}
