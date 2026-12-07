package com.example.platform.contract;

import java.util.List;

/**
 * 统一分页结构：{@code {items,total,page,pageSize}}（与 Go 侧一致）。
 *
 * <p>历史包袱：order-service 曾有 {@code PageVO}（{@code {page,size,total,list}}），
 * 新接口一律用本类型，避免前端为两种分页各写一套 adapter。
 */
public record PageResult<T>(List<T> items, long total, int page, int pageSize) {

    public static <T> PageResult<T> of(List<T> items, long total, int page, int pageSize) {
        return new PageResult<>(items, total, page, pageSize);
    }

    public static <T> PageResult<T> empty(int page, int pageSize) {
        return new PageResult<>(List.of(), 0L, page, pageSize);
    }
}
