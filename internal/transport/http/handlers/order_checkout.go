package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/services/orders"
)

func QuoteOrder(c *gin.Context) {
	uid, ok := currentUserID(c)
	if !ok {
		return
	}
	var input orders.OrderInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_checkout_request"})
		return
	}
	quote, err := orders.QuoteOrder(c.Request.Context(), uid, input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, quote)
}
