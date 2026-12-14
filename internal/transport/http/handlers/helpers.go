package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/internal/apperrors"
	"livesteam_app/internal/platform/media"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/transport/http/middleware"
)

func currentUserID(c *gin.Context) (string, bool) {
	value, exists := c.Get("userID")
	id, ok := value.(uuid.UUID)
	if !exists || !ok || id == uuid.Nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return "", false
	}
	return id.String(), true
}

func writeServiceError(c *gin.Context, err error) {
	status, message := apperrors.Public(err)
	c.JSON(status, gin.H{"error": message})
}

func writeLegacyUserError(c *gin.Context, err error) {
	status, message := apperrors.LegacyUserHTTP(err)
	c.JSON(status, gin.H{"error": message})
}

func validID(c *gin.Context, name string) bool {
	if id, err := uuid.Parse(c.Param(name)); err != nil || id == uuid.Nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid " + name})
		return false
	}
	return true
}

func defaultPagination() common.Pagination {
	return common.DefaultPagination()
}

func bindListQuery(c *gin.Context, query interface{}) bool {
	if err := c.ShouldBindQuery(query); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_query"})
		return false
	}
	return true
}

func bindStrictJSON(c *gin.Context, input interface{}, invalidErr string) bool {
	decoder := json.NewDecoder(io.LimitReader(c.Request.Body, middleware.MaxAPIBodyBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": invalidErr})
		return false
	}
	if err := decoder.Decode(new(interface{})); err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Expected a single JSON object"})
		return false
	}
	return true
}

func uploadImageOrAbort(c *gin.Context, field, category string) (string, bool) {
	url, err := media.UploadImage(c, field, category)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, media.ErrImageTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return "", false
	}
	return url, true
}

func writePage[T any](c *gin.Context, page common.Pagination, items []T, total int64) {
	c.JSON(http.StatusOK, common.PageEnvelope(page, items, total))
}
