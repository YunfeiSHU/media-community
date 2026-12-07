package com.example.gatewayservice.filter;

import java.math.BigInteger;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.security.Key;
import java.security.KeyFactory;
import java.security.PublicKey;
import java.security.spec.RSAPublicKeySpec;
import java.security.spec.X509EncodedKeySpec;
import java.time.Duration;
import java.time.Instant;
import java.util.Base64;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

import org.springframework.util.StringUtils;

import com.example.gatewayservice.config.GatewayAuthProperties;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;

import io.jsonwebtoken.JwsHeader;
import io.jsonwebtoken.LocatorAdapter;
import io.jsonwebtoken.security.Keys;

/**
 * 支持 HS256 对称密钥与 RS256 JWKS 公钥集合的双模 JWT 验签密钥定位器。
 *
 * <p>严格按 token 头部 {@code alg} 选择对应的密钥类型，拒绝 {@code alg=none}
 * 及跨算法混淆攻击。
 */
final class JwtVerificationKeyLocator extends LocatorAdapter<Key> {

    private static final ObjectMapper OBJECT_MAPPER = new ObjectMapper();
    private static final Duration HTTP_TIMEOUT = Duration.ofSeconds(3);
    private static final long UNKNOWN_KID_COOLDOWN_SEC = 10;

    private final GatewayAuthProperties.Jwt jwtConfig;
    private final HttpClient httpClient;

    private volatile Map<String, PublicKey> cachedKeys = Collections.emptyMap();
    private volatile Instant lastFetchedAt = Instant.EPOCH;

    JwtVerificationKeyLocator(GatewayAuthProperties.Jwt jwtConfig) {
        this.jwtConfig = jwtConfig;
        this.httpClient = HttpClient.newBuilder().connectTimeout(HTTP_TIMEOUT).build();
    }

    @Override
    protected Key locate(JwsHeader header) {
        String alg = header.getAlgorithm();
        if (!StringUtils.hasText(alg) || "none".equalsIgnoreCase(alg)) {
            return null;
        }
        if (alg.startsWith("HS")) {
            String secret = jwtConfig.getSecret();
            if (!StringUtils.hasText(secret)) {
                return null;
            }
            return Keys.hmacShaKeyFor(secret.getBytes(StandardCharsets.UTF_8));
        }
        if (alg.startsWith("RS")) {
            return resolveRsaKey(header.getKeyId());
        }
        return null;
    }

    private PublicKey resolveRsaKey(String kid) {
        if (StringUtils.hasText(jwtConfig.getPublicKeyPem())) {
            PublicKey staticKey = parsePublicKeyPem(jwtConfig.getPublicKeyPem());
            if (staticKey != null) {
                return staticKey;
            }
        }
        if (!StringUtils.hasText(jwtConfig.getJwksUri())) {
            return null;
        }

        Map<String, PublicKey> keys = getOrRefreshJwks(kid);
        if (keys.isEmpty()) {
            return null;
        }
        if (StringUtils.hasText(kid) && keys.containsKey(kid)) {
            return keys.get(kid);
        }
        return !StringUtils.hasText(kid) ? keys.values().iterator().next() : null;
    }

    private Map<String, PublicKey> getOrRefreshJwks(String kid) {
        Instant now = Instant.now();
        long ttlSec = Math.max(30, jwtConfig.getJwksRefreshSeconds());
        Map<String, PublicKey> current = cachedKeys;
        boolean expired = Duration.between(lastFetchedAt, now).getSeconds() >= ttlSec;
        boolean missingKid = StringUtils.hasText(kid) && !current.containsKey(kid)
                && Duration.between(lastFetchedAt, now).getSeconds() >= UNKNOWN_KID_COOLDOWN_SEC;

        if (!expired && !missingKid && !current.isEmpty()) {
            return current;
        }

        synchronized (this) {
            now = Instant.now();
            current = cachedKeys;
            expired = Duration.between(lastFetchedAt, now).getSeconds() >= ttlSec;
            missingKid = StringUtils.hasText(kid) && !current.containsKey(kid)
                    && Duration.between(lastFetchedAt, now).getSeconds() >= UNKNOWN_KID_COOLDOWN_SEC;
            if (!expired && !missingKid && !current.isEmpty()) {
                return current;
            }
            lastFetchedAt = now;
            Map<String, PublicKey> fetched = fetchJwks(jwtConfig.getJwksUri());
            if (!fetched.isEmpty()) {
                cachedKeys = fetched;
                return fetched;
            }
            return current;
        }
    }

    private Map<String, PublicKey> fetchJwks(String jwksUri) {
        try {
            HttpRequest request = HttpRequest.newBuilder(URI.create(jwksUri))
                    .timeout(HTTP_TIMEOUT)
                    .GET()
                    .build();
            HttpResponse<String> response = httpClient.send(request, HttpResponse.BodyHandlers.ofString(StandardCharsets.UTF_8));
            if (response.statusCode() < 200 || response.statusCode() >= 300) {
                return Collections.emptyMap();
            }
            JsonNode root = OBJECT_MAPPER.readTree(response.body());
            JsonNode keysNode = root.get("keys");
            if (keysNode == null || !keysNode.isArray()) {
                return Collections.emptyMap();
            }
            KeyFactory kf = KeyFactory.getInstance("RSA");
            Map<String, PublicKey> result = new HashMap<>();
            for (JsonNode item : keysNode) {
                if (!"RSA".equalsIgnoreCase(item.path("kty").asText())) {
                    continue;
                }
                String n = item.path("n").asText("");
                String e = item.path("e").asText("");
                if (n.isEmpty() || e.isEmpty()) {
                    continue;
                }
                BigInteger modulus = new BigInteger(1, Base64.getUrlDecoder().decode(n));
                BigInteger exponent = new BigInteger(1, Base64.getUrlDecoder().decode(e));
                PublicKey pub = kf.generatePublic(new RSAPublicKeySpec(modulus, exponent));
                String kid = item.path("kid").asText("default");
                result.put(kid, pub);
            }
            return Collections.unmodifiableMap(result);
        } catch (Exception ex) {
            return Collections.emptyMap();
        }
    }

    private static PublicKey parsePublicKeyPem(String pem) {
        try {
            String normalized = pem
                    .replaceAll("-----BEGIN [A-Z0-9 ]+-----", "")
                    .replaceAll("-----END [A-Z0-9 ]+-----", "")
                    .replace("\\n", "")
                    .replaceAll("\\s+", "");
            byte[] der = Base64.getDecoder().decode(normalized);
            return KeyFactory.getInstance("RSA").generatePublic(new X509EncodedKeySpec(der));
        } catch (Exception ex) {
            return null;
        }
    }
}
