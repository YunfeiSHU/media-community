// Package handler 是 HTTP / WebSocket 出入口：只做参数绑定、取身份、调 service、渲染响应。
package handler

import (
	"github.com/example/media-platform/internal/danmaku/dto"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// parseRoomHistoryQuery 解析直播历史查询参数。
func parseRoomHistoryQuery(c *gin.Context) (dto.RoomHistoryQuery, error) {
	query := dto.RoomHistoryQuery{Source: c.Query("source")}

	page, err := httpx.QueryInt(c, "page", 1)
	if err != nil {
		return query, err
	}
	pageSize, err := httpx.QueryInt(c, "pageSize", 50)
	if err != nil {
		return query, err
	}
	query.Page, query.PageSize = page, pageSize
	return query, nil
}

// parseVideoHistoryQuery 解析点播历史查询参数。
func parseVideoHistoryQuery(c *gin.Context) (dto.VideoHistoryQuery, error) {
	fromMs, err := httpx.QueryInt(c, "fromMs", 0)
	if err != nil {
		return dto.VideoHistoryQuery{}, err
	}
	toMs, err := httpx.QueryInt(c, "toMs", 0)
	if err != nil {
		return dto.VideoHistoryQuery{}, err
	}
	limit, err := httpx.QueryInt(c, "limit", 2000)
	if err != nil {
		return dto.VideoHistoryQuery{}, err
	}
	return dto.VideoHistoryQuery{FromMs: fromMs, ToMs: toMs, Limit: limit}, nil
}
