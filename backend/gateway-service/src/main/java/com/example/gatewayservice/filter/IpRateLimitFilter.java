package com.example.gatewayservice.filter;

import java.net.InetSocketAddress;
import java.util.List;

import org.springframework.cloud.gateway.filter.GatewayFilterChain;
import org.springframework.cloud.gateway.filter.GlobalFilter;
import org.springframework.core.Ordered;
import org.springframework.data.redis.core.ReactiveStringRedisTemplate;
import org.springframework.http.server.reactive.ServerHttpRequest;
import org.springframework.stereotype.Component;
import org.springframework.util.StringUtils;
import org.springframework.web.server.ServerWebExchange;

import com.example.gatewayservice.config.GatewayRateLimitProperties;

import reactor.core.publisher.Mono;

/**
 * 客户端 IP 限流过滤器（基于共享 {@link RedisTokenBucketLimiter}）。
 * <p>
 * 安全策略：仅当连接来自受信任代理（如本机 Nginx {@code 127.0.0.1}）时才读取转发头，
 * 避免公网直连客户端通过伪造 {@code X-Forwarded-For} 绕过限流。
 */
@Component
public class IpRateLimitFilter implements GlobalFilter, Ordered {

    private final RedisTokenBucketLimiter limiter;
    private final GatewayRateLimitProperties rateLimitProperties;

    public IpRateLimitFilter(ReactiveStringRedisTemplate redisTemplate,
                             GatewayRateLimitProperties rateLimitProperties) {
        this.limiter = new RedisTokenBucketLimiter(redisTemplate);
        this.rateLimitProperties = rateLimitProperties;
    }

    @Override
    public Mono<Void> filter(ServerWebExchange exchange, GatewayFilterChain chain) {
        GatewayRateLimitProperties.IpLimit ipLimit = rateLimitProperties.getIpLimit();
        String clientIp = getClientIp(exchange.getRequest(), ipLimit);
        String key = ipLimit.getKeyPrefix() + ":" + clientIp;

        return limiter.allow(key, ipLimit.getReplenishRate(), ipLimit.getBurstCapacity())
                .flatMap(allowed -> allowed ? chain.filter(exchange) : RateLimitResponseWriter.write(exchange));
    }

    private String getClientIp(ServerHttpRequest request, GatewayRateLimitProperties.IpLimit ipLimit) {
        InetSocketAddress remoteAddr = request.getRemoteAddress();
        String remoteHost = (remoteAddr != null && remoteAddr.getAddress() != null)
                ? remoteAddr.getAddress().getHostAddress()
                : null;

        boolean trustedProxy = ipLimit.isTrustAllProxies()
                || remoteHost == null
                || isTrustedProxy(remoteHost, ipLimit.getTrustedProxies());

        if (trustedProxy) {
            // 优先采信受控反代覆写的 X-Real-IP；其次取 X-Forwarded-For 首段
            String xRealIp = request.getHeaders().getFirst("X-Real-IP");
            if (StringUtils.hasText(xRealIp)) {
                return xRealIp.trim();
            }
            String xForwardedFor = request.getHeaders().getFirst("X-Forwarded-For");
            if (StringUtils.hasText(xForwardedFor)) {
                return xForwardedFor.split(",")[0].trim();
            }
        }

        return StringUtils.hasText(remoteHost) ? remoteHost : "unknown";
    }

    private static boolean isTrustedProxy(String remoteHost, List<String> trustedProxies) {
        if (trustedProxies == null || trustedProxies.isEmpty()) {
            return false;
        }
        for (String trusted : trustedProxies) {
            if (remoteHost.equals(trusted != null ? trusted.trim() : null)) {
                return true;
            }
        }
        return false;
    }

    @Override
    public int getOrder() {
        // 在全局限流之后，认证之前执行
        return Ordered.HIGHEST_PRECEDENCE + 2;
    }
}
