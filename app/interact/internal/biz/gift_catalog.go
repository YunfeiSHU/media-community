package biz

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// GiftCatalogConfigKey is the HotConfigStore / Nacos key for runtime gift catalog pricing.
const GiftCatalogConfigKey = "interact.gift.catalog"

// GiftCatalogItem defines one server-authoritative gift SKU.
type GiftCatalogItem struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	PriceCents int64  `json:"price_cents"`
	Enabled    bool   `json:"enabled"`
}

// GiftCatalogSnapshot is an immutable versioned view of the server gift catalog.
type GiftCatalogSnapshot struct {
	Version int64
	Items   map[string]GiftCatalogItem
}

// Clone returns a deep copy of the catalog snapshot.
func (s GiftCatalogSnapshot) Clone() GiftCatalogSnapshot {
	cloned := make(map[string]GiftCatalogItem, len(s.Items))
	for k, v := range s.Items {
		cloned[k] = v
	}
	return GiftCatalogSnapshot{
		Version: s.Version,
		Items:   cloned,
	}
}

// DefaultGiftCatalog returns the authoritative baseline gift catalog aligned with the web portal.
func DefaultGiftCatalog() GiftCatalogSnapshot {
	defaults := []GiftCatalogItem{
		{ID: "heart", Name: "心动", PriceCents: 100, Enabled: true},
		{ID: "mic", Name: "麦克风", PriceCents: 1000, Enabled: true},
		{ID: "coins", Name: "金币", PriceCents: 2500, Enabled: true},
		{ID: "crown", Name: "皇冠", PriceCents: 5200, Enabled: true},
		{ID: "rocket", Name: "火箭", PriceCents: 18800, Enabled: true},
		{ID: "diamond", Name: "钻石", PriceCents: 52000, Enabled: true},
		{ID: "car", Name: "跑车", PriceCents: 131400, Enabled: true},
	}
	items := make(map[string]GiftCatalogItem, len(defaults))
	for _, item := range defaults {
		items[item.ID] = item
	}
	return GiftCatalogSnapshot{
		Version: 1,
		Items:   items,
	}
}

type giftCatalogItemPatch struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PriceCents int64  `json:"price_cents"`
	Enabled    *bool  `json:"enabled"`
}

type giftCatalogPayload struct {
	Version *int64                 `json:"version"`
	Items   []giftCatalogItemPatch `json:"items"`
	Prices  map[string]int64       `json:"prices"`
}

// ParseGiftCatalog parses and validates a JSON catalog update. Invalid payloads
// return an error so HotConfigStore rolls back without mutating live pricing.
func ParseGiftCatalog(raw []byte, current GiftCatalogSnapshot) (GiftCatalogSnapshot, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return current, errors.New("interact: gift catalog payload is empty")
	}
	var payload giftCatalogPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return current, fmt.Errorf("interact: decode gift catalog: %w", err)
	}
	if len(payload.Items) == 0 && len(payload.Prices) == 0 {
		return current, errors.New("interact: gift catalog must define items or prices")
	}

	nextVersion := current.Version + 1
	if payload.Version != nil {
		if *payload.Version <= 0 {
			return current, fmt.Errorf("interact: gift catalog version %d must be positive", *payload.Version)
		}
		if *payload.Version < current.Version {
			return current, fmt.Errorf("interact: gift catalog version %d regresses below %d", *payload.Version, current.Version)
		}
		nextVersion = *payload.Version
	}

	items := make(map[string]GiftCatalogItem)
	if len(payload.Items) > 0 {
		for _, entry := range payload.Items {
			id := strings.TrimSpace(entry.ID)
			if id == "" {
				return current, errors.New("interact: gift catalog item id is required")
			}
			if _, dup := items[id]; dup {
				return current, fmt.Errorf("interact: duplicate gift catalog id %q", id)
			}
			if entry.PriceCents < MinWalletAmountCents || entry.PriceCents > MaxWalletAmountCents {
				return current, fmt.Errorf("interact: gift %q price_cents %d out of range [%d,%d]",
					id, entry.PriceCents, MinWalletAmountCents, MaxWalletAmountCents)
			}
			enabled := true
			if entry.Enabled != nil {
				enabled = *entry.Enabled
			}
			items[id] = GiftCatalogItem{
				ID:         id,
				Name:       strings.TrimSpace(entry.Name),
				PriceCents: entry.PriceCents,
				Enabled:    enabled,
			}
		}
	} else {
		for k, v := range current.Items {
			items[k] = v
		}
		for rawID, price := range payload.Prices {
			id := strings.TrimSpace(rawID)
			if id == "" {
				return current, errors.New("interact: gift catalog price id is required")
			}
			if price < MinWalletAmountCents || price > MaxWalletAmountCents {
				return current, fmt.Errorf("interact: gift %q price_cents %d out of range [%d,%d]",
					id, price, MinWalletAmountCents, MaxWalletAmountCents)
			}
			existing := items[id]
			existing.ID = id
			existing.PriceCents = price
			existing.Enabled = true
			items[id] = existing
		}
	}

	return GiftCatalogSnapshot{
		Version: nextVersion,
		Items:   items,
	}, nil
}
