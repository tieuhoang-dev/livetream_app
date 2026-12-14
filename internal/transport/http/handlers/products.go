package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/models"
	"livesteam_app/internal/services/products"
)

// Do not serialize the associated User or its credential fields.
func productJSON(product models.Product) gin.H {
	return gin.H{
		"id": product.ID, "seller_id": product.SellerID, "name": product.Name,
		"price": product.Price, "image_url": product.ImageURL,
		"stock_quantity": product.StockQuantity, "description": product.Description,
		"created_at": product.CreatedAt,
		"parcel":     product.Parcel,
	}
}

func CreateProduct(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		return
	}
	var input products.CreateProductInput
	if !bindStrictJSON(c, &input, "Invalid product request") {
		return
	}
	product, err := products.CreateProduct(userID, input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, productJSON(*product))
}

func ListProducts(c *gin.Context) {
	query := products.ProductQuery{Pagination: defaultPagination()}
	if !bindListQuery(c, &query) {
		return
	}
	rows, total, err := products.ListProducts(query)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	items := make([]gin.H, 0, len(rows))
	for _, product := range rows {
		items = append(items, productJSON(product))
	}
	writePage(c, query.Pagination, items, total)
}

func GetProduct(c *gin.Context) {
	if !validID(c, "product_id") {
		return
	}
	product, err := products.GetProduct(c.Param("product_id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, productJSON(*product))
}

func UpdateProduct(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "product_id") {
		return
	}
	var input products.UpdateProductInput
	if !bindStrictJSON(c, &input, "Invalid product request") {
		return
	}
	product, err := products.UpdateProduct(userID, c.Param("product_id"), input)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, productJSON(*product))
}

func AdjustProductStock(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "product_id") {
		return
	}
	var input struct {
		QuantityDelta int `json:"quantity_delta"`
	}
	if !bindStrictJSON(c, &input, "Invalid product request") {
		return
	}
	product, err := products.AdjustProductStock(userID, c.Param("product_id"), input.QuantityDelta)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, productJSON(*product))
}

func DeleteProduct(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok || !validID(c, "product_id") {
		return
	}
	if err := products.DeleteProduct(userID, c.Param("product_id")); err != nil {
		writeServiceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func UploadProductImage(c *gin.Context) {
	if _, ok := currentUserID(c); !ok {
		return
	}
	url, ok := uploadImageOrAbort(c, "file", "products")
	if !ok {
		return
	}
	c.JSON(http.StatusCreated, gin.H{"url": url})
}
