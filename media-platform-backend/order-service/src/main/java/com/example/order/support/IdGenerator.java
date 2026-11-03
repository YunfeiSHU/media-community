package com.example.order.support;

import com.example.platform.contract.util.BusinessId;

/**
 * 订单域业务编号：{@code O} 订单、{@code P} 支付单。算法在 {@link BusinessId}。
 */
public final class IdGenerator {

    private static final char PREFIX_ORDER = 'O';

    private static final char PREFIX_PAYMENT = 'P';

    private IdGenerator() {
    }

    public static String nextOrderId() {
        return BusinessId.next(PREFIX_ORDER);
    }

    public static String nextPaymentId() {
        return BusinessId.next(PREFIX_PAYMENT);
    }
}
