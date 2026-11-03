package com.example.platform.contract;

/**
 * 网关注入的身份头约定：服务只信任这两个头，自己<b>不解析</b> JWT。
 *
 * <p>JWT 校验在 gateway-service 完成：校验通过后网关把 {@code sub}（uid）与 {@code role}
 * 分别写入 {@link #USER_ID} / {@link #USER_ROLE}；白名单路径会先删掉这两个头，
 * 防止客户端自带伪造值透传。早期非标准的 {@code uid} 头已废弃，网关只删除不写入。
 *
 * <p>前提是"请求确实来自网关"：绕过网关直连服务端口仍可伪造身份，生产必须在网络层禁止直连。
 */
public final class IdentityHeaders {

    /** 网关注入的用户标识头（值 = JWT 的 sub） */
    public static final String USER_ID = "X-User-Id";

    /** 网关注入的角色头（值 = JWT 的 role claim） */
    public static final String USER_ROLE = "X-User-Role";

    /** 管理员角色名，与 auth-service 签发 token 时写入的 role claim 取值一致 */
    public static final String ROLE_ADMIN = "ADMIN";

    /** 与各库 uid 字段长度（VARCHAR(32)）保持一致 */
    public static final int MAX_UID_LENGTH = 32;

    private IdentityHeaders() {
    }
}
