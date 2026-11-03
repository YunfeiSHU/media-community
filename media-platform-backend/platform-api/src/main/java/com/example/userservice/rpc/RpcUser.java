package com.example.userservice.rpc;

import java.io.Serializable;

/**
 * 用户 RPC 传输对象（auth-service 与 user-service 共用的唯一一份）。
 *
 * <p>不引用 {@code com.example.userservice.entity.User}：实体 → DTO 的转换留在
 * provider 内部（{@code UserDubboServiceImpl}）。
 */
public class RpcUser implements Serializable {

    private static final long serialVersionUID = 1L;

    private String uid;
    private Integer role;

    public RpcUser() {
    }

    public RpcUser(String uid, Integer role) {
        this.uid = uid;
        this.role = role;
    }

    public String getUid() { return uid; }

    public void setUid(String uid) { this.uid = uid; }

    public Integer getRole() { return role; }

    public void setRole(Integer role) { this.role = role; }
}
