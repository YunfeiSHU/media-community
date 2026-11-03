package com.example.product.errcode;


import org.springframework.http.HttpStatus;

import com.example.platform.contract.ErrorCoded;

/**
 * 商品域错误码：只允许占用 {@code 40410–40419}（未找到）与 {@code 40910–40919}（冲突）。
 *
 * <p>越段直接抛 {@link IllegalStateException}，类一被加载就失败。
 * 通用段（40001/40101/40301/40909/42901/50000）在 {@code com.example.platform.contract.ErrorCode}。
 */
public enum DomainErrorCode implements ErrorCoded {

    PRODUCT_NOT_FOUND(40410, "商品不存在", HttpStatus.NOT_FOUND),
    SKU_NOT_FOUND(40411, "SKU不存在", HttpStatus.NOT_FOUND),
    INVENTORY_NOT_FOUND(40412, "库存记录不存在", HttpStatus.NOT_FOUND),

    PRODUCT_STATUS_CONFLICT(40910, "商品当前状态不允许该操作", HttpStatus.CONFLICT),
    SKU_STATUS_CONFLICT(40911, "SKU当前状态不允许该操作", HttpStatus.CONFLICT),
    STOCK_NOT_ENOUGH(40912, "可用库存不足", HttpStatus.CONFLICT),
    STOCK_LOCK_NOT_ENOUGH(40913, "锁定库存不足", HttpStatus.CONFLICT);

    private static final int NOT_FOUND_FROM = 40410;
    private static final int NOT_FOUND_TO = 40419;
    private static final int CONFLICT_FROM = 40910;
    private static final int CONFLICT_TO = 40919;

    static {
        for (DomainErrorCode code : values()) {
            boolean inNotFound = code.code >= NOT_FOUND_FROM && code.code <= NOT_FOUND_TO;
            boolean inConflict = code.code >= CONFLICT_FROM && code.code <= CONFLICT_TO;
            if (!inNotFound && !inConflict) {
                throw new IllegalStateException("商品域错误码越段: " + code);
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
