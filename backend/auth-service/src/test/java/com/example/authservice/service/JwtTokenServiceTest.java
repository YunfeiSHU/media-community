package com.example.authservice.service;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.Collection;

import org.junit.jupiter.api.Test;

import io.jsonwebtoken.Claims;
import io.jsonwebtoken.ExpiredJwtException;

class JwtTokenServiceTest {

    private static final String SECRET = "01234567890123456789012345678901";

    @Test
    void generateAccessTokenShouldIncludeCoreClaims() {
        JwtTokenService service = new JwtTokenService(SECRET);

        String token = service.generateAccessToken("uid-100", "jti-100", 0, 1800);
        Claims claims = service.parseAndValidate(token);

        assertEquals("auth-service", claims.getIssuer());
        assertEquals("uid-100", claims.getSubject());
        assertTrue(containsAudience(claims.getAudience(), "api"));
        assertEquals("jti-100", claims.getId());
        assertEquals("ADMIN", claims.get("role"));
        assertNotNull(claims.getIssuedAt());
        assertNotNull(claims.getExpiration());
    }

    @Test
    void generateAccessTokenShouldDefaultJtiWhenMissing() {
        JwtTokenService service = new JwtTokenService(SECRET);

        String token = service.generateAccessToken("uid-100", 1800);
        Claims claims = service.parseAndValidate(token);

        assertEquals("uid-100", claims.getSubject());
        assertNotNull(claims.getId());
        assertTrue(containsAudience(claims.getAudience(), "api"));
    }

    @Test
    void parseAndValidateShouldRejectExpiredToken() {
        JwtTokenService service = new JwtTokenService(SECRET);

        String token = service.generateAccessToken("uid-100", 0);

        assertThrows(ExpiredJwtException.class, () -> service.parseAndValidate(token));
    }

    @Test
    void rs256ModeShouldSignAndExposeValidJwks() {
        JwtTokenService service = new JwtTokenService(SECRET, "RS256", "kid-test-1", "", "");

        String token = service.generateAccessToken("uid-200", "jti-200", 1, 1800);
        Claims claims = service.parseAndValidate(token);

        assertEquals("uid-200", claims.getSubject());
        assertEquals("jti-200", claims.getId());
        assertEquals("user", claims.get("role"));

        var jwks = service.getJwkSet();
        @SuppressWarnings("unchecked")
        var keys = (java.util.List<java.util.Map<String, Object>>) jwks.get("keys");
        assertEquals(1, keys.size());
        assertEquals("RSA", keys.get(0).get("kty"));
        assertEquals("RS256", keys.get(0).get("alg"));
        assertEquals("kid-test-1", keys.get(0).get("kid"));
        assertNotNull(keys.get(0).get("n"));
        assertNotNull(keys.get(0).get("e"));
    }

    private static boolean containsAudience(Object audience, String expected) {
        if (audience instanceof Collection<?> collection) {
            return collection.contains(expected);
        }
        return expected.equals(audience);
    }
}