package app

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"livesteam_app/internal/origin"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	"livesteam_app/middlewares"
	"livesteam_app/routes"
	"livesteam_app/teststudio"
)

func newRouter() (*gin.Engine, error) {
	if err := os.MkdirAll("uploads", 0755); err != nil {
		return nil, fmt.Errorf("prepare uploads: %w", err)
	}
	router := gin.New()
	router.Use(securityHeaders())
	router.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true}))
	router.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		log.Print("HTTP handler panic")
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
	}))
	if err := configureTrustedProxies(router, os.Getenv("TRUSTED_PROXIES")); err != nil {
		return nil, err
	}
	router.Use(cors.New(cors.Config{
		AllowOriginFunc: origin.Listed,
		AllowCredentials:true,
		AllowMethods:    []string{"GET", "POST", "PUT", "PATCH", "DELETE"},
		AllowHeaders:    []string{"Origin", "Content-Type", "Authorization", "X-Session-Request"},
		ExposeHeaders:   []string{"Content-Length","Retry-After"},
		MaxAge:          12 * time.Hour,
	}))
	router.Static("/uploads", filepath.Join(".", "uploads"))
	if os.Getenv("ENABLE_TESTSTUDIO")=="true" {
		router.GET("/teststudio/*path", gin.WrapH(http.StripPrefix("/teststudio", teststudio.Handler())))
	}
	if err := installAPIRateLimits(router, config.RedisClient); err != nil {
		return nil, err
	}
	router.Use(apiOnly(middlewares.LimitRequestBody()))
	routes.Setup(router)
	return router, nil
}
