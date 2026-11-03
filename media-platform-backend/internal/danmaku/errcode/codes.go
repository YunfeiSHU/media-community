// Package errcode 定义 danmaku 域错误码（404xx 与 8xxxx 段）。
//
// 通用码（40001 / 40101 / 40301 / 40909 / 42901 / 5000x）在 pkg/errs，
// 这里只放本域独有的码；编号段见《Go微服务-公共约定.md》§4。
package errcode

import (
	"net/http"

	"github.com/example/media-platform/pkg/errs"
)

var (
	// DanmakuNotFound 撤回时目标弹幕不存在。
	//
	// 用 40440（danmaku 段 40440-40449）而不是 40401：40401 已被 video 域占用
	// （视频不存在），同一数字在不同域语义不同正是本次改造要消除的问题。
	DanmakuNotFound = errs.ErrorCode{Code: 40440, Message: "弹幕不存在", HTTPStatus: http.StatusNotFound}
	// ContentRejected 命中敏感词 REJECT 策略。不入库、不广播。
	ContentRejected = errs.ErrorCode{Code: 80001, Message: "弹幕包含违规内容", HTTPStatus: http.StatusBadRequest}
	// RateLimited 触发用户级 / 房间级限流，data 中带 retryAfterMs。
	RateLimited = errs.ErrorCode{Code: 80002, Message: "发送过于频繁", HTTPStatus: http.StatusTooManyRequests}
	// RoomNotLiving 向未开播 / 已结束的直播间发送弹幕。
	RoomNotLiving = errs.ErrorCode{Code: 80003, Message: "直播间当前未开播", HTTPStatus: http.StatusConflict}
	// RecallWindowExpired 超过撤回时间窗。
	//
	// 注意：对外 code 沿用 40001（见《接口文档》§3.3），但 HTTP 状态是 409
	// ——前端按 code 分支，运维按 HTTP 状态排查，两者都符合既有契约。
	RecallWindowExpired = errs.ErrorCode{Code: 40001, Message: "超过可撤回时间窗", HTTPStatus: http.StatusConflict}
)
