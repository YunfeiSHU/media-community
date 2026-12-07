package com.example.gatewayservice.filter;

import org.springframework.cloud.gateway.filter.GatewayFilterChain;
import org.springframework.cloud.gateway.filter.GlobalFilter;
import org.springframework.cloud.gateway.route.Route;
import org.springframework.cloud.gateway.support.ServerWebExchangeUtils;
import org.springframework.core.Ordered;
import org.springframework.data.redis.core.ReactiveStringRedisTemplate;
import org.springframework.stereotype.Component;
import org.springframework.web.server.ServerWebExchange;

import com.example.gatewayservice.config.GatewayRateLimitProperties;

import reactor.core.publisher.Mono;

/**
 * 全局 / 分路由限流过滤器（基于共享 {@link RedisTokenBucketLimiter}）。
 */
@Component
public class GlobalRateLimitFilter implements GlobalFilter, Ordered {

    private final RedisTokenBucketLimiter limiter;
    private final GatewayRateLimitProperties rateLimitProperties;

    public GlobalRateLimitFilter(ReactiveStringRedisTemplate redisTemplate,
                                 GatewayRateLimitProperties rateLimitProperties) {
        this.limiter = new RedisTokenBucketLimiter(redisTemplate);
        this.rateLimitProperties = rateLimitProperties;
    }

    @Override
    public Mono<Void> filter(ServerWebExchange exchange, GatewayFilterChain chain) {
        GatewayRateLimitProperties.GlobalLimit global = rateLimitProperties.getGlobalLimit();
        String key = global.getKeyPrefix();
        int replenishRate = global.getReplenishRate();
        int burstCapacity = global.getBurstCapacity();

        String routeId = resolveRouteId(exchange);
        if (global.isPerRoute() && routeId != null) {
            key = key + ":" + routeId;
        }
        GatewayRateLimitProperties.RouteLimit override = routeId != null ? global.getRoutes().get(routeId) : null;
        if (override != null) {
            if (override.getReplenishRate() != null) {
                replenishRate = override.getReplenishRate();
            }
            if (override.getBurstCapacity() != null) {
                burstCapacity = override.getBurstCapacity();
            }
        }

        return limiter.allow(key, replenishRate, burstCapacity)
                .flatMap(allowed -> allowed ? chain.filter(exchange) : RateLimitResponseWriter.write(exchange));
    }

    private static String resolveRouteId(ServerWebExchange exchange) {
        Route route = exchange.getAttribute(ServerWebExchangeUtils.GATEWAY_ROUTE_ATTR);
        return route != null ? route.getId() : null;
    }

    @Override
    public int getOrder() {
        // 访问日志之后、IP 限流与鉴权之前执行
        return Ordered.HIGHEST_PRECEDENCE + 1;
    }
}
