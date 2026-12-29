package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
)

const (
	defaultDevJWTSecret = "local_dev_jwt_secret"
	minProdJWTSecretLen = 32
)

type bffAuthConfig struct {
	JWTSecret    string
	OptionalAuth bool
}

func isBffNonLocalEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

func envBoolTrue(key string) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "1" || raw == "true" {
		return true
	}
	parsed, err := strconv.ParseBool(raw)
	return err == nil && parsed
}

// loadBffAuthConfigFromEnv enforces fail-fast JWT authentication in non-local
// environments while keeping zero-friction optional auth for local development.
func loadBffAuthConfigFromEnv() (bffAuthConfig, error) {
	nonLocal := isBffNonLocalEnv()
	requireAuth := nonLocal || envBoolTrue("BFF_REQUIRE_AUTH")
	secret := strings.TrimSpace(os.Getenv("JWT_SECRET"))

	if nonLocal {
		if envBoolTrue("BFF_ALLOW_OPTIONAL_AUTH") {
			log.Printf("bff-web: BFF_ALLOW_OPTIONAL_AUTH is ignored in non-local mode")
		}
		if secret == "" || secret == defaultDevJWTSecret || len(secret) < minProdJWTSecretLen {
			return bffAuthConfig{}, fmt.Errorf(
				"bff-web: JWT_SECRET must be set to a strong secret (>= %d chars, non-default) in non-local mode (APP_ENV=%s)",
				minProdJWTSecretLen, strings.TrimSpace(os.Getenv("APP_ENV")),
			)
		}
		return bffAuthConfig{
			JWTSecret:    secret,
			OptionalAuth: false,
		}, nil
	}

	if requireAuth {
		if secret == "" || secret == defaultDevJWTSecret || len(secret) < minProdJWTSecretLen {
			return bffAuthConfig{}, fmt.Errorf(
				"bff-web: JWT_SECRET must be set to a strong secret (>= %d chars, non-default) when BFF_REQUIRE_AUTH is enabled",
				minProdJWTSecretLen,
			)
		}
		return bffAuthConfig{
			JWTSecret:    secret,
			OptionalAuth: false,
		}, nil
	}

	if secret == "" {
		secret = defaultDevJWTSecret
		log.Printf("bff-web WARNING: using local default JWT_SECRET with optionalAuth=true (local dev only)")
	}
	return bffAuthConfig{
		JWTSecret:    secret,
		OptionalAuth: true,
	}, nil
}
