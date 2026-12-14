package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/services/livestreams"
)

func ListLivestreams(c *gin.Context) {
	query := livestreams.LivestreamQuery{Pagination: defaultPagination(), Status: "start", Sort: "newest"}
	if !bindListQuery(c, &query) {
		return
	}
	items, total, err := livestreams.ListLivestreams(c.Request.Context(), query)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, query.Pagination, items, total)
}

func GetLivestream(c *gin.Context) {
	if !validID(c, "livestream_id") {
		return
	}
	live, err := livestreams.GetLivestream(c.Request.Context(), c.Param("livestream_id"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, live)
}

func ListLivestreamProducts(c *gin.Context) {
	page := defaultPagination()
	if !validID(c, "livestream_id") || !bindListQuery(c, &page) {
		return
	}
	items, total, err := livestreams.ListLivestreamProducts(c.Request.Context(), c.Param("livestream_id"), page)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	writePage(c, page, items, total)
}
