package com.example.platform.web;

/**
 * {@code X-Request-Id} 透传约定：网关生成（或沿用客户端值），服务写入 MDC 与响应头。
 */
public final class RequestIdConstants {

    public static final String HEADER_NAME = "X-Request-Id";
    public static final String MDC_KEY = "requestId";

    private RequestIdConstants() {
    }
}
