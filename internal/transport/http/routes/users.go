package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupUserRoutes(r *gin.Engine) {
	userGroup := r.Group("/api/users")
	userGroup.Use(middleware.RateLimit(
		database.RedisClient,
		"ip",
		5,
		1,
		middleware.IPIdentifier,
	))
	userGroup.POST("/register", handlers.RegisterUser)
	userGroup.POST("/verify", handlers.VerifyUser)
	userGroup.POST("/login", handlers.Login)
	userGroup.POST("/password/reset-request", handlers.ResetPasswordRequest)
	userGroup.POST("/password/reset", handlers.ResetPassword)

	profileGroup := protected(userGroup.Group("/me"), middleware.RateLimit(
		database.RedisClient,
		"user_id",
		5,
		1,
		middleware.VerifiedUserIdentifier,
	))
	profileGroup.handle("PUT", "", handlers.UpdateProfile)
	profileGroup.handle("POST", "/avatar", handlers.UploadAvatar)
}
