package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

func isDrmNonLocalEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

// validateDrmConfigFromEnv enforces production fail-fast gates so non-local
// deployments never silently run deterministic local KMS simulation.
func validateDrmConfigFromEnv() error {
	nonLocal := isDrmNonLocalEnv()
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("DRM_KMS_MODE")))
	if mode == "" {
		if nonLocal {
			mode = "real"
		} else {
			mode = "local"
		}
	}

	switch mode {
	case "local":
		if nonLocal {
			return fmt.Errorf(
				"drm-license: DRM_KMS_MODE=local is forbidden in non-local mode (APP_ENV=%s); configure DRM_KMS_MODE=real and DRM_KMS_PROXY_URL",
				strings.TrimSpace(os.Getenv("APP_ENV")),
			)
		}
		return nil
	case "real":
		proxyURL := strings.TrimSpace(os.Getenv("DRM_KMS_PROXY_URL"))
		if proxyURL == "" {
			return fmt.Errorf("drm-license: DRM_KMS_PROXY_URL is required when DRM_KMS_MODE=real")
		}
		parsed, err := url.Parse(proxyURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("drm-license: invalid DRM_KMS_PROXY_URL %q (expected http/https URL)", proxyURL)
		}
		return nil
	default:
		return fmt.Errorf("drm-license: invalid DRM_KMS_MODE %q (expected local or real)", mode)
	}
}
