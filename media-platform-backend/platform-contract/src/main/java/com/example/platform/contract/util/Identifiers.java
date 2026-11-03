package com.example.platform.contract.util;

import java.util.regex.Pattern;

/**
 * 标识符工具：HTTP 路径里的 {@code {id}} 既可能是表内主键，也可能是业务编号。
 *
 * <p>纯数字按内部主键（{@code BIGINT}）处理，其余按业务编号（{@code VARCHAR(32)}）处理。
 * 这段判断以前在 product / order 各有一份，现在只有这一份。
 */
public final class Identifiers {

    private static final Pattern SNOWFLAKE_LIKE_NUMBER = Pattern.compile("^\\d{1,19}$");

    private Identifiers() {
    }

    public static boolean isInternalId(String rawId) {
        return rawId != null && SNOWFLAKE_LIKE_NUMBER.matcher(rawId).matches();
    }

    public static Long parseInternalId(String rawId) {
        return isInternalId(rawId) ? Long.valueOf(rawId) : null;
    }
}
