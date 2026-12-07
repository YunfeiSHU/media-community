package com.example.gatewayservice.filter;

import java.time.Duration;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.List;

import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;
import org.slf4j.LoggerFactory;

import static org.assertj.core.api.Assertions.assertThat;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.ArgumentMatchers;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyList;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;
import org.springframework.cloud.gateway.filter.GatewayFilterChain;
import org.springframework.cloud.gateway.filter.GlobalFilter;
import org.springframework.core.Ordered;
import org.springframework.data.redis.core.ReactiveStringRedisTemplate;
import org.springframework.data.redis.core.script.RedisScript;
import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.server.reactive.ServerHttpRequest;
import org.springframework.mock.http.server.reactive.MockServerHttpRequest;
import org.springframework.mock.web.server.MockServerWebExchange;

import com.example.gatewayservice.config.GatewayAuthProperties;
import com.example.gatewayservice.config.GatewayRateLimitProperties;
import com.example.gatewayservice.service.RedisBlacklistService;

import io.jsonwebtoken.Jwts;
import io.jsonwebtoken.security.Keys;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
import reactor.test.StepVerifier;

class GatewayFilterTests {

    private static final String SECRET = "01234567890123456789012345678901";

    private GatewayAuthProperties gatewayAuthProperties;
    private RedisBlacklistService redisBlacklistService;
    private JwtAuthenticationFilter jwtAuthenticationFilter;
    private RequestIdLoggingFilter requestIdLoggingFilter;

    @BeforeEach
    void setUp() {
        gatewayAuthProperties = new GatewayAuthProperties();
        gatewayAuthProperties.getJwt().setSecret(SECRET);
        gatewayAuthProperties.getJwt().setIssuer("auth-service");
        gatewayAuthProperties.getJwt().setAudience("api");
        gatewayAuthProperties.setPermitAll(List.of(
                "/api/v1/auth/**",
                "GET /api/v1/products/*",
                "GET /api/v1/skus/*"));

        redisBlacklistService = mock(RedisBlacklistService.class);
        jwtAuthenticationFilter = new JwtAuthenticationFilter(gatewayAuthProperties, redisBlacklistService);
        requestIdLoggingFilter = new RequestIdLoggingFilter();
    }

