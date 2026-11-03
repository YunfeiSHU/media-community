package com.example.product.api.dto;

import java.io.Serial;
import java.io.Serializable;
import lombok.Data;

/**
 * 库存 RPC 传输对象（provider 与 consumer 共用的唯一一份）。
 *
 * <p>本类<b>不得</b>引用 {@code com.example.product.domain.*} 实体。
 */
@Data
public class StockDTO implements Serializable {

    @Serial
    private static final long serialVersionUID = 1L;

    /** SKU业务编号 */
    private String skuId;

    /** 可用库存 */
    private Integer availableStock;

    /** 已锁定库存 */
    private Integer lockedStock;
}
