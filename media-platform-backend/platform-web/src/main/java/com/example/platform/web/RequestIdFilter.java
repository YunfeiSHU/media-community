package com.example.platform.web;

import org.springframework.core.Ordered;
import org.springframework.core.annotation.Order;
import org.springframework.stereotype.Component;

/**
 * 具体实现：由 {@link PlatformWebAutoConfiguration} 注册为最高优先级的 servlet Filter。
 *
 * <p>不使用 {@code @Component}：本模块不在业务服务的扫描路径下，
 * 靠组件扫描注册会静默失效，必须由自动装配显式声明。
 */
@Order(Ordered.HIGHEST_PRECEDENCE)
public class RequestIdFilter extends AbstractRequestIdFilter {
}
