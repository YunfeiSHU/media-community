// Package errcode 定义 video 域错误码（404xx 与 6xxxx 段）。
//
// 通用码（40001 / 40101 / 40301 / 40909 / 42901 / 5000x）在 pkg/errs，
// 这里只放本域独有的码；编号段见《Go微服务-公共约定.md》§4。
package errcode

import (
	"net/http"

	"github.com/example/media-platform/pkg/errs"
)

var (
	// NotFound 视频不存在。
	NotFound = errs.ErrorCode{Code: 40401, Message: "视频不存在", HTTPStatus: http.StatusNotFound}
	// CategoryNotFound 分类不存在。
	CategoryNotFound = errs.ErrorCode{Code: 40402, Message: "分类不存在", HTTPStatus: http.StatusNotFound}
	// TaskNotFound 转码任务不存在。
	TaskNotFound = errs.ErrorCode{Code: 40403, Message: "转码任务不存在", HTTPStatus: http.StatusNotFound}
	// UploadNotFound 上传会话不存在或已失效。
	UploadNotFound = errs.ErrorCode{Code: 40404, Message: "上传会话不存在或已失效", HTTPStatus: http.StatusNotFound}

	// UnsupportedFileType 文件类型不支持。
	UnsupportedFileType = errs.ErrorCode{Code: 60001, Message: "文件类型不支持", HTTPStatus: http.StatusBadRequest}
	// FileTooLarge 文件超出大小限制。
	FileTooLarge = errs.ErrorCode{Code: 60002, Message: "文件超出大小限制", HTTPStatus: http.StatusRequestEntityTooLarge}
	// VideoStatusConflict 视频状态不允许该操作。
	VideoStatusConflict = errs.ErrorCode{Code: 60003, Message: "视频状态不允许该操作", HTTPStatus: http.StatusConflict}
	// TranscodeSubmitFail 转码任务提交失败。
	TranscodeSubmitFail = errs.ErrorCode{Code: 60004, Message: "转码任务提交失败", HTTPStatus: http.StatusServiceUnavailable}
	// UploadPartInvalid 上传分片不合法。
	UploadPartInvalid = errs.ErrorCode{Code: 60005, Message: "上传分片不合法", HTTPStatus: http.StatusBadRequest}
	// UploadIncomplete 分片尚未全部上传。
	UploadIncomplete = errs.ErrorCode{Code: 60006, Message: "分片尚未全部上传", HTTPStatus: http.StatusConflict}
)
