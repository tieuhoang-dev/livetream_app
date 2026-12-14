package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/models"
	"livesteam_app/internal/services/shipping"
)

func GetShippingSettings(c *gin.Context) {
	uid, ok := currentUserID(c)
	if !ok {
		return
	}
	settings, err := shipping.GetShippingSettings(c.Request.Context(), uid)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"configured": settings != nil, "settings": settings})
}

func SaveShippingSettings(c *gin.Context) {
	uid, ok := currentUserID(c)
	if !ok {
		return
	}
	var input struct {
		Pickup models.DeliveryAddress `json:"pickup_address"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_shipping_settings"})
		return
	}
	settings, err := shipping.SaveShippingSettings(c.Request.Context(), uid, models.ShippingSettings{Pickup: input.Pickup})
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"configured": true, "settings": settings})
}
