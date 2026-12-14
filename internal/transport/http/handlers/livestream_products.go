package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/services/livestreams"
)

func AddProductToLivestream(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "livestream_id") {
		return
	}
	var input struct {
		ProductID     string   `json:"product_id" binding:"required,uuid"`
		DiscountPrice *float64 `json:"discount_price" binding:"required,gte=0"`
		StockQuantity int      `json:"stock_quantity" binding:"required,gt=0"`
		IsPinned      bool     `json:"is_pinned"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := livestreams.AddProductToLivestream(userID, c.Param("livestream_id"), input.ProductID, *input.DiscountPrice, input.StockQuantity, input.IsPinned); err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"message": "Product added to livestream"})
}

func RemoveProductFromLivestream(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "livestream_id") || !validID(c, "product_id") {
		return
	}
	if err := livestreams.RemoveProductFromLivestream(userID, c.Param("livestream_id"), c.Param("product_id")); err != nil {
		writeServiceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
