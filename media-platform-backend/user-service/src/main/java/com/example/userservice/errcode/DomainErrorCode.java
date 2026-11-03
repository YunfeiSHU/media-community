package com.example.userservice.errcode;


import org.springframework.http.HttpStatus;

import com.example.platform.contract.ErrorCoded;

/**
 * 用户域错误码：只允许占用 {@code 40430–40439}（未找到）与 {@code 40930–40939}（冲突）。
 *
 * <p>越段直接抛 {@link IllegalStateException}，类一被加载就失败——比文档里的约定更容易守住。
 * 通用段（40001/40101/40301/40909/42901/50000）在 {@code com.example.platform.contract.ErrorCode}，
 * 这里不要重复定义。
 */
public enum DomainErrorCode implements ErrorCoded {

    USER_NOT_FOUND(40430, "用户不存在", HttpStatus.NOT_FOUND),
    USER_CONFLICT(40930, "用户标识冲突", HttpStatus.CONFLICT);

    private static final int NOT_FOUND_FROM = 40430;
    private static final int NOT_FOUND_TO = 40439;
    private static final int CONFLICT_FROM = 40930;
    private static final int CONFLICT_TO = 40939;

    static {
        for (DomainErrorCode code : values()) {
            boolean inNotFound = code.code >= NOT_FOUND_FROM && code.code <= NOT_FOUND_TO;
            boolean inConflict = code.code >= CONFLICT_FROM && code.code <= CONFLICT_TO;
            if (!inNotFound && !inConflict) {
                throw new IllegalStateException("用户域错误码越段: " + code);
            }
        }
    }

    private final int code;
    private final String message;
    private final HttpStatus httpStatus;

    DomainErrorCode(int code, String message, HttpStatus httpStatus) {
        this.code = code;
        this.message = message;
        this.httpStatus = httpStatus;
    }

    @Override
    public int code() {
        return code;
    }

    @Override
    public String message() {
        return message;
    }

    @Override
    public HttpStatus httpStatus() {
        return httpStatus;
    }
}
