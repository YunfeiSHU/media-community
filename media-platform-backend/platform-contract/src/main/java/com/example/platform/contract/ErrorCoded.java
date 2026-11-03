package com.example.platform.contract;

import org.springframework.http.HttpStatus;

/**
 * 任何"可映射成 HTTP 响应的错误"的统一契约。
 *
 * <p>{@link ErrorCode} 承载全平台通用的错误码；各服务的域错误码（{@code DomainErrorCode}）
 * 实现本接口即可被 {@link BizException} / 统一异常处理器原样使用，不需要再复制一份通用码。
 *
 * <p>这也是"错误码段分配"能落地的地方：域错误码只能落在自己服务被分配的号段内
 * （见 {@link ErrorCode#SEGMENTS}），越段在模块构建时就该被审查拦住。
 */
public interface ErrorCoded {

    /** 业务错误码，写入响应体的 {@code code} 字段 */
    int code();

    /** 面向用户的错误消息 */
    String message();

    /** 对应的 HTTP 状态码 */
    HttpStatus httpStatus();
}
