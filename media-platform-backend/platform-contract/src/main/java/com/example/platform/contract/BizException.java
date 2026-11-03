package com.example.platform.contract;

/**
 * 业务异常：携带一个可映射成 HTTP 响应的 {@link ErrorCoded}。
 *
 * <p>由 {@code platform-web} 的统一异常处理器转换成 {@link ApiResponse}；
 * 业务代码只需 {@code throw new BizException(DomainErrorCode.ORDER_NOT_FOUND)}。
 */
public class BizException extends RuntimeException {

    private final ErrorCoded errorCode;

    public BizException(ErrorCoded errorCode) {
        this(errorCode, errorCode.message());
    }

    public BizException(ErrorCoded errorCode, String message) {
        super(message);
        this.errorCode = errorCode;
    }

    public ErrorCoded getErrorCode() {
        return errorCode;
    }

    /** 便捷方法：等价于 {@code getErrorCode().code()} */
    public int getCode() {
        return errorCode.code();
    }
}
