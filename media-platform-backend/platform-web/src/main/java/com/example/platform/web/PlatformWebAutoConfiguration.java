package com.example.platform.web;

import org.springframework.boot.autoconfigure.AutoConfiguration;
import org.springframework.boot.autoconfigure.condition.ConditionalOnMissingBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnWebApplication;
import org.springframework.boot.autoconfigure.jackson.Jackson2ObjectMapperBuilderCustomizer;
import org.springframework.context.annotation.Bean;

/**
 * 加依赖即生效的统一装配：异常处理 / 身份头解析入口 / X-Request-Id / Jackson 时间格式。
 *
 * <p>业务服务只需要 {@code <dependency>platform-web</dependency>}，不必再写
 * {@code GlobalExceptionHandler}、{@code RequestIdFilter}、{@code JacksonConfig}。
 *
 * <p>注意这里的能力是"最容易静默丢失"的：某个服务漏引 platform-web 照样能编译启动，
 * 只是异常响应退回 Spring 默认格式。所以 {@code ContractEnvelopeTest} 对每个服务都断言一次信封。
 */
@AutoConfiguration
@ConditionalOnWebApplication(type = ConditionalOnWebApplication.Type.SERVLET)
public class PlatformWebAutoConfiguration {

    @Bean
    @ConditionalOnMissingBean
    public GlobalExceptionHandler platformGlobalExceptionHandler() {
        return new GlobalExceptionHandler();
    }

    @Bean
    @ConditionalOnMissingBean
    public RequestIdFilter platformRequestIdFilter() {
        return new RequestIdFilter();
    }

    @Bean
    @ConditionalOnMissingBean(name = "platformJacksonCustomizer")
    public Jackson2ObjectMapperBuilderCustomizer platformJacksonCustomizer() {
        return JacksonRfc3339Config.customizer();
    }
}
