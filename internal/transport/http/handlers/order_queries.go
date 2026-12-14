package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/orders"
)

func ListOrders(c *gin.Context) {
	userID, ok := currentUserID(c)
	query := orders.OrderQuery{Pagination: defaultPagination()}
	if !ok || !bindListQuery(c, &query) {
		return
	}
	items, total, err := orders.ListOrders(userID, query)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, query.Pagination, items, total)
}

func GetOrder(c *gin.Context) {
	writeOrderDetail(c, orders.GetOrder)
}

func ListSellerOrders(c *gin.Context) {
	userID, ok := currentUserID(c)
	query := orders.OrderQuery{Pagination: defaultPagination()}
	if !ok || !bindListQuery(c, &query) {
		return
	}
	items, total, err := orders.ListSellerOrders(userID, query)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, query.Pagination, items, total)
}

func GetSellerOrder(c *gin.Context) {
	writeOrderDetail(c, orders.GetSellerOrder)
}

func ListOfflineSales(c *gin.Context) {
	userID, ok := currentUserID(c)
	query := struct {
		common.Pagination
		Status string `form:"status" binding:"omitempty,oneof=pending paid cancelled refunded"`
	}{Pagination: defaultPagination()}
	if !ok || !bindListQuery(c, &query) {
		return
	}
	items, total, err := orders.ListOfflineSales(userID, query.Pagination, query.Status)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, query.Pagination, items, total)
}

func GetOfflineSale(c *gin.Context) {
	writeOrderDetail(c, orders.GetOfflineSale)
}

func writeOrderDetail(c *gin.Context, get func(string, string) (*orders.OrderDetail, error)) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "order_id") {
		return
	}
	order, err := get(userID, c.Param("order_id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, order)
}
