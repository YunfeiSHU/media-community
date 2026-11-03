package com.example.product.api.dto;

import java.io.Serial;
import java.io.Serializable;
import java.time.LocalDateTime;
import lombok.Data;

/**
 * 商品 RPC 传输对象（provider 与 consumer 共用的唯一一份）。
 *
 * <p>本类<b>不得</b>引用 {@code com.example.product.domain.*} 实体：DTO 一旦依赖实体，
 * 消费方就不得不复制实体的字段语义，而 provider 改动实体时消费方毫无察觉。
 * 实体 → DTO 的转换留在 provider 内部（{@code ProductRpcServiceImpl}）。
 */
@Data
public class ProductDTO implements Serializable {

    @Serial
    private static final long serialVersionUID = 1L;

    /** 商品业务编号 */
    private String productId;

    /** 创建者UID */
    private String uid;

    private String name;

    private String description;

    private String coverUrl;

    /** 商品类型 1-实物 2-虚拟 */
    private Integer productType;

    /** 商品状态 0-下架 1-上架 2-已删除 */
    private Integer status;

    private LocalDateTime createdAt;
}
