package com.example.gatewayservice.config;

import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.web.cors.CorsConfiguration;
import org.springframework.web.cors.reactive.CorsWebFilter;

/**
 * 跨域（CORS）支持。
 *
 * <p>为什么用 {@link CorsWebFilter} 而不是 Spring Cloud Gateway 的 {@code globalcors}：
 * WebFilter 在 HandlerMapping 之前执行，**预检请求会在这里直接返回 200**，不会进入
 * {@code JwtAuthenticationFilter}（GlobalFilter 属于 handler 链）。这正是 I-002 的根因：
 * 以前没有 CORS 时，浏览器发来的 {@code OPTIONS} 被 JWT 过滤器按「缺令牌」拒绝成 401，
 * 预检不过，真正的请求根本发不出去。
 *
 * <p>同源请求（没有 Origin 或 Origin 与站点一致）不受影响；跨源请求按
 * {@code gateway.cors.allowed-origins} 白名单放行。
 *
 * <p>注意：Go 三服务自身也会回写 CORS 头，实际请求可能产生重复头，
 * 因此 application.yml 的 {@code default-filters} 里加了
 * {@code DedupeResponseHeader}（保留网关这一份）。
 */
@Configuration
public class GatewayCorsConfig {

    @Bean
    public CorsWebFilter corsWebFilter(GatewayCorsProperties properties) {
        CorsConfiguration config = new CorsConfiguration();
        // allowedOrigins 里允许写 https://*.example.com 这类通配，因此走 patterns
        if (!properties.getAllowedOrigins().isEmpty()) {
            config.setAllowedOriginPatterns(properties.getAllowedOrigins());
        }
        config.setAllowedMethods(properties.getAllowedMethods());
        config.setAllowedHeaders(properties.getAllowedHeaders());
        config.setExposedHeaders(properties.getExposedHeaders());
        config.setMaxAge(properties.getMaxAge());
        // 认证走 Authorization 头，不依赖 Cookie；保持 false 可以避免 CSRF 面扩大
        config.setAllowCredentials(false);

        // 网关对所有路径使用同一份策略：用 lambda 交给 CorsWebFilter 即可，
        // 不必按 URL 再匹配一遍（也避免 /actuator 之类漏配）。
        return new CorsWebFilter(exchange -> config);
    }
}
