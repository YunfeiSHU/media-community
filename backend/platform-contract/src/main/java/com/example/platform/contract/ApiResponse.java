package com.example.platform.contract;

/**
 * 统一响应信封：{@code {"code":0,"message":"success","data":{}}}。
 *
 * <p>Java 与 Go 两侧必须字节级一致（见 docs/契约约定.md §5.1）；
 * 前端 adapter 之所以存在，正是因为历史上这里没有共享。
 *
 * @param code    0 表示成功，其它为 {@link ErrorCoded#code()}
 * @param message 描述信息
 * @param data    业务数据，失败时为 null
 */
public record ApiResponse<T>(int code, String message, T data) {

    public static <T> ApiResponse<T> success(T data) {
        return new ApiResponse<>(0, "success", data);
    }

    public static ApiResponse<Void> success() {
        return new ApiResponse<>(0, "success", null);
    }

    public static <T> ApiResponse<T> failure(int code, String message) {
        return new ApiResponse<>(code, message, null);
    }

    public static <T> ApiResponse<T> failure(ErrorCoded errorCode) {
        return new ApiResponse<>(errorCode.code(), errorCode.message(), null);
    }
}
