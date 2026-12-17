package data

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/pkg/cdn"
	"github.com/media-project/media-project/pkg/config"
)

const (
	providersConfigEnv = "GSLB_PROVIDERS_JSON"
	signersConfigEnv   = "GSLB_CDN_SIGNERS"
)

type defaultSignerDefinition struct {
	name string
	typ  string
}

func defaultProviderConfig() biz.ProvidersConfig {
	return biz.ProvidersConfig{
		Providers: []biz.ProviderConfig{
			{
				Name:           "aliyun",
				Type:           "A",
				Domain:         "aliyun-cdn.test",
				Weight:         100,
				Regions:        []string{"cn-east", "cn-north"},
				ISPs:           []string{"telecom", "unicom"},
				RegionWeights:  map[string]float64{"cn-east": 1.2},
				ISPWeights:     map[string]float64{"telecom": 1.1},
				HEVCPathSuffix: "_hevc",
				TTLSeconds:     biz.DefaultSignTTLSeconds,
			},
			{
				Name:           "tencent",
				Type:           "C",
				Domain:         "tencent-cdn.test",
				Weight:         85,
				Regions:        []string{"cn-south", "cn-east"},
				ISPs:           []string{"mobile", "telecom"},
				HEVCQueryParam: "codec=h265",
				TTLSeconds:     biz.DefaultSignTTLSeconds,
			},
			{
				Name:           "wangsu",
				Type:           "C",
				Domain:         "wangsu-cdn.test",
				Weight:         70,
				Regions:        []string{"cn-south", "cn-east"},
				ISPs:           []string{"unicom", "mobile"},
				HEVCPathSuffix: "_hevc",
				HEVCQueryParam: "codec=h265",
				TTLSeconds:     biz.DefaultSignTTLSeconds,
			},
		},
	}
}

func defaultSignerDefinitions() []defaultSignerDefinition {
	cfg := defaultProviderConfig()
	if envJSON := strings.TrimSpace(os.Getenv(providersConfigEnv)); envJSON != "" {
		if parsed, err := biz.ParseProvidersConfig([]byte(envJSON)); err == nil {
			cfg = *parsed
		}
	}
	defs := make([]defaultSignerDefinition, 0, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		defs = append(defs, defaultSignerDefinition{
			name: provider.Name,
			typ:  provider.Type,
		})
	}
	return defs
}

type signerEnvSpec struct {
	Type    string `json:"type"`
	AuthKey string `json:"auth_key"`
	Salt    string `json:"salt,omitempty"`
}

