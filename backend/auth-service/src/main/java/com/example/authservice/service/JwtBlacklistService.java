package com.example.authservice.service;

import com.example.platform.contract.BizException;
import com.example.platform.contract.ErrorCode;

import java.time.Duration;
import java.time.Instant;

import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;


import io.jsonwebtoken.Claims;

@Service
public class JwtBlacklistService {

    private static final String KEY_PREFIX = "auth:blacklist:";
    public static final String REVOKE_CHANNEL = "auth:blacklist:revoke";
    public static final String USER_REVOKE_CHANNEL = "auth:user:revoke";

    private final StringRedisTemplate redisTemplate;
    private final JwtTokenService jwtTokenService;

    public JwtBlacklistService(StringRedisTemplate redisTemplate, JwtTokenService jwtTokenService) {
        this.redisTemplate = redisTemplate;
        this.jwtTokenService = jwtTokenService;
    }

    public void blacklist(String accessToken) {
        Claims claims = parseBearerToken(accessToken);
        String jti = claims.getId();
        Instant expiresAt = claims.getExpiration().toInstant();
        long ttlSeconds = Duration.between(Instant.now(), expiresAt).getSeconds();
        if (jti == null || ttlSeconds <= 0) {
            return;
        }
        redisTemplate.opsForValue().set(key(jti), "1", Duration.ofSeconds(ttlSeconds));
        // 增量广播给边缘长连接节点刷新本地 jti 缓存，避免高频握手逐个查中心 Redis
        redisTemplate.convertAndSend(REVOKE_CHANNEL, jti + ":" + ttlSeconds);
    }

    public void publishUserRevoked(String uid) {
        if (uid != null && !uid.isBlank()) {
            redisTemplate.convertAndSend(USER_REVOKE_CHANNEL, uid);
        }
    }

    /**
     * 某个 jti 是否已被拉黑。
     *
     * <p>当前 auth-service 内部没有调用方（Access Token 的实际校验在网关侧，
     * 它读取的是同一个 Redis key 前缀的可达性）；保留此方法是为了让黑名单服务语义完整，
     * 便于后续在 auth-service 内部转发/校验场景中直接用。
     */
    public boolean isBlacklisted(String jti) {
        return jti != null && Boolean.TRUE.equals(redisTemplate.hasKey(key(jti)));
    }

    private Claims parseBearerToken(String authorization) {
        if (authorization == null || !authorization.startsWith("Bearer ")) {
            throw new BizException(ErrorCode.UNAUTHORIZED, "Access Token 无效");
        }
        try {
            return jwtTokenService.parseAndValidate(authorization.substring(7));
        } catch (RuntimeException exception) {
            throw new BizException(ErrorCode.UNAUTHORIZED, "Access Token 无效");
        }
    }

    private String key(String jti) {
        return KEY_PREFIX + jti;
    }
}
