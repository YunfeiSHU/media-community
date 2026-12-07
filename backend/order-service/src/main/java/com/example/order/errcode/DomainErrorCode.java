package com.example.order.errcode;


import org.springframework.http.HttpStatus;

import com.example.platform.contract.ErrorCoded;

/**
 * 订单域错误码：只允许占用 {@code 40420–40429}（未找到）与 {@code 40920–40929}（冲突）。
 *
 * <p>越段直接抛 {@link IllegalStateException}，类一被加载就失败。
 * 通用段（40001/40002/40101/40301/40909/42901/50000/50001）在
 * {@code com.example.platform.contract.ErrorCode}。
 */
public enum DomainErrorCode implements ErrorCoded {

    ORDER_NOT_FOUND(40420, "订单不存在", HttpStatus.NOT_FOUND),
    PAYMENT_NOT_FOUND(40421, "支付单不存在", HttpStatus.NOT_FOUND),
    PRODUCT_NOT_FOUND(40422, "商品不存在", HttpStatus.NOT_FOUND),
    SKU_NOT_FOUND(40423, "SKU不存在", HttpStatus.NOT_FOUND),

    ORDER_STATUS_CONFLICT(40920, "订单当前状态不允许该操作", HttpStatus.CONFLICT),
    ORDER_EXPIRED(40921, "订单已超时", HttpStatus.CONFLICT),
    PAYMENT_AMOUNT_MISMATCH(40922, "支付金额与订单金额不一致", HttpStatus.CONFLICT),
    PAYMENT_STATUS_CONFLICT(40923, "支付单当前状态不允许该操作", HttpStatus.CONFLICT),
    PAYMENT_TRANSACTION_CONFLICT(40924, "支付渠道流水号已被占用", HttpStatus.CONFLICT),
    PRODUCT_NOT_PURCHASABLE(40925, "商品当前状态不可购买", HttpStatus.CONFLICT),
    SKU_NOT_PURCHASABLE(40926, "SKU当前状态不可购买", HttpStatus.CONFLICT),
    STOCK_NOT_ENOUGH(40927, "可用库存不足", HttpStatus.CONFLICT);

    private static final int NOT_FOUND_FROM = 40420;
    private static final int NOT_FOUND_TO = 40429;
    private static final int CONFLICT_FROM = 40920;
    private static final int CONFLICT_TO = 40929;

    static {
        for (DomainErrorCode code : values()) {
            boolean inNotFound = code.code >= NOT_FOUND_FROM && code.code <= NOT_FOUND_TO;
            boolean inConflict = code.code >= CONFLICT_FROM && code.code <= CONFLICT_TO;
            if (!inNotFound && !inConflict) {
                throw new IllegalStateException("订单域错误码越段: " + code);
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
