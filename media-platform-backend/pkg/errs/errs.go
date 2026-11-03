// Package errs 定义跨服务通用的业务错误码与业务错误类型。
//
// 只放「所有 Go 服务共用」的码与机制；各域独有的码放在
// internal/<service>/errcode 下，必须落在自己的编号段内（越段视为契约破坏）。
// 编号规范见《Go微服务-公共约定.md》§4，与 Java 侧 platform-contract 的 ErrorCode 对齐：
// 40001 参数、40101 未认证、40301 无权限、409xx 冲突、429xx 限流、5xxxx 内部/依赖。
package errs

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrorCode 描述一个业务错误：对外错误码、默认提示、对应 HTTP 状态码。
type ErrorCode struct {
	Code       int
	Message    string
	HTTPStatus int
}

// 通用错误码：所有服务共享，不得在域内重新定义。
var (
	CodeSuccess         = ErrorCode{Code: 0, Message: "success", HTTPStatus: http.StatusOK}
	CodeInvalidParam    = ErrorCode{Code: 40001, Message: "请求参数不合法", HTTPStatus: http.StatusBadRequest}
	CodeUnauthorized    = ErrorCode{Code: 40101, Message: "未登录或登录已过期", HTTPStatus: http.StatusUnauthorized}
	CodeForbidden       = ErrorCode{Code: 40301, Message: "没有操作权限", HTTPStatus: http.StatusForbidden}
	CodeConflict        = ErrorCode{Code: 40909, Message: "数据已存在或状态已变更，请刷新后重试", HTTPStatus: http.StatusConflict}
	CodeTooManyRequests = ErrorCode{Code: 42901, Message: "请求过于频繁", HTTPStatus: http.StatusTooManyRequests}
	CodeInternal        = ErrorCode{Code: 50000, Message: "内部错误", HTTPStatus: http.StatusInternalServerError}
	CodeDependencyDown  = ErrorCode{Code: 50001, Message: "下游依赖不可用", HTTPStatus: http.StatusServiceUnavailable}
)

// BizError 是可对外暴露的业务错误。
// Detail 用于承载「更具体的说明」，为空时回退到 ErrorCode.Message；
// Data 用于少数需要额外字段的失败响应（如限流带 retryAfterMs）。
type BizError struct {
	Code   ErrorCode
	Detail string
	Data   any
}

// Error 实现 error 接口。
func (e *BizError) Error() string {
	if e.Detail == "" {
		return e.Code.Message
	}
	return fmt.Sprintf("%s: %s", e.Code.Message, e.Detail)
}

// Message 返回对外可见的 message：优先具体说明，其次默认提示。
func (e *BizError) Message() string {
	if e.Detail != "" {
		return e.Detail
	}
	return e.Code.Message
}

// New 用具体说明构造业务错误。
func (c ErrorCode) New(detail string) *BizError {
	return &BizError{Code: c, Detail: detail}
}

// Newf 用格式化说明构造业务错误。
func (c ErrorCode) Newf(format string, args ...any) *BizError {
	return &BizError{Code: c, Detail: fmt.Sprintf(format, args...)}
}

// Plain 构造不带具体说明的业务错误。
func (c ErrorCode) Plain() *BizError {
	return &BizError{Code: c}
}

// WithData 构造带附加数据的业务错误（如限流的 retryAfterMs）。
func (c ErrorCode) WithData(detail string, data any) *BizError {
	return &BizError{Code: c, Detail: detail, Data: data}
}

// ExtraData 返回失败响应需要携带的附加数据（无则为 nil）。
func (e *BizError) ExtraData() any { return e.Data }

// AsBizError 尝试把任意 error 归一化成 *BizError。
func AsBizError(err error) (*BizError, bool) {
	var be *BizError
	if errors.As(err, &be) {
		return be, true
	}
	return nil, false
}

// Is 判断 err 是否属于指定错误码（用于上层分支处理）。
//
// 比较整个 ErrorCode 而不是只比 Code：有的码刻意复用对外 code（例如「撤回超窗」
// 沿用 40001 但 HTTP 是 409），只比 Code 会把两者混为一谈。
func Is(err error, code ErrorCode) bool {
	be, ok := AsBizError(err)
	return ok && be.Code == code
}
