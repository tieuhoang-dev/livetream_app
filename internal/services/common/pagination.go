package common

import "strings"

type Pagination struct {
	Page     int `json:"page" form:"page" binding:"gte=1,lte=1000000"`
	PageSize int `json:"page_size" form:"page_size" binding:"gte=1,lte=100"`
}

func DefaultPagination() Pagination {
	return Pagination{Page: 1, PageSize: 20}
}

func (p Pagination) Valid() bool {
	return p.Page >= 1 && p.Page <= 1000000 && p.PageSize >= 1 && p.PageSize <= 100
}

func (p Pagination) Offset() int {
	return (p.Page - 1) * p.PageSize
}

func PageEnvelope[T any](p Pagination, items []T, total int64) map[string]any {
	return map[string]any{
		"data":      items,
		"total":     total,
		"page":      p.Page,
		"page_size": p.PageSize,
	}
}

func ContainsPattern(term string) string {
	escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(term)
	return "%" + escaped + "%"
}