// NewSignerRegistry builds the CDN signer registry from injected configuration.
// Keys come from GSLB_CDN_SIGNERS (JSON map provider -> {type,auth_key,salt}) or
// per-provider GSLB_CDN_KEY_<PROVIDER>/GSLB_CDN_SALT_<PROVIDER>. Missing keys
// fall back to an ephemeral process-local random key for local development;
// no production secrets or single CDN domain are hard-coded.
func NewSignerRegistry() (*cdn.Registry, error) {
	registry := cdn.NewRegistry()
	if raw := strings.TrimSpace(os.Getenv(signersConfigEnv)); raw != "" {
		var specs map[string]signerEnvSpec
		if err := json.Unmarshal([]byte(raw), &specs); err != nil {
			return nil, fmt.Errorf("gslb: decode %s: %w", signersConfigEnv, err)
		}
		if len(specs) == 0 {
			return nil, fmt.Errorf("gslb: %s must define at least one signer", signersConfigEnv)
		}
		for name, spec := range specs {
			signer, err := buildSigner(name, spec.Type, spec.AuthKey, spec.Salt)
			if err != nil {
				return nil, err
			}
			if err := registry.Register(name, signer); err != nil {
				return nil, err
			}
		}
		return registry, nil
	}

	for _, def := range defaultSignerDefinitions() {
		envSuffix := strings.ToUpper(def.name)
		authKey := strings.TrimSpace(os.Getenv("GSLB_CDN_KEY_" + envSuffix))
		if authKey == "" {
			ephemeral, err := generateEphemeralKey()
			if err != nil {
				return nil, fmt.Errorf("gslb: generate ephemeral key for provider %q: %w", def.name, err)
			}
			authKey = ephemeral
		}
		salt := os.Getenv("GSLB_CDN_SALT_" + envSuffix)
		signer, err := buildSigner(def.name, def.typ, authKey, salt)
		if err != nil {
			return nil, err
		}
		if err := registry.Register(def.name, signer); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

func buildSigner(provider, signerType, authKey, salt string) (cdn.Signer, error) {
	cfg := cdn.SignerConfig{AuthKey: authKey, Salt: salt}
	switch strings.ToUpper(strings.TrimSpace(signerType)) {
	case "A":
		signer, err := cdn.NewTypeASigner(cfg)
		if err != nil {
			return nil, fmt.Errorf("gslb: build Type-A signer for provider %q: %w", provider, err)
		}
		return signer, nil
	case "C":
		signer, err := cdn.NewTypeCSigner(cfg)
		if err != nil {
			return nil, fmt.Errorf("gslb: build Type-C signer for provider %q: %w", provider, err)
		}
		return signer, nil
	default:
		return nil, fmt.Errorf("gslb: provider %q has unsupported signer type %q", provider, signerType)
	}
}

func generateEphemeralKey() (string, error) {
	buf := make([]byte, 32)
	if _, err := cryptorand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// SeedInitialProviders publishes the initial gslb.providers snapshot into
// HotConfigStore when the key is not already present. GSLB_PROVIDERS_JSON can
// override the local multi-provider defaults.
func SeedInitialProviders(hotConfig *config.HotConfigStore) error {
	if hotConfig == nil {
		return errors.New("gslb: hot config store is required")
	}
	if _, ok := hotConfig.Get(biz.ProvidersConfigKey); ok {
		return nil
	}
	var raw []byte
	if envJSON := strings.TrimSpace(os.Getenv(providersConfigEnv)); envJSON != "" {
		raw = []byte(envJSON)
	} else {
		encoded, err := json.Marshal(defaultProviderConfig())
		if err != nil {
			return fmt.Errorf("gslb: encode default providers config: %w", err)
		}
		raw = encoded
	}
	if _, err := biz.ParseProvidersConfig(raw); err != nil {
		return err
	}
	if err := hotConfig.Update(biz.ProvidersConfigKey, raw); err != nil {
		return fmt.Errorf("gslb: seed %s: %w", biz.ProvidersConfigKey, err)
	}
	return nil
}

// MemoryGslbStore is a thread-safe in-memory HealthStateStore. It honours the
// architectural red line that gslb-cdn never touches a business database.
type MemoryGslbStore struct {
	mu     sync.RWMutex
	states map[string]biz.HealthEvent
	events []biz.HealthEvent
}

// NewGslbStore seeds the initial route table and constructs the health store.
func NewGslbStore(hotConfig *config.HotConfigStore) (*MemoryGslbStore, error) {
	if err := SeedInitialProviders(hotConfig); err != nil {
		return nil, err
	}
	return &MemoryGslbStore{
		states: make(map[string]biz.HealthEvent),
		events: make([]biz.HealthEvent, 0),
	}, nil
}

// RecordHealthEvent stores the latest state for provider/region and appends the
// event to the audit history used by operations/reviewers.
func (s *MemoryGslbStore) RecordHealthEvent(event biz.HealthEvent) {
	if s == nil {
		return
	}
	region := strings.TrimSpace(event.Region)
	if region == "" {
		region = "*"
	}
	event.Region = region

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states == nil {
		s.states = make(map[string]biz.HealthEvent)
	}
	s.states[healthKey(event.Provider, region)] = event
	s.events = append(s.events, event)
}

// GetHealthState returns the latest health event for provider/region.
func (s *MemoryGslbStore) GetHealthState(provider, region string) (biz.HealthEvent, bool) {
	if s == nil {
		return biz.HealthEvent{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	event, ok := s.states[healthKey(provider, region)]
	return event, ok
}

// ListHealthEvents returns a defensive copy of all recorded health events.
func (s *MemoryGslbStore) ListHealthEvents() []biz.HealthEvent {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]biz.HealthEvent(nil), s.events...)
}

func healthKey(provider, region string) string {
	return provider + "|" + region
}
