package com.example.product.support;

import com.example.product.support.IdGenerator;

import com.example.platform.contract.util.BusinessId;

/**
 * 商品域业务编号：{@code P} 商品、{@code S} SKU。算法在 {@link BusinessId}。
 */
public final class IdGenerator {

    private static final char PREFIX_PRODUCT = 'P';

    private static final char PREFIX_SKU = 'S';

    private IdGenerator() {
    }

    public static String nextProductId() {
        return BusinessId.next(PREFIX_PRODUCT);
    }

    public static String nextSkuId() {
        return BusinessId.next(PREFIX_SKU);
    }
}
