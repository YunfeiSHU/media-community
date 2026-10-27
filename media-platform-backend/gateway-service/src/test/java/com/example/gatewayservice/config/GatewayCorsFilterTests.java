package com.example.gatewayservice.config;

import java.util.List;

import org.junit.jupiter.api.Test;
import org.springframework.boot.context.properties.bind.Binder;
import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpMethod;
import org.springframework.http.HttpStatus;
import org.springframework.mock.env.MockEnvironment;
import org.springframework.mock.http.server.reactive.MockServerHttpRequest;
import org.springframework.mock.web.server.MockServerWebExchange;
import org.springframework.web.cors.reactive.CorsWebFilter;
import org.springframework.web.server.WebFilterChain;

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import reactor.core.publisher.Mono;

/**
 * I-002 回归：跨源预检必须在 WebFilter 层被 CORS 处理，不能再落到 JWT 过滤器变成 401。
 *
 * <p>请求 URI 用绝对地址（{@code http://localhost:8000/...}）：CORS 判定要比较
 * 请求源与请求 URI，相对 URI 会让 Spring 直接按「origin malformed」拒绝，
 * 那是测试桩的问题，不是网关行为。
 */
class GatewayCorsFilterTests {

    private static final String GATEWAY = "http://localhost:8000";
    private static final String ALLOWED_ORIGIN = "http://localhost:5173";

    private CorsWebFilter filter() {
        GatewayCorsProperties properties = new GatewayCorsProperties();
        properties.setAllowedOrigins(List.of(ALLOWED_ORIGIN));
        return new GatewayCorsConfig().corsWebFilter(properties);
    }

    @Test
    void preflightFromAllowedOriginIsAnsweredBeforeGlobalFilters() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.method(HttpMethod.OPTIONS, GATEWAY + "/api/v1/videos")
                        .header(HttpHeaders.ORIGIN, ALLOWED_ORIGIN)
                        .header(HttpHeaders.ACCESS_CONTROL_REQUEST_METHOD, "POST")
                        .header(HttpHeaders.ACCESS_CONTROL_REQUEST_HEADERS, "authorization,content-type")
                        .build());
        WebFilterChain chain = mock(WebFilterChain.class);

        filter().filter(exchange, chain).block();

        HttpHeaders headers = exchange.getResponse().getHeaders();
        // 预检由 CorsWebFilter 直接应答，不设置状态码时真实容器按 200 处理；这里只排除 403
        assertThat(exchange.getResponse().getStatusCode()).isNotEqualTo(HttpStatus.FORBIDDEN);
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN)).isEqualTo(ALLOWED_ORIGIN);
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_METHODS)).contains("POST");
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_HEADERS)).contains("authorization");
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_MAX_AGE)).isEqualTo("3600");
        // 预检不应进入网关的 GlobalFilter 链（JWT / 限流都不该看到 OPTIONS）
        verify(chain, never()).filter(any());
    }

    @Test
    void preflightFromUnknownOriginIsRejectedWithoutCorsHeaders() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.method(HttpMethod.OPTIONS, GATEWAY + "/api/v1/videos")
                        .header(HttpHeaders.ORIGIN, "http://evil.example")
                        .header(HttpHeaders.ACCESS_CONTROL_REQUEST_METHOD, "POST")
                        .build());
        WebFilterChain chain = mock(WebFilterChain.class);

        filter().filter(exchange, chain).block();

        assertThat(exchange.getResponse().getStatusCode()).isEqualTo(HttpStatus.FORBIDDEN);
        assertThat(exchange.getResponse().getHeaders().getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN)).isNull();
        verify(chain, never()).filter(any());
    }

    @Test
    void actualCrossOriginRequestGetsCorsHeadersAndStillReachesGatewayChain() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get(GATEWAY + "/api/v1/videos")
                        .header(HttpHeaders.ORIGIN, ALLOWED_ORIGIN)
                        .build());
        WebFilterChain chain = mock(WebFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        filter().filter(exchange, chain).block();

        HttpHeaders headers = exchange.getResponse().getHeaders();
        verify(chain).filter(any());
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN)).isEqualTo(ALLOWED_ORIGIN);
        assertThat(headers.getFirst(HttpHeaders.ACCESS_CONTROL_EXPOSE_HEADERS))
                .contains("X-Request-Id")
                .contains("Retry-After");
    }

    @Test
    void bindsCommaSeparatedOriginsFromEnvironment() {
        MockEnvironment environment = new MockEnvironment()
                .withProperty("gateway.cors.allowed-origins", "https://a.example,https://*.b.example");

        GatewayCorsProperties properties = Binder.get(environment)
                .bind("gateway.cors", GatewayCorsProperties.class)
                .get();

        assertThat(properties.getAllowedOrigins())
                .containsExactly("https://a.example", "https://*.b.example");
    }

    @Test
    void sameOriginRequestIsUntouched() {
        MockServerWebExchange exchange = MockServerWebExchange.from(
                MockServerHttpRequest.get(GATEWAY + "/api/v1/videos").build());
        WebFilterChain chain = mock(WebFilterChain.class);
        when(chain.filter(any())).thenReturn(Mono.empty());

        filter().filter(exchange, chain).block();

        verify(chain).filter(any());
        assertThat(exchange.getResponse().getHeaders().getFirst(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN)).isNull();
    }
}
