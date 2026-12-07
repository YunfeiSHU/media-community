package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/example/media-platform/pkg/errs"
	"github.com/gin-gonic/gin"
)

// BindJSON 绑定 JSON 请求体，并把绑定错误翻译成 40001 + 字段级提示。
func BindJSON(c *gin.Context, target any) error {
	if err := c.ShouldBindJSON(target); err != nil {
		return errs.CodeInvalidParam.New(DescribeBindError(err))
	}
	return nil
}

// BindJSONOptional 用于「请求体可以完全没有」的接口（如心跳、强制关闭）。
func BindJSONOptional(c *gin.Context, target any) error {
	if c.Request.Body == nil || c.Request.ContentLength == 0 {
		return nil
	}
	if err := c.ShouldBindJSON(target); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errs.CodeInvalidParam.New(DescribeBindError(err))
	}
	return nil
}

// DescribeBindError 把 Gin/JSON 绑定错误翻译成可读的中文提示。
func DescribeBindError(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		if typeErr.Field != "" {
			return fmt.Sprintf("字段 %s 类型不正确", typeErr.Field)
		}
		return "请求体字段类型不正确"
	}
	if errors.Is(err, io.EOF) {
		return "请求体不能为空"
	}
	return "请求体格式不正确"
}

// PathUint 解析路径中的正整数参数（如 id）。
func PathUint(c *gin.Context, name string) (uint64, error) {
	raw := strings.TrimSpace(c.Param(name))
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value == 0 {
		return 0, errs.CodeInvalidParam.Newf("路径参数 %s 必须是正整数", name)
	}
	return value, nil
}

// PathParam 解析路径中的非空字符串参数。
func PathParam(c *gin.Context, name string) (string, error) {
	value := strings.TrimSpace(c.Param(name))
	if value == "" {
		return "", errs.CodeInvalidParam.Newf("路径参数 %s 不能为空", name)
	}
	return value, nil
}

// QueryInt 解析整数查询参数，未传时返回 fallback。
func QueryInt(c *gin.Context, name string, fallback int) (int, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errs.CodeInvalidParam.Newf("%s 必须是整数", name)
	}
	return value, nil
}

// QueryBool 解析布尔查询参数，未传时返回 fallback。
func QueryBool(c *gin.Context, name string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, errs.CodeInvalidParam.Newf("%s 必须是布尔值", name)
	}
	return value, nil
}