    @Test
    void jwtFilter_shouldPassPermitAllPathWithoutToken() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/auth/login").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(any());
        assertThat(exchange.getResponse().getStatusCode()).isNotEqualTo(HttpStatus.UNAUTHORIZED);
    }

    @Test
    void jwtFilter_shouldStripForgedIdentityHeadersOnPermitAllPath() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/products/P1001")
                        .header("uid", "forged-uid")
                        .header("X-User-Id", "forged-uid")
                        .header("X-User-Role", "admin")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor =
                ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        ServerHttpRequest forwarded = captor.getValue().getRequest();
        assertThat(forwarded.getHeaders().getFirst("uid")).isNull();
        assertThat(forwarded.getHeaders().getFirst("X-User-Id")).isNull();
        assertThat(forwarded.getHeaders().getFirst("X-User-Role")).isNull();
    }

    @Test
    void jwtFilter_shouldAllowPublicProductDetailGetWithoutToken() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/products/P1001").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(any());
        assertThat(exchange.getResponse().getStatusCode()).isNotEqualTo(HttpStatus.UNAUTHORIZED);
    }

    @Test
    void jwtFilter_shouldAllowPublicSkuDetailGetWithoutToken() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/skus/S1001").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(any());
        assertThat(exchange.getResponse().getStatusCode()).isNotEqualTo(HttpStatus.UNAUTHORIZED);
    }

    @Test
    void jwtFilter_shouldRequireTokenForNonGetProductDetail() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.put("/api/v1/products/P1001").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        verify(chain, never()).filter(any());
    }

    @Test
    void jwtFilter_shouldRequireTokenForProductCreate() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.post("/api/v1/products").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        verify(chain, never()).filter(any());
    }

    @Test
    void jwtFilter_shouldRequireTokenForSkuPriceEndpoint() {
        // "/api/v1/skus/*" 只覆盖单段，价格 / 库存等子资源仍需鉴权
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/skus/S1001/price").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        verify(chain, never()).filter(any());
    }

    @Test
    void jwtFilter_shouldRejectMissingToken() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        assertThat(exchange.getResponse().getHeaders().getContentType()).isEqualTo(MediaType.valueOf("application/json;charset=UTF-8"));
    }

    @Test
    void jwtFilter_shouldInjectUserHeadersFromSubjectOnValidToken() {
        String token = buildToken("u-1001", "admin");
        MockServerHttpRequest request = MockServerHttpRequest.get("/api/v1/users/me")
                .header(HttpHeaders.AUTHORIZATION, "Bearer " + token)
                .header("X-Request-Id", "req-123")
                // 客户端伪造的身份头必须被覆盖
                .header("uid", "forged-uid")
                .header("X-User-Id", "forged-uid")
                .header("X-User-Role", "ADMIN")
                .build();
        MockServerWebExchange exchange = MockServerWebExchange.from(request);
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor = ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        ServerHttpRequest mutatedRequest = captor.getValue().getRequest();
        assertThat(mutatedRequest.getHeaders().getFirst("X-Request-Id")).isEqualTo("req-123");
        // uid 只来自 JWT 的 sub；历史非标准头 uid 不再注入
        assertThat(mutatedRequest.getHeaders().getFirst("uid")).isNull();
        assertThat(mutatedRequest.getHeaders().getFirst("X-User-Id")).isEqualTo("u-1001");
        assertThat(mutatedRequest.getHeaders().getFirst("X-User-Role")).isEqualTo("admin");
    }

    @Test
    void jwtFilter_shouldRejectBlacklistedToken() {
        String token = Jwts.builder()
                .id("jti-blacklisted")
                .subject("u-1001")
                .issuer(gatewayAuthProperties.getJwt().getIssuer())
                .audience().add(gatewayAuthProperties.getJwt().getAudience()).and()
                .claim(gatewayAuthProperties.getJwt().getRoleClaim(), "admin")
                .signWith(Keys.hmacShaKeyFor(SECRET.getBytes()))
                .compact();
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .header(HttpHeaders.AUTHORIZATION, "Bearer " + token)
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(redisBlacklistService.isBlacklisted("jti-blacklisted")).thenReturn(Mono.just(true));

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.UNAUTHORIZED);
        verify(chain, never()).filter(any());
    }

    @Test
    void jwtFilter_shouldPassWhenJtiNotBlacklisted() {
        String token = Jwts.builder()
                .id("jti-normal")
                .subject("u-1001")
                .issuer(gatewayAuthProperties.getJwt().getIssuer())
                .audience().add(gatewayAuthProperties.getJwt().getAudience()).and()
                .claim(gatewayAuthProperties.getJwt().getRoleClaim(), "user")
                .signWith(Keys.hmacShaKeyFor(SECRET.getBytes()))
                .compact();
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .header(HttpHeaders.AUTHORIZATION, "Bearer " + token)
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());
        when(redisBlacklistService.isBlacklisted("jti-normal")).thenReturn(Mono.just(false));

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(redisBlacklistService).isBlacklisted("jti-normal");
        verify(chain).filter(any());
    }

    @Test
    void requestIdFilter_shouldReuseIncomingRequestId() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .header("X-Request-Id", "req-abc")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor = ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(requestIdLoggingFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        assertThat(captor.getValue().getRequest().getHeaders().getFirst("X-Request-Id")).isEqualTo("req-abc");
    }

    @Test
    void requestIdFilter_shouldGenerateRequestIdWhenMissing() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor = ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.delay(Duration.ofMillis(5)).then());

        StepVerifier.create(requestIdLoggingFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        String generatedRequestId = captor.getValue().getRequest().getHeaders().getFirst("X-Request-Id");
        assertThat(generatedRequestId).isNotBlank();
    }

    @Test
    void globalRateLimitFilter_shouldAllowRequestWhenTokensAvailable() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        GlobalRateLimitFilter filter = new GlobalRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        // 模拟 Redis 脚本返回 1（令牌可用）
        stubRateLimitScript(redisTemplate, Flux.just(1L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(exchange);
        assertThat(exchange.getResponse().getStatusCode()).isNotEqualTo(HttpStatus.TOO_MANY_REQUESTS);
        // 全局限流使用固定单 key，与请求路径无关
        verify(redisTemplate).execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                eq(List.of("gateway:rate:global")),
                anyString(), anyString(), anyString());
    }

    @Test
    void globalRateLimitFilter_shouldRejectRequestWhenNoTokens() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        GlobalRateLimitFilter filter = new GlobalRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        // 模拟 Redis 脚本返回 0（无令牌）
        stubRateLimitScript(redisTemplate, Flux.just(0L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.TOO_MANY_REQUESTS);
        // 429 必须有统一信封（42900），前端才能不再靠 HTTP 状态猜原因
        assertThat(exchange.getResponse().getBodyAsString().block())
                .contains("\"code\":42900")
                .contains("请求过于频繁")
                .contains("\"data\":null");
        assertThat(exchange.getResponse().getHeaders().getFirst(HttpHeaders.RETRY_AFTER)).isEqualTo("1");
        // 由 GatewayJson 序列化：显式 UTF-8，故 Content-Type 带 charset 参数
        assertThat(exchange.getResponse().getHeaders().getFirst(HttpHeaders.CONTENT_TYPE))
                .startsWith(MediaType.APPLICATION_JSON_VALUE)
                .contains("UTF-8");
        verify(chain, never()).filter(any());
    }

    @Test
    void ipRateLimitFilter_shouldRejectRequestWithJsonBodyWhenNoTokens() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        IpRateLimitFilter filter = new IpRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .remoteAddress(new java.net.InetSocketAddress("127.0.0.1", 0))
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);

        stubRateLimitScript(redisTemplate, Flux.just(0L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.TOO_MANY_REQUESTS);
        assertThat(exchange.getResponse().getBodyAsString().block()).contains("\"code\":42900");
        assertThat(exchange.getResponse().getHeaders().getFirst(HttpHeaders.RETRY_AFTER)).isEqualTo("1");
        verify(chain, never()).filter(any());
    }

    @Test
    void globalRateLimitFilter_shouldPassthroughOnRedisError() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        GlobalRateLimitFilter filter = new GlobalRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        // 模拟 Redis 异常
        stubRateLimitScript(redisTemplate, Flux.error(new RuntimeException("Redis connection error")));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        // Redis 异常时应该放行请求
        verify(chain).filter(exchange);
    }

    @Test
    void ipRateLimitFilter_shouldExtractClientIpFromXForwardedFor() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        IpRateLimitFilter filter = new IpRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .header("X-Forwarded-For", "192.168.1.100, 10.0.0.1")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        // 模拟 Redis 脚本返回 1（令牌可用）
        stubRateLimitScript(redisTemplate, Flux.just(1L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(exchange);
        // X-Forwarded-For 含多个 IP 时应取第一个，限流 key 必须落在该 IP 上
        verify(redisTemplate).execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                eq(List.of("gateway:rate:ip:192.168.1.100")),
                anyString(), anyString(), anyString());
    }

    @Test
    void ipRateLimitFilter_shouldFallbackToRemoteAddressWhenNoXForwardedFor() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        IpRateLimitFilter filter = new IpRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .remoteAddress(new java.net.InetSocketAddress("127.0.0.1", 0))
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        // 模拟 Redis 脚本返回 1（令牌可用）
        stubRateLimitScript(redisTemplate, Flux.just(1L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(exchange);
        // 无代理头时应回退到 TCP 连接对端地址
        verify(redisTemplate).execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                eq(List.of("gateway:rate:ip:127.0.0.1")),
                anyString(), anyString(), anyString());
    }

    @Test
    void ipRateLimitFilter_shouldIgnoreSpoofedHeadersFromUntrustedRemoteAddress() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        IpRateLimitFilter filter = new IpRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .remoteAddress(new java.net.InetSocketAddress("203.0.113.9", 54321))
                        .header("X-Forwarded-For", "10.0.0.1")
                        .header("X-Real-IP", "10.0.0.2")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());
        stubRateLimitScript(redisTemplate, Flux.just(1L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(exchange);
        verify(redisTemplate).execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                eq(List.of("gateway:rate:ip:203.0.113.9")),
                anyString(), anyString(), anyString());
    }

    @Test
    void globalRateLimitFilter_shouldScopeKeyByRouteWhenPerRouteEnabled() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        properties.getGlobalLimit().setPerRoute(true);
        GlobalRateLimitFilter filter = new GlobalRateLimitFilter(redisTemplate, properties);

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/videos").build());
        exchange.getAttributes().put(
                org.springframework.cloud.gateway.support.ServerWebExchangeUtils.GATEWAY_ROUTE_ATTR,
                org.springframework.cloud.gateway.route.Route.async()
                        .id("video-service-go")
                        .uri("http://localhost:9001")
                        .predicate(e -> true)
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());
        stubRateLimitScript(redisTemplate, Flux.just(1L));

        StepVerifier.create(filter.filter(exchange, chain)).verifyComplete();

        verify(redisTemplate).execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                eq(List.of("gateway:rate:global:video-service-go")),
                anyString(), anyString(), anyString());
    }

    @Test
    void requestIdLoggingFilter_shouldRunFirstSoRejectedRequestsAreLogged() {
        assertThat(requestIdLoggingFilter.getOrder()).isEqualTo(Integer.MIN_VALUE);
    }

    @Test
    void globalRateLimitFilter_shouldRunAfterAccessLog() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        GlobalRateLimitFilter filter = new GlobalRateLimitFilter(redisTemplate, properties);

        assertThat(filter.getOrder()).isEqualTo(Integer.MIN_VALUE + 1);
    }

    @Test
    void ipRateLimitFilter_shouldHavePrecedenceAfterGlobalLimit() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        IpRateLimitFilter filter = new IpRateLimitFilter(redisTemplate, properties);

        assertThat(filter.getOrder()).isEqualTo(Integer.MIN_VALUE + 2);
    }

    @Test
    void accessLog_shouldRecordRateLimitedRequest() {
        ReactiveStringRedisTemplate redisTemplate = mock(ReactiveStringRedisTemplate.class);
        GatewayRateLimitProperties properties = new GatewayRateLimitProperties();
        GlobalRateLimitFilter global = new GlobalRateLimitFilter(redisTemplate, properties);
        IpRateLimitFilter ip = new IpRateLimitFilter(redisTemplate, properties);
        // 令牌耗尽：两个限流器都会直接拒绝
        stubRateLimitScript(redisTemplate, Flux.just(0L));

        // 按真实 order 串起来：访问日志 → 全局限流 → IP 限流。顺序错了，429 请求就没有日志。
        List<GlobalFilter> filters = new ArrayList<>(List.of(requestIdLoggingFilter, global, ip));
        filters.sort(Comparator.comparingInt(filter -> ((Ordered) filter).getOrder()));
        assertThat(filters).extracting(filter -> ((Ordered) filter).getOrder())
                .containsExactly(Integer.MIN_VALUE, Integer.MIN_VALUE + 1, Integer.MIN_VALUE + 2);

        GatewayFilterChain chain = exchange -> Mono.empty();
        for (int i = filters.size() - 1; i >= 0; i--) {
            GlobalFilter filter = filters.get(i);
            GatewayFilterChain next = chain;
            chain = exchange -> filter.filter(exchange, next);
        }

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me").build());

        Logger logger = (Logger) LoggerFactory.getLogger(RequestIdLoggingFilter.class);
        ListAppender<ILoggingEvent> appender = new ListAppender<>();
        appender.start();
        logger.addAppender(appender);
        try {
            StepVerifier.create(chain.filter(exchange)).verifyComplete();
        } finally {
            logger.detachAppender(appender);
        }

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.TOO_MANY_REQUESTS);
        assertThat(appender.list).anySatisfy(event -> assertThat(event.getFormattedMessage())
                .contains("access path=/api/v1/users/me")
                .contains("status=429"));
    }

    @Test
    void jwtFilter_shouldDefaultRoleToUserWhenRoleClaimMissing() {
        // 角色同样只认 JWT：claim 缺失时下发 user，客户端伪造的 X-User-Role 被丢弃
        String token = Jwts.builder()
                .subject("u-1001")
                .issuer(gatewayAuthProperties.getJwt().getIssuer())
                .audience().add(gatewayAuthProperties.getJwt().getAudience()).and()
                .signWith(Keys.hmacShaKeyFor(SECRET.getBytes()))
                .compact();
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/users/me")
                        .header(HttpHeaders.AUTHORIZATION, "Bearer " + token)
                        .header("X-User-Role", "ADMIN")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor =
                ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        assertThat(captor.getValue().getRequest().getHeaders().getFirst("X-User-Role")).isEqualTo("user");
    }

    @Test
    void jwtFilter_shouldIgnoreForgedRoleHeaderOnPermitAllPath() {
        // 白名单路径不注入身份，伪造的 X-User-Role 必须被清掉
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/auth/login")
                        .header("X-User-Role", "ADMIN")
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor =
                ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(jwtAuthenticationFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        assertThat(captor.getValue().getRequest().getHeaders().getFirst("X-User-Role")).isNull();
    }

    @Test
    void jwtFilter_shouldVerifyRs256TokenUsingConfiguredPublicKeyPem() throws Exception {
        var keyGen = java.security.KeyPairGenerator.getInstance("RSA");
        keyGen.initialize(2048);
        var keyPair = keyGen.generateKeyPair();
        String pubPem = "-----BEGIN PUBLIC KEY-----\n"
                + java.util.Base64.getEncoder().encodeToString(keyPair.getPublic().getEncoded())
                + "\n-----END PUBLIC KEY-----";

        gatewayAuthProperties.getJwt().setPublicKeyPem(pubPem);
        JwtAuthenticationFilter rsFilter = new JwtAuthenticationFilter(gatewayAuthProperties, redisBlacklistService);

        String rsToken = Jwts.builder()
                .header().keyId("kid-1").and()
                .subject("uid-rs-1")
                .issuer(gatewayAuthProperties.getJwt().getIssuer())
                .audience().add(gatewayAuthProperties.getJwt().getAudience()).and()
                .claim("role", "ADMIN")
                .signWith(keyPair.getPrivate(), Jwts.SIG.RS256)
                .compact();

        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get("/api/v1/orders/1")
                        .header(HttpHeaders.AUTHORIZATION, "Bearer " + rsToken)
                        .build());
        GatewayFilterChain chain = mock(GatewayFilterChain.class);
        ArgumentCaptor<org.springframework.web.server.ServerWebExchange> captor =
                ArgumentCaptor.forClass(org.springframework.web.server.ServerWebExchange.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        StepVerifier.create(rsFilter.filter(exchange, chain)).verifyComplete();

        verify(chain).filter(captor.capture());
        assertThat(captor.getValue().getRequest().getHeaders().getFirst("X-User-Id")).isEqualTo("uid-rs-1");
        assertThat(captor.getValue().getRequest().getHeaders().getFirst("X-User-Role")).isEqualTo("ADMIN");
    }

    private String buildToken(String subject, String role) {
        return Jwts.builder()
                .subject(subject)
                .issuer(gatewayAuthProperties.getJwt().getIssuer())
                .audience().add(gatewayAuthProperties.getJwt().getAudience()).and()
                .claim(gatewayAuthProperties.getJwt().getRoleClaim(), role)
                .signWith(Keys.hmacShaKeyFor(SECRET.getBytes()))
                .compact();
    }

    /**
     * 统一 stub 限流 Lua 脚本的返回值。
     *
     * <p>使用 {@code ArgumentMatchers.<RedisScript<Long>>any()} 显式给出类型参数，
     * 避免裸类型 {@code RedisScript.class} 使 {@code execute(...)} 与 {@code when(...)}
     * 的类型推断退化为 raw type（raw {@code RedisScript}、raw {@code Flux}、raw
     * {@code OngoingStubbing}），从而产生一连串 unchecked 告警。</p>
     *
     * @param redisTemplate 被测过滤器持有的 Redis 模板 mock
     * @param scriptResult  脚本返回的令牌判定结果，1 表示放行、0 表示限流，异常表示 Redis 故障
     */
    private void stubRateLimitScript(ReactiveStringRedisTemplate redisTemplate, Flux<Long> scriptResult) {
        when(redisTemplate.execute(
                ArgumentMatchers.<RedisScript<Long>>any(),
                anyList(),
                anyString(), anyString(), anyString()))
                .thenReturn(scriptResult);
    }
}