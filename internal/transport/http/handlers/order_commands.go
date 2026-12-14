package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/services/orders"
)

func OrderProduct(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		return
	}
	var input orders.OrderInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	order, err := orders.OrderProduct(c.Request.Context(), userID, input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"message":        "Order placed successfully",
		"order_id":       order.ID,
		"items_subtotal": order.ItemsSubtotal,
		"shipping_fee":   order.ShippingFee,
		"total_amount":   order.TotalAmount,
		"status":         order.Status,
	})
}

func PayOrder(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "order_id") {
		return
	}
	var input struct {
		PaymentMethod string `json:"payment_method" binding:"required,max=50"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := orders.PayOrder(userID, c.Param("order_id"), input.PaymentMethod); err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"order_id": c.Param("order_id"), "status": "paid"})
}

func CancelOrder(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "order_id") {
		return
	}
	if err := orders.CancelOrder(userID, c.Param("order_id")); err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"order_id": c.Param("order_id"), "status": "cancelled"})
}

func RefundOrder(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "order_id") {
		return
	}
	var input struct {
		Reason string `json:"refund_reason" binding:"required,max=255"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := orders.RefundOrder(userID, c.Param("order_id"), input.Reason); err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"order_id": c.Param("order_id"), "status": "refunded"})
}
