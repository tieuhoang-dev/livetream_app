package routes

import (
	"livesteam_app/config"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"

	"github.com/gin-gonic/gin"
)

func SetupUserRoutes(r *gin.Engine) {
	userGroup := r.Group("/api/users")
	userGroup.Use(middlewares.RateLimit(
		config.RedisClient,
		"ip",
		5,
		1,
		func(c *gin.Context) string {
			return c.ClientIP()
		},
	))
	userGroup.POST("/register", controllers.RegisterUser)
	userGroup.POST("/verify", controllers.VerifyUser)
	userGroup.POST("/login", controllers.Login)
	userGroup.POST("/password/reset-request", controllers.ResetPasswordRequest)
	userGroup.POST("/password/reset", controllers.ResetPassword)

	profileGroup := userGroup.Group("/me", middlewares.AuthMiddleware())
	profileGroup.Use(middlewares.RateLimit(
		config.RedisClient,
		"user_id",
		5,
		1,
		func(c *gin.Context) string {
			return c.GetString("user_id")
		},
	))
	profileGroup.PUT("", controllers.UpdateProfile)
	profileGroup.POST("/avatar", controllers.UploadAvatar)

}
