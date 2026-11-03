package com.example.gatewayservice.filter;

import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpStatus;
import org.springframework.web.server.ServerWebExchange;

import com.example.platform.contract.ErrorCode;

import reactor.core.publisher.Mono;

/**
 * 限流拒绝时的统一响应。
 *
 * <p>与 {@link JwtAuthenticationFilter} 的 401 保持一致：响应体是统一信封，
 * {@code code=42900}（{@link ErrorCode#GATEWAY_RATE_LIMITED}），前端不必再靠 HTTP 状态猜原因。
 * 同时给出 {@code Retry-After}，让客户端知道多久后可以重试。
 */
final class RateLimitResponseWriter {

    /** 令牌桶按秒补充，1 秒后必然至少有一个令牌，因此固定 1 秒即可。 */
    static final int RETRY_AFTER_SECONDS = 1;

    private RateLimitResponseWriter() {
    }

    static Mono<Void> write(ServerWebExchange exchange) {
        exchange.getResponse().getHeaders().set(HttpHeaders.RETRY_AFTER, String.valueOf(RETRY_AFTER_SECONDS));
        return GatewayJson.write(exchange.getResponse(), HttpStatus.TOO_MANY_REQUESTS,
                ErrorCode.GATEWAY_RATE_LIMITED, "请求过于频繁，请稍后重试");
    }
}
