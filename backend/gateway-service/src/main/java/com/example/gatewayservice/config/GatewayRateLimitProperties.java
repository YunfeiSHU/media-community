package com.example.gatewayservice.config;

import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

import org.springframework.boot.context.properties.ConfigurationProperties;

/**
 * 网关限流配置，对应 application.yml 中的 gateway.rate-limit.*
 */
@ConfigurationProperties(prefix = "gateway.rate-limit")
public class GatewayRateLimitProperties {

    private GlobalLimit globalLimit = new GlobalLimit();
    private IpLimit ipLimit = new IpLimit();

    public GlobalLimit getGlobalLimit() {
        return globalLimit;
    }

    public void setGlobalLimit(GlobalLimit globalLimit) {
        this.globalLimit = globalLimit;
    }

    public IpLimit getIpLimit() {
        return ipLimit;
    }

    public void setIpLimit(IpLimit ipLimit) {
        this.ipLimit = ipLimit;
    }

    public static class GlobalLimit {
        /** Redis key 前缀 */
        private String keyPrefix = "gateway:rate:global";

        /** 每秒请求数 (tokens per second) */
        private Integer replenishRate = 10000;

        /** 容量 (max tokens) */
        private Integer burstCapacity = 10000;

        /** 是否按路由维度拆分令牌桶（避免单个高热接口打满全局桶） */
        private boolean perRoute = false;

        /** 路由级限流覆写（key 为网关 routeId） */
        private Map<String, RouteLimit> routes = new LinkedHashMap<>();

        public String getKeyPrefix() {
            return keyPrefix;
        }

        public void setKeyPrefix(String keyPrefix) {
            this.keyPrefix = keyPrefix;
        }

        public Integer getReplenishRate() {
            return replenishRate;
        }

        public void setReplenishRate(Integer replenishRate) {
            this.replenishRate = replenishRate;
        }

        public Integer getBurstCapacity() {
            return burstCapacity;
        }

        public void setBurstCapacity(Integer burstCapacity) {
            this.burstCapacity = burstCapacity;
        }

        public boolean isPerRoute() {
            return perRoute;
        }

        public void setPerRoute(boolean perRoute) {
            this.perRoute = perRoute;
        }

        public Map<String, RouteLimit> getRoutes() {
            return routes;
        }

        public void setRoutes(Map<String, RouteLimit> routes) {
            this.routes = routes;
        }
    }

    public static class RouteLimit {
        private Integer replenishRate;
        private Integer burstCapacity;

        public Integer getReplenishRate() {
            return replenishRate;
        }

        public void setReplenishRate(Integer replenishRate) {
            this.replenishRate = replenishRate;
        }

        public Integer getBurstCapacity() {
            return burstCapacity;
        }

        public void setBurstCapacity(Integer burstCapacity) {
            this.burstCapacity = burstCapacity;
        }
    }

    public static class IpLimit {
        /** Redis key 前缀 */
        private String keyPrefix = "gateway:rate:ip";

        /** 每秒请求数 (tokens per second) */
        private Integer replenishRate = 100;

        /** 容量 (max tokens) */
        private Integer burstCapacity = 100;

        /**
         * 受信任的反向代理 IP 列表。
         * 仅当远端连接来自受信任代理时，才采信 X-Real-IP / X-Forwarded-For，防止客户端直连伪造绕过限流。
         */
        private List<String> trustedProxies = List.of("127.0.0.1", "::1", "0:0:0:0:0:0:0:1");

        /** 是否强制信任转发头（仅当网关前有多跳非固定代理时手动开启） */
        private boolean trustAllProxies = false;

        public String getKeyPrefix() {
            return keyPrefix;
        }

        public void setKeyPrefix(String keyPrefix) {
            this.keyPrefix = keyPrefix;
        }

        public Integer getReplenishRate() {
            return replenishRate;
        }

        public void setReplenishRate(Integer replenishRate) {
            this.replenishRate = replenishRate;
        }

        public Integer getBurstCapacity() {
            return burstCapacity;
        }

        public void setBurstCapacity(Integer burstCapacity) {
            this.burstCapacity = burstCapacity;
        }

        public List<String> getTrustedProxies() {
            return trustedProxies;
        }

        public void setTrustedProxies(List<String> trustedProxies) {
            this.trustedProxies = trustedProxies;
        }

        public boolean isTrustAllProxies() {
            return trustAllProxies;
        }

        public void setTrustAllProxies(boolean trustAllProxies) {
            this.trustAllProxies = trustAllProxies;
        }
    }
}
