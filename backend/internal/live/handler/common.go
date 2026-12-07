// Package handler 是 HTTP 出入口：只做参数绑定、取身份、调 service、渲染响应。
package handler

import (
	"strconv"
	"strings"

	"github.com/example/media-platform/internal/live/dto"
	"github.com/example/media-platform/pkg/errs"
	"github.com/example/media-platform/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// parseRoomListQuery 解析直播间列表查询参数。
func parseRoomListQuery(c *gin.Context) (dto.ListQuery, error) {
	q := dto.ListQuery{
		Keyword: strings.TrimSpace(c.Query("keyword")),
		OwnerID: strings.TrimSpace(c.Query("ownerId")),
		Status:  strings.TrimSpace(c.Query("status")),
	}

	page, err := httpx.QueryInt(c, "page", 1)
	if err != nil {
		return q, err
	}
	pageSize, err := httpx.QueryInt(c, "pageSize", 20)
	if err != nil {
		return q, err
	}
	q.Page, q.PageSize = page, pageSize

	if raw := c.Query("categoryId"); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return q, errs.CodeInvalidParam.New("categoryId 必须是正整数")
		}
		q.CategoryID = &id
	}

	livingOnly, err := httpx.QueryBool(c, "livingOnly", false)
	if err != nil {
		return q, err
	}
	q.LivingOnly = livingOnly

	mine, err := httpx.QueryBool(c, "mine", false)
	if err != nil {
		return q, err
	}
	q.Mine = mine

	return q, nil
}

// parsePaging 解析通用分页参数。
func parsePaging(c *gin.Context) (int, int, error) {
	page, err := httpx.QueryInt(c, "page", 1)
	if err != nil {
		return 0, 0, err
	}
	pageSize, err := httpx.QueryInt(c, "pageSize", 20)
	if err != nil {
		return 0, 0, err
	}
	return page, pageSize, nil
}
