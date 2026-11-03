package com.example.platform.web;

import com.example.platform.contract.BizException;
import com.example.platform.contract.ErrorCode;
import com.example.platform.contract.IdentityHeaders;
import jakarta.servlet.http.HttpServletRequest;

/**
 * 当前登录用户上下文：只从网关注入的身份头解析，服务本身不解析 JWT。
 *
 * <p>头名、角色名、uid 长度上限都来自 {@link IdentityHeaders}，四个服务共用同一份，
 * 不再各自维护一套（历史上 product 会校验 uid 长度、其余三个服务不会）。
 */
public final class CurrentUser {

    private CurrentUser() {
    }

    /**
     * 获取当前用户 uid。
     *
     * @throws BizException 缺少身份头（40101）或 uid 超长（40001）
     */
    public static String uid(HttpServletRequest request) {
        return requireUid(request.getHeader(IdentityHeaders.USER_ID));
    }

    /**
     * 获取当前用户角色。
     *
     * <p>唯一来源是网关注入的 {@code X-User-Role}（值 = JWT 的 {@code role} claim）；
     * 服务不解析 JWT，也不接受请求体 / 查询参数 / 其它头里自报的角色。
     *
     * @return 角色名；未注入时返回 {@code null}
     */
    public static String role(HttpServletRequest request) {
        String value = request.getHeader(IdentityHeaders.USER_ROLE);
        return value == null || value.isBlank() ? null : value.trim();
    }

    /**
     * 断言当前用户具备指定角色（忽略大小写）。
     *
     * @throws BizException 缺少身份头（40101）或角色不匹配（40301）
     */
    public static void requireRole(HttpServletRequest request, String expectedRole) {
        uid(request);
        String role = role(request);
        if (role == null || !role.equalsIgnoreCase(expectedRole)) {
            throw new BizException(ErrorCode.FORBIDDEN, "需要" + expectedRole + "权限");
        }
    }

    /**
     * 断言当前用户具备管理员角色。
     *
     * @throws BizException 缺少身份头（40101）或角色不是 ADMIN（40301）
     */
    public static void requireAdmin(HttpServletRequest request) {
        requireRole(request, IdentityHeaders.ROLE_ADMIN);
    }

    /**
     * 校验并规整 uid（也供需要显式传入 uid 的调用方复用）。
     *
     * @throws BizException 为空（40101）或超长（40001）
     */
    public static String requireUid(String uid) {
        if (uid == null || uid.isBlank()) {
            throw new BizException(ErrorCode.UNAUTHORIZED, "缺少用户身份信息，请通过网关登录后访问");
        }
        String trimmed = uid.trim();
        if (trimmed.length() > IdentityHeaders.MAX_UID_LENGTH) {
            throw new BizException(ErrorCode.INVALID_PARAM, "用户标识长度不能超过" + IdentityHeaders.MAX_UID_LENGTH);
        }
        return trimmed;
    }
}
