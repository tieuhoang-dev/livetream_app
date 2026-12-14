package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/media"
)

const MaxAPIBodyBytes int64 = 64 << 10

// LimitRequestBody bounds JSON and other ordinary API bodies before dispatch.
// Image uploads remain streaming and enforce the same hard limit in UploadImage.
func LimitRequestBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		req := c.Request
		upload := req.Method == http.MethodPost &&
			(c.FullPath() == "/api/products/images" || c.FullPath() == "/api/users/me/avatar")
		limit := MaxAPIBodyBytes
		if upload {
			limit = media.MaxImageRequestBytes
		}
		if req.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request_body_too_large"})
			return
		}
		if req.Body == nil || req.Body == http.NoBody {
			c.Next()
			return
		}
		body := http.MaxBytesReader(c.Writer, req.Body, limit)
		defer body.Close()
		req.Body = body
		if !upload {
			// Read to EOF under the cap, including chunked bodies/trailing bytes.
			data, err := io.ReadAll(body)
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request_body_too_large"})
				} else {
					c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid_request_body"})
				}
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
		}
		c.Next()
	}
}
