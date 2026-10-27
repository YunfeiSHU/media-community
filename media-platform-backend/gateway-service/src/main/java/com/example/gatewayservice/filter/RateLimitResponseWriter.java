package com.example.gatewayservice.filter;

import java.nio.charset.StandardCharsets;

import org.springframework.core.io.buffer.DataBuffer;
import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.server.reactive.ServerHttpResponse;
import org.springframework.web.server.ServerWebExchange;

import reactor.core.publisher.Mono;

/**
 * 限流拒绝时的统一响应。
 *
 * <p>与 {@link JwtAuthenticationFilter} 的 401 保持一致：响应体是统一信封，
 * {@code code=42900}（429xx 段表示限流），前端不必再靠 HTTP 状态猜原因。
 * 同时给出 {@code Retry-After}，让客户端知道多久后可以重试。
 */
final class RateLimitResponseWriter {

    /** 与 docs/契约约定.md 的 429xx 段对齐。 */
    static final int RATE_LIMITED_CODE = 42900;

    /** 令牌桶按秒补充，1 秒后必然至少有一个令牌，因此固定 1 秒即可。 */
    static final int RETRY_AFTER_SECONDS = 1;

    private RateLimitResponseWriter() {
    }

    static Mono<Void> write(ServerWebExchange exchange) {
        ServerHttpResponse response = exchange.getResponse();
        response.setStatusCode(HttpStatus.TOO_MANY_REQUESTS);
        response.getHeaders().setContentType(MediaType.APPLICATION_JSON);
        response.getHeaders().set(HttpHeaders.RETRY_AFTER, String.valueOf(RETRY_AFTER_SECONDS));
        byte[] bytes = ("{\"code\":" + RATE_LIMITED_CODE
                + ",\"message\":\"请求过于频繁，请稍后重试\",\"data\":null}")
                .getBytes(StandardCharsets.UTF_8);
        DataBuffer buffer = response.bufferFactory().wrap(bytes);
        return response.writeWith(Mono.just(buffer));
    }
}
