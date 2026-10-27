package com.example.gatewayservice;

import com.example.gatewayservice.config.GatewayCorsProperties;

import static org.assertj.core.api.Assertions.assertThat;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.web.server.LocalServerPort;
import org.springframework.http.HttpHeaders;
import org.springframework.http.HttpMethod;
import org.springframework.test.web.reactive.server.WebTestClient;

/**
 * I-002 的整链路回归：真实网关上下文 + 真实 HTTP 请求，跨源预检必须在 WebFilter 阶段
 * 被 CORS 应答，而不是落到 JwtAuthenticationFilter 变成 401。
 *
 * <p>注意必须用 {@code bindToServer} 打到随机端口：{@code @AutoConfigureWebTestClient}
 * 走的是 MockServerWebExchange（URI 只有 path），而 CORS 判定需要绝对 URI，会把正常请求误判成
 * “origin malformed”。
 *
 * <p>关掉 Nacos 注册/配置，避免单测依赖外部注册中心；预检本身不碰任何下游服务。
 */
@SpringBootTest(webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT, properties = {
        "spring.cloud.nacos.discovery.enabled=false",
        "spring.cloud.nacos.config.enabled=false",
        "spring.cloud.service-registry.auto-registration.enabled=false"
})
class GatewayCorsIntegrationTest {

    private static final String ALLOWED_ORIGIN = "http://localhost:5173";

    @LocalServerPort
    private int port;

    @Autowired
    private GatewayCorsProperties corsProperties;

    private WebTestClient client;

    @BeforeEach
    void setUp() {
        client = WebTestClient.bindToServer()
                .baseUrl("http://localhost:" + port)
                .build();
    }

    @Test
    void applicationYmlBindsDevOrigin() {
        assertThat(corsProperties.getAllowedOrigins()).contains(ALLOWED_ORIGIN);
    }

    @Test
    void preflightIsAnsweredByCorsFilterNotJwtFilter() {
        client.options().uri("/api/v1/videos")
                .header(HttpHeaders.ORIGIN, ALLOWED_ORIGIN)
                .header(HttpHeaders.ACCESS_CONTROL_REQUEST_METHOD, "POST")
                .header(HttpHeaders.ACCESS_CONTROL_REQUEST_HEADERS, "authorization,content-type")
                .exchange()
                .expectStatus().isOk()
                .expectHeader().valueEquals(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN, ALLOWED_ORIGIN)
                .expectHeader().doesNotExist(HttpHeaders.ACCESS_CONTROL_ALLOW_CREDENTIALS);
    }

    @Test
    void preflightFromUnknownOriginIsRejected() {
        client.options().uri("/api/v1/videos")
                .header(HttpHeaders.ORIGIN, "http://evil.example")
                .header(HttpHeaders.ACCESS_CONTROL_REQUEST_METHOD, "POST")
                .exchange()
                .expectStatus().isForbidden()
                .expectHeader().doesNotExist(HttpHeaders.ACCESS_CONTROL_ALLOW_ORIGIN);
    }

    @Test
    void sameOriginPostWithoutTokenStillGets401FromJwt() {
        client.method(HttpMethod.POST).uri("/api/v1/videos")
                .exchange()
                .expectStatus().isUnauthorized();
    }
}
