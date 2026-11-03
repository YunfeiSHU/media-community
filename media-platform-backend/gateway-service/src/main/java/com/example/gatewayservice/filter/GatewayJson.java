package com.example.gatewayservice.filter;

import java.nio.charset.StandardCharsets;

import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.server.reactive.ServerHttpResponse;

import com.example.platform.contract.ApiResponse;
import com.example.platform.contract.ErrorCoded;
import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.ObjectMapper;

import reactor.core.publisher.Mono;

/**
 * 网关自身的错误响应：统一信封由 {@link ApiResponse} 序列化产生，不再手拼 JSON。
 *
 * <p>网关是 WebFlux 应用，拿不到 servlet 侧的 {@code GlobalExceptionHandler}，
 * 所以拒绝请求时（鉴权失败 / 限流）必须自己写响应体。这些响应与下游服务
 * 走同一个 {@code ApiResponse} 与 {@code ErrorCode}，前端只需一套解析逻辑。
 */
final class GatewayJson {

    private static final ObjectMapper MAPPER = new ObjectMapper();

    private GatewayJson() {
    }

    static Mono<Void> write(ServerHttpResponse response, HttpStatus status, ErrorCoded errorCode, String message) {
        response.setStatusCode(status);
        response.getHeaders().set(HttpHeaders.CONTENT_TYPE, "application/json;charset=UTF-8");
        byte[] bytes = serialize(errorCode, message);
        return response.writeWith(Mono.just(response.bufferFactory().wrap(bytes)));
    }

    private static byte[] serialize(ErrorCoded errorCode, String message) {
        // ApiResponse 只含 int / String / null，序列化不可能失败；真失败说明契约类被改坏了，直接暴露
        try {
            return MAPPER.writeValueAsString(new ApiResponse<>(errorCode.code(), message, null))
                    .getBytes(StandardCharsets.UTF_8);
        } catch (JsonProcessingException ex) {
            throw new IllegalStateException("网关错误响应序列化失败: " + errorCode, ex);
        }
    }
}
