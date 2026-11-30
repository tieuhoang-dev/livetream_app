package app

import (
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

func securityHeaders()gin.HandlerFunc{
	return func(c *gin.Context){
		c.Header("X-Content-Type-Options","nosniff")
		c.Header("X-Frame-Options","DENY")
		c.Header("Referrer-Policy","no-referrer")
		// CSP for JSON and static image endpoints, not the explicitly enabled Studio.
		if !strings.HasPrefix(c.Request.URL.Path,"/teststudio/"){
			c.Header("Content-Security-Policy","default-src 'none'; frame-ancestors 'none'; sandbox")
		}
		// Explicit flag for HTTPS-terminated deployments. Never infer TLS from
		// untrusted X-Forwarded-Proto.
		if c.Request.TLS!=nil||os.Getenv("ENABLE_HSTS")=="true"{c.Header("Strict-Transport-Security","max-age=31536000")}
		c.Next()
	}
}
