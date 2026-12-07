package com.example.authservice.controller;

import java.util.Map;

import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RestController;

import com.example.authservice.service.JwtTokenService;

/**
 * 暴露标准 JWKS 公钥集合端点，供 Spring Gateway 与 danmaku-edge 边缘节点本地验签。
 */
@RestController
public class JwksController {

    private final JwtTokenService jwtTokenService;

    public JwksController(JwtTokenService jwtTokenService) {
        this.jwtTokenService = jwtTokenService;
    }

    @GetMapping({"/.well-known/jwks.json", "/api/v1/auth/.well-known/jwks.json"})
    public Map<String, Object> jwks() {
        return jwtTokenService.getJwkSet();
    }
}
