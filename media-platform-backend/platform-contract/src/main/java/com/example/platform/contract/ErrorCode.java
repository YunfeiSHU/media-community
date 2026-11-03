package com.example.platform.contract;

import org.springframework.http.HttpStatus;

/**
 * 全平台通用错误码（Java 服务与文档共用同一套编号）。
 *
 * <p><b>号段分配</b>见类末尾常量；各服务的域错误码必须落在自己的号段内，且<b>不得</b>再定义
 * 本枚举里已有的通用码——通用码重复定义正是之前 40401/40402/40403 三者同号异义的原因。
 *
 * <p>HTTP 状态与业务码分离：{@code 40001} 一律 400，{@code 40101} 一律 401，前端据此
 * 既能按 HTTP 分类处理，也能按 {@code code} 精确判断。
 */
public enum ErrorCode implements ErrorCoded {

    /** 业务处理失败（不细分原因时的兜底） */
    BUSINESS_ERROR(40000, "业务处理失败", HttpStatus.BAD_REQUEST),
    /** 请求参数 / 请求体不合法 */
    INVALID_PARAM(40001, "请求参数不合法", HttpStatus.BAD_REQUEST),
    /** 支付回调签名校验失败（4000x 属于通用请求错误段，语义由 order-service 使用） */
    INVALID_PAYMENT_SIGN(40002, "支付回调签名校验失败", HttpStatus.BAD_REQUEST),
    /** 未携带身份头或登录已过期 */
    UNAUTHORIZED(40101, "未登录或登录已过期", HttpStatus.UNAUTHORIZED),
    /** 已登录但无权操作该资源 */
    FORBIDDEN(40301, "没有操作权限", HttpStatus.FORBIDDEN),
    /** 唯一键冲突；重试或换参数可能成功，故与 409 状态搭配 */
    DUPLICATE_REQUEST(40909, "数据已存在，请勿重复提交", HttpStatus.CONFLICT),
    /** 触发限流 */
    TOO_MANY_REQUESTS(42901, "请求过于频繁", HttpStatus.TOO_MANY_REQUESTS),
    /** 网关令牌桶限流（全局 / 按 IP）；42900 只由网关产出，客户端可据此判断"该退避" */
    GATEWAY_RATE_LIMITED(42900, "请求过于频繁，请稍后重试", HttpStatus.TOO_MANY_REQUESTS),
    /** 未预期的服务端异常 */
    INTERNAL_ERROR(50000, "服务器内部错误", HttpStatus.INTERNAL_SERVER_ERROR),
    /** 跨服务 RPC 调用失败（下游不可用 / 超时） */
    RPC_INVOKE_FAILED(50001, "远程服务调用失败，请稍后重试", HttpStatus.SERVICE_UNAVAILABLE);

    /**
     * 号段分配表（写在代码里，比写在文档里更难被绕过）。
     *
     * <pre>
     * 40000–40099  通用请求错误（本枚举）
     * 401xx/403xx  认证 / 授权
     * 40401–40409  视频 / 上传会话（Go video-service 历史号段，保持不动）
     * 40410–40419  商品域
     * 40420–40429  订单域
     * 40430–40439  用户域
     * 40909        通用"重复提交"
     * 40910–40919  商品域冲突
     * 40920–40929  订单域冲突
     * 40930–40939  用户域冲突
     * 429xx        限流
     * 50000–50099  服务端错误
     * </pre>
     */
    public static final String SEGMENTS = "40410-40419 商品 / 40420-40429 订单 / 40430-40439 用户 / "
            + "40910-40919 商品 / 40920-40929 订单 / 40930-40939 用户";

    private final int code;
    private final String message;
    private final HttpStatus httpStatus;

    ErrorCode(int code, String message, HttpStatus httpStatus) {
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
