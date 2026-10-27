package com.example.gatewayservice.config;

import java.util.ArrayList;
import java.util.List;

import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * 网关跨域配置，对应 application.yml 中的 {@code gateway.cors.*}。
 *
 * <p>默认只放行本机 Vite 的 5173（开发时把 {@code VITE_API_BASE} 指向
 * {@code http://localhost:8000} 也能用）；生产同源部署不需要配置，
 * 跨源部署时把 {@code GATEWAY_CORS_ALLOWED_ORIGINS} 设成实际站点源即可。
 */
@ConfigurationProperties(prefix = "gateway.cors")
public class GatewayCorsProperties {

    /**
     * 允许的源，支持通配（{@code https://*.example.com}）。
     * 这里用「源」而不是 {@code *}：Bearer 令牌仍需要浏览器显式携带，
     * 但白名单能避免任意站点读写公开接口。
     */
    private List<String> allowedOrigins = new ArrayList<>();

    private List<String> allowedMethods = List.of(
            "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS");

    /** 允许的请求头：用 {@code *} 覆盖 Authorization / Content-Type / X-Request-Id / Range。 */
    private List<String> allowedHeaders = List.of("*");

    /** 允许前端读取的响应头（如链路 ID、限流重试时间）。 */
    private List<String> exposedHeaders = List.of("X-Request-Id", "Retry-After");

    /** 预检结果缓存时间（秒）。 */
    private long maxAge = 3600;

    public List<String> getAllowedOrigins() {
        return allowedOrigins;
    }

    public void setAllowedOrigins(List<String> allowedOrigins) {
        this.allowedOrigins = allowedOrigins;
    }

    public List<String> getAllowedMethods() {
        return allowedMethods;
    }

    public void setAllowedMethods(List<String> allowedMethods) {
        this.allowedMethods = allowedMethods;
    }

    public List<String> getAllowedHeaders() {
        return allowedHeaders;
    }

    public void setAllowedHeaders(List<String> allowedHeaders) {
        this.allowedHeaders = allowedHeaders;
    }

    public List<String> getExposedHeaders() {
        return exposedHeaders;
    }

    public void setExposedHeaders(List<String> exposedHeaders) {
        this.exposedHeaders = exposedHeaders;
    }

    public long getMaxAge() {
        return maxAge;
    }

    public void setMaxAge(long maxAge) {
        this.maxAge = maxAge;
    }
}
