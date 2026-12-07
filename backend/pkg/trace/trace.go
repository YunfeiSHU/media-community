// Package trace 在 context.Context 中传递链路追踪 ID 与 W3C traceparent。
//
// 独立成包是为了让它成为「叶子依赖」：
// middleware 写入、service 读取，两端都只依赖本包，避免 service 反向依赖 middleware。
package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

type (
	contextKey     struct{}
	traceparentKey struct{}
)

// With 把追踪 ID 写入 context。
func With(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, id)
}

// From 从 context 读取追踪 ID，不存在时返回空串。
func From(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(contextKey{}).(string); ok {
		return id
	}
	return ""
}

// WithTraceparent 把 W3C traceparent 写入 context。
func WithTraceparent(ctx context.Context, tp string) context.Context {
	if tp == "" {
		return ctx
	}
	return context.WithValue(ctx, traceparentKey{}, tp)
}

// TraceparentFrom 从 context 读取 W3C traceparent。
func TraceparentFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if tp, ok := ctx.Value(traceparentKey{}).(string); ok {
		return tp
	}
	return ""
}

// ParseOrNewTraceparent 解析合法的 W3C traceparent（00-<32hex>-<16hex>-<2hex>），
// 非法或缺失时基于随机/已有 ID 生成标准 traceparent 与 traceID。
func ParseOrNewTraceparent(incoming string) (traceparent, traceID string) {
	parts := strings.Split(strings.TrimSpace(incoming), "-")
	if len(parts) == 4 && len(parts[1]) == 32 && len(parts[2]) == 16 && isHex(parts[1]) && isHex(parts[2]) {
		span := randomHex(8)
		return fmt.Sprintf("00-%s-%s-%s", strings.ToLower(parts[1]), span, parts[3]), strings.ToLower(parts[1])
	}
	tid := randomHex(16)
	sid := randomHex(8)
	return fmt.Sprintf("00-%s-%s-01", tid, sid), tid
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("a", nBytes*2)
	}
	return hex.EncodeToString(buf)
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
