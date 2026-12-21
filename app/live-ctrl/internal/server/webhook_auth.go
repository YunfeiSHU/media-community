package server

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/media/srs"
)

const (
	maxWebhookBodyBytes = 1 << 20
	liveKitWebhookPath  = "/v1/hooks/livekit"
)

var errWebhookBodyTooLarge = errors.New("webhook body too large")

// WebhookAuthConfig configures source authentication for internal SRS and
// LiveKit webhook endpoints.
type WebhookAuthConfig struct {
	SRSHookSecret         string
	LiveKitAPIKey         string
	LiveKitAPISecret      string
	AllowInsecureWebhooks bool
}

// WebhookAuth is an alias for WebhookAuthConfig kept for concise configuration.
type WebhookAuth = WebhookAuthConfig

func isSRSPublishPath(path string) bool {
	switch path {
	case "/v1/hooks/srs/publish", "/v1/hooks/srs/unpublish", "/v1/hooks/srs/dvr":
		return true
	default:
		return false
	}
}

// WebhookAuthFilter validates SRS and LiveKit webhook source signatures before
// Kratos binds the request body. The original body is buffered (up to 1 MiB)
// and restored so downstream HTTP binding continues to work unchanged.
func WebhookAuthFilter(cfg WebhookAuthConfig) kratoshttp.FilterFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			isSRS := isSRSPublishPath(path)
			isLiveKit := path == liveKitWebhookPath
			if !isSRS && !isLiveKit {
				next.ServeHTTP(w, r)
				return
			}

			body, err := readAndRestoreWebhookBody(r)
			if err != nil {
				if errors.Is(err, errWebhookBodyTooLarge) {
					writeWebhookBodyTooLarge(w)
					return
				}
				if isSRS {
					writeWebhookUnauthorized(w, "unauthorized srs webhook")
				} else {
					writeWebhookUnauthorized(w, "unauthorized livekit webhook")
				}
				return
			}

			if isSRS {
				if !authorizeSRSWebhook(cfg, r, body) {
					writeWebhookUnauthorized(w, "unauthorized srs webhook")
					return
				}
			} else if !authorizeLiveKitWebhook(cfg, r, body) {
				writeWebhookUnauthorized(w, "unauthorized livekit webhook")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func readAndRestoreWebhookBody(r *http.Request) ([]byte, error) {
	if r.ContentLength > maxWebhookBodyBytes {
		return nil, errWebhookBodyTooLarge
	}
	if r.Body == nil {
		r.Body = io.NopCloser(bytes.NewReader(nil))
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes+1))
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(body) > maxWebhookBodyBytes {
		return nil, errWebhookBodyTooLarge
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return body, nil
}

func authorizeSRSWebhook(cfg WebhookAuthConfig, r *http.Request, body []byte) bool {
	if cfg.SRSHookSecret == "" {
		if cfg.AllowInsecureWebhooks {
			log.Printf("live-ctrl webhook WARNING: SRS_HOOK_SECRET is empty; allowing unauthenticated SRS webhook path=%s because LIVE_WEBHOOK_INSECURE is enabled", r.URL.Path)
			return true
		}
		return false
	}
	signature := strings.TrimSpace(r.Header.Get("X-Srs-Hook-Signature"))
	if signature == "" {
		signature = strings.TrimSpace(r.Header.Get("X-Webhook-Signature"))
	}
	if signature != "" {
		return srs.VerifyWebhookHMAC(cfg.SRSHookSecret, body, signature)
	}
	query := r.URL.Query()
	token := strings.TrimSpace(query.Get("hook_secret"))
	if token == "" {
		token = strings.TrimSpace(query.Get("token"))
	}
	if token != "" {
		return srs.VerifyWebhookToken(cfg.SRSHookSecret, token)
	}
	return false
}

func authorizeLiveKitWebhook(cfg WebhookAuthConfig, r *http.Request, body []byte) bool {
	if cfg.LiveKitAPISecret == "" {
		if cfg.AllowInsecureWebhooks {
			log.Printf("live-ctrl webhook WARNING: LIVEKIT_API_SECRET is empty; allowing unauthenticated LiveKit webhook path=%s because LIVE_WEBHOOK_INSECURE is enabled", r.URL.Path)
			return true
		}
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	token := auth
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		token = strings.TrimSpace(auth[7:])
	}
	if token == "" {
		return false
	}
	return livekit.VerifyWebhookTokenWithIssuer(cfg.LiveKitAPIKey, cfg.LiveKitAPISecret, token, body) == nil
}

func writeWebhookUnauthorized(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"code":401,"message":"` + message + `"}`))
}

func writeWebhookBodyTooLarge(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_, _ = w.Write([]byte(`{"code":413,"message":"webhook body too large"}`))
}
