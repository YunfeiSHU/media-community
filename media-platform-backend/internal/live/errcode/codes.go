// Package errcode 定义 live 域错误码（7xxxx 段）。
//
// 通用码（40001 / 40101 / 40301 / 40909 / 42901 / 5000x）在 pkg/errs，
// 这里只放本域独有的码；编号段见《Go微服务-公共约定.md》§4。
package errcode

import (
	"net/http"

	"github.com/example/media-platform/pkg/errs"
)

var (
	// RoomNotFound 直播间不存在。
	RoomNotFound = errs.ErrorCode{Code: 70005, Message: "直播间不存在", HTTPStatus: http.StatusNotFound}
	// NotLiving 直播间不在直播中（关播/播放/心跳都会用到）。
	NotLiving = errs.ErrorCode{Code: 70001, Message: "直播间不在直播中", HTTPStatus: http.StatusConflict}
	// StreamKeyInvalid 推流密钥无效或会话不匹配（SRS 回调校验失败）。
	StreamKeyInvalid = errs.ErrorCode{Code: 70002, Message: "推流密钥无效或会话已过期", HTTPStatus: http.StatusConflict}
	// RoomLimitExceeded 直播间数量超出限制。
	RoomLimitExceeded = errs.ErrorCode{Code: 70003, Message: "直播间数量超出限制", HTTPStatus: http.StatusConflict}
	// AlreadyLiving 该主播已有正在直播的房间。
	AlreadyLiving = errs.ErrorCode{Code: 70004, Message: "已有正在直播的直播间", HTTPStatus: http.StatusConflict}
	// MediaServerDown 媒体服务（SRS）不可用。
	MediaServerDown = errs.ErrorCode{Code: 70006, Message: "媒体服务不可用", HTTPStatus: http.StatusServiceUnavailable}
)
