package com.example.gatewayservice.filter;

import java.util.Collections;

import org.springframework.data.redis.core.ReactiveStringRedisTemplate;
import org.springframework.data.redis.core.script.RedisScript;

import reactor.core.publisher.Mono;

/**
 * 基于 Redis Lua 令牌桶的共享限流执行器。
 * <p>
 * 由 {@link GlobalRateLimitFilter} 与 {@link IpRateLimitFilter} 共用，避免脚本与执行逻辑在过滤器中重复维护。
 */
final class RedisTokenBucketLimiter {

    private static final String RATE_LIMIT_SCRIPT = """
            local key = KEYS[1]
            local replenish_rate = tonumber(ARGV[1])
            local burst_capacity = tonumber(ARGV[2])
            local current_time = tonumber(ARGV[3])

            local current = redis.call('GET', key)
            local bucket = {}

            if current == false then
                bucket.tokens = burst_capacity
                bucket.last_refill = current_time
            else
                bucket = cjson.decode(current)
                local time_elapsed = current_time - bucket.last_refill
                local tokens_added = math.floor(time_elapsed * replenish_rate)
                bucket.tokens = math.min(bucket.tokens + tokens_added, burst_capacity)
                bucket.last_refill = current_time
            end

            if bucket.tokens >= 1 then
                bucket.tokens = bucket.tokens - 1
                redis.call('SETEX', key, 3600, cjson.encode(bucket))
                return 1
            else
                redis.call('SETEX', key, 3600, cjson.encode(bucket))
                return 0
            end
            """;

    private final ReactiveStringRedisTemplate redisTemplate;
    private final RedisScript<Long> rateLimitScript;

    RedisTokenBucketLimiter(ReactiveStringRedisTemplate redisTemplate) {
        this.redisTemplate = redisTemplate;
        this.rateLimitScript = RedisScript.of(RATE_LIMIT_SCRIPT, Long.class);
    }

    Mono<Boolean> allow(String key, int replenishRate, int burstCapacity) {
        long currentTime = System.currentTimeMillis() / 1000;
        return redisTemplate.execute(
                rateLimitScript,
                Collections.singletonList(key),
                String.valueOf(replenishRate),
                String.valueOf(burstCapacity),
                String.valueOf(currentTime)
        ).next()
         .map(result -> result != null && result == 1L)
         // Redis 异常时降级放行，避免缓存单点故障导致全站不可用
         .onErrorReturn(true);
    }
}
