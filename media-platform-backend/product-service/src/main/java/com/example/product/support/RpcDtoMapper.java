package com.example.product.support;

import com.example.product.api.dto.ProductDTO;
import com.example.product.api.dto.SkuDTO;
import com.example.product.api.dto.StockDTO;
import com.example.product.domain.entity.Inventory;
import com.example.product.domain.entity.Product;
import com.example.product.domain.entity.Sku;

/**
 * 实体 → RPC DTO 的转换，只存在于 provider 内部。
 *
 * <p>这些方法原本挂在 DTO 上（{@code ProductDTO.of(Product)} 等），导致共享的 {@code platform-api}
 * 反过来依赖 product 的实体包；移到 provider 后，DTO 就可以安全地被消费方复用。
 */
public final class RpcDtoMapper {

    private RpcDtoMapper() {
    }

    public static ProductDTO product(Product product) {
        ProductDTO dto = new ProductDTO();
        dto.setProductId(product.getProductId());
        dto.setUid(product.getUid());
        dto.setName(product.getName());
        dto.setDescription(product.getDescription());
        dto.setCoverUrl(product.getCoverUrl());
        dto.setProductType(product.getProductType());
        dto.setStatus(product.getStatus());
        dto.setCreatedAt(product.getCreatedAt());
        return dto;
    }

    public static SkuDTO sku(Sku sku, String productCode) {
        SkuDTO dto = new SkuDTO();
        dto.setSkuId(sku.getSkuId());
        dto.setProductId(productCode);
        dto.setName(sku.getName());
        dto.setPrice(sku.getPrice());
        dto.setStatus(sku.getStatus());
        dto.setCreatedAt(sku.getCreatedAt());
        return dto;
    }

    public static StockDTO stock(String skuId, Inventory inventory) {
        StockDTO dto = new StockDTO();
        dto.setSkuId(skuId);
        dto.setAvailableStock(inventory.getAvailableStock());
        dto.setLockedStock(inventory.getLockedStock());
        return dto;
    }
}
