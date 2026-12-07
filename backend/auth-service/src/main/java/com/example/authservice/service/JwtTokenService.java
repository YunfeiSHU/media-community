package com.example.authservice.service;

import java.math.BigInteger;
import java.nio.charset.StandardCharsets;
import java.security.Key;
import java.security.KeyFactory;
import java.security.KeyPair;
import java.security.KeyPairGenerator;
import java.security.PrivateKey;
import java.security.PublicKey;
import java.security.interfaces.RSAPublicKey;
import java.security.spec.PKCS8EncodedKeySpec;
import java.security.spec.X509EncodedKeySpec;
import java.time.Instant;
import java.util.Base64;
import java.util.Date;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;

import javax.crypto.SecretKey;

import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Service;

import io.jsonwebtoken.Claims;
import io.jsonwebtoken.JwsHeader;
import io.jsonwebtoken.Jwts;
import io.jsonwebtoken.LocatorAdapter;
import io.jsonwebtoken.security.Keys;

@Service
public class JwtTokenService {

    private static final String ISSUER = "auth-service";
    private static final String AUDIENCE = "api";

    /**
     * 角色所在的 claim 名。
     *
     * <p>必须与网关 {@code gateway.auth.jwt.role-claim}（默认 {@code role}）保持一致；
     * 网关校验 token 后会把该 claim 写入下游请求头 {@code X-User-Role}。
     */
    private static final String ROLE_CLAIM = "role";

    /** 管理员角色名，网关与下游服务均按此值判定 ADMIN */
    private static final String ADMIN_ROLE_NAME = "ADMIN";

    /** 普通用户角色名 */
    private static final String USER_ROLE_NAME = "user";

    private final SecretKey hmacKey;
    private final KeyPair rsaKeyPair;
    private final String algorithm;
    private final String keyId;

    public JwtTokenService(String secret) {
        this(secret, "HS256", "auth-rsa-1", "", "");
    }

    @Autowired
    public JwtTokenService(
            @Value("${auth.jwt.secret}") String secret,
            @Value("${auth.jwt.algorithm:HS256}") String algorithm,
            @Value("${auth.jwt.key-id:auth-rsa-1}") String keyId,
            @Value("${auth.jwt.rsa-private-key-pem:}") String privateKeyPem,
            @Value("${auth.jwt.rsa-public-key-pem:}") String publicKeyPem) {
        this.hmacKey = Keys.hmacShaKeyFor(secret.getBytes(StandardCharsets.UTF_8));
        this.algorithm = algorithm == null || algorithm.isBlank() ? "HS256" : algorithm.trim().toUpperCase();
        this.keyId = keyId == null || keyId.isBlank() ? "auth-rsa-1" : keyId.trim();
        this.rsaKeyPair = initRsaKeyPair(privateKeyPem, publicKeyPem);
    }

    public String generateAccessToken(String uid, long expiresInSeconds) {
        return generateAccessToken(uid, null, expiresInSeconds);
    }

    public String generateAccessToken(String uid, String jti, long expiresInSeconds) {
        return generateAccessToken(uid, jti, null, expiresInSeconds);
    }

    public String generateAccessToken(String uid, String jti, Integer roleCode, long expiresInSeconds) {
        Instant now = Instant.now();
        var builder = Jwts.builder()
                .issuer(ISSUER)
                .subject(uid)
                .audience().add(AUDIENCE).and()
                .id(jti != null ? jti : UUID.randomUUID().toString())
                .issuedAt(Date.from(now))
                .expiration(Date.from(now.plusSeconds(expiresInSeconds)));
        if (roleCode != null) {
            builder.claim(ROLE_CLAIM, roleCode == 0 ? ADMIN_ROLE_NAME : USER_ROLE_NAME);
        }
        if ("RS256".equals(algorithm)) {
            return builder
                    .header().keyId(keyId).and()
                    .signWith(rsaKeyPair.getPrivate(), Jwts.SIG.RS256)
                    .compact();
        }
        return builder.signWith(hmacKey).compact();
    }

    public Claims parseAndValidate(String token) {
        return Jwts.parser()
                .keyLocator(new LocatorAdapter<Key>() {
                    @Override
                    protected Key locate(JwsHeader header) {
                        String alg = header.getAlgorithm();
                        if (alg != null && alg.startsWith("RS")) {
                            return rsaKeyPair.getPublic();
                        }
                        return hmacKey;
                    }
                })
                .build()
                .parseSignedClaims(token)
                .getPayload();
    }

    /** 导出符合 RFC 7517 的 JWK Set，供网关与边缘节点无状态验签 */
    public Map<String, Object> getJwkSet() {
        RSAPublicKey pub = (RSAPublicKey) rsaKeyPair.getPublic();
        Map<String, Object> jwk = new LinkedHashMap<>();
        jwk.put("kty", "RSA");
        jwk.put("use", "sig");
        jwk.put("alg", "RS256");
        jwk.put("kid", keyId);
        jwk.put("n", encodeUnsignedBase64Url(pub.getModulus()));
        jwk.put("e", encodeUnsignedBase64Url(pub.getPublicExponent()));
        return Map.of("keys", List.of(jwk));
    }

    public String getAlgorithm() {
        return algorithm;
    }

    private static KeyPair initRsaKeyPair(String privateKeyPem, String publicKeyPem) {
        try {
            if (privateKeyPem != null && !privateKeyPem.isBlank()
                    && publicKeyPem != null && !publicKeyPem.isBlank()) {
                KeyFactory kf = KeyFactory.getInstance("RSA");
                PrivateKey priv = kf.generatePrivate(new PKCS8EncodedKeySpec(decodePem(privateKeyPem)));
                PublicKey pub = kf.generatePublic(new X509EncodedKeySpec(decodePem(publicKeyPem)));
                return new KeyPair(pub, priv);
            }
            KeyPairGenerator generator = KeyPairGenerator.getInstance("RSA");
            generator.initialize(2048);
            return generator.generateKeyPair();
        } catch (Exception ex) {
            throw new IllegalStateException("初始化 RSA 密钥对失败", ex);
        }
    }

    private static byte[] decodePem(String pem) {
        String normalized = pem
                .replaceAll("-----BEGIN [A-Z0-9 ]+-----", "")
                .replaceAll("-----END [A-Z0-9 ]+-----", "")
                .replace("\\n", "")
                .replaceAll("\\s+", "");
        return Base64.getDecoder().decode(normalized);
    }

    private static String encodeUnsignedBase64Url(BigInteger value) {
        byte[] bytes = value.toByteArray();
        if (bytes.length > 1 && bytes[0] == 0) {
            byte[] stripped = new byte[bytes.length - 1];
            System.arraycopy(bytes, 1, stripped, 0, stripped.length);
            bytes = stripped;
        }
        return Base64.getUrlEncoder().withoutPadding().encodeToString(bytes);
    }
}
