package qoder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sync/singleflight"
)

// The model list, ported from 9router-go qoder_catalog.go (qoderFetchCatalogOnce, qoderModelConfig,
// qoderStaticModelConfigs), qoder_catalog_refresh.go (the retry window) and qoder_aliases.go (friendly names), with
// the rows of internal/handlers/chat/live_catalog.go. Qoder publishes each model's model_config in the account's own
// list, COSY-signed, and a chat must echo it back: there is no valid request without it.

const (
	// catalogLife is how long an account's list is used before it is read again (qoderCatalogTTL, 9Router's
	// CACHE_TTL_MS).
	catalogLife = time.Hour
	// catalogRetry holds off reading an account's list again after a read failed and none was ever read
	// (qoderCatalogRetryWindow).
	catalogRetry = 30 * time.Second
	// defaultWindow is a listed model's window when the list gives none (live_catalog.go qoderLiveIntOr 131072).
	defaultWindow = 131072
)

// Model is one row of an account's list: the key Qoder knows the model by, which the gateway serves it as, and its
// display name, window and largest output.
type Model struct {
	Key         string
	DisplayName string
	Window      int64
	Output      int64
}

// StaticModels are 9router-go's rows for Qoder (internal/providers/registry_models.go "qoder", with the windows of
// internal/providers/capabilities.go qoderCapabilities): the provider's list before an account's own is read. Sonus
// (smodel) and Cantus (cmodel) end it; OmniRoute keeps them too (#20351).
var StaticModels = []Model{
	{Key: "ultimate", Window: 200000, Output: 65536},
	{Key: "auto", Window: 200000, Output: 32768},
	{Key: "performance", Window: 200000, Output: 65536},
	{Key: "efficient", Window: 200000, Output: 32768},
	{Key: "lite", Window: 200000, Output: 32768},
	{Key: "qmodel_38max", Window: 200000, Output: 65536},
	{Key: "qmodel_latest", Window: 200000, Output: 65536},
	{Key: "qmodel", Window: 200000, Output: 65536},
	{Key: "qfmodel", Window: 200000, Output: 65536},
	{Key: "kmodel_latest", Window: 200000, Output: 65536},
	{Key: "kmodel", Window: 200000, Output: 65536},
	{Key: "gmodel", Window: 200000, Output: 65536},
	{Key: "gfmodel", Window: 200000, Output: 65536},
	{Key: "dmodel", Window: 200000, Output: 65536},
	{Key: "dfmodel", Window: 200000, Output: 65536},
	{Key: "mmodel", Window: 200000, Output: 65536},
	{Key: "smodel", DisplayName: "Sonus", Window: 180000, Output: 65536},
	{Key: "cmodel", DisplayName: "Cantus", Window: 180000, Output: 65536},
}

// StaticLimits are the window and largest output StaticModels give a model, by its key or a name Qoder knows it by
// (resolveKey); ok is false for a model they do not name. 9router-go gives a Qoder model these before its
// connection's own list is read (internal/providers/capabilities.go qoderCapabilities).
func StaticLimits(model string) (window, output int64, ok bool) {
	key := resolveKey(nil, model)

	i := slices.IndexFunc(StaticModels, func(m Model) bool { return m.Key == key })
	if i < 0 {
		return 0, 0, false
	}

	return StaticModels[i].Window, StaticModels[i].Output, true
}

// staticConfigs are the model_config of Sonus and Cantus, which many accounts' lists leave out though chat serves
// them; a config from the account's list always wins (qoderStaticModelConfigs).
var staticConfigs = map[string]map[string]any{
	"smodel": {
		"model": "", "format": "openai", "source": "system", "url": "", "key": "smodel", "display_name": "Sonus",
		"is_vl": true, "is_reasoning": true, "max_input_tokens": float64(180000),
	},
	"cmodel": {
		"model": "", "format": "openai", "source": "system", "url": "", "key": "cmodel", "display_name": "Cantus",
		"is_vl": true, "is_reasoning": true, "max_input_tokens": float64(180000),
	},
}

// aliases are the marketing names clients send, to the keys Qoder serves them under (qoder_aliases.go
// qoderModelAliases); an account's own list wins over them.
var aliases = map[string]string{
	"qwen3.8-flash":     "qfmodel",
	"qwen3.8-max":       "qmodel_38max",
	"qwen3.7-max":       "qmodel_latest",
	"qwen3.7-plus":      "qmodel",
	"deepseek-v4-pro":   "dmodel",
	"deepseek-v4-flash": "dfmodel",
	"glm-5.2":           "gm51model",
	"kimi-k2.7":         "kmodel",
	"minimax-m3":        "mmodel",
}

// catalog is one account's list as read.
type catalog struct {
	configs map[string]map[string]any
	// names are every key and each display name's id, to the key (qoderCatalogNames).
	names map[string]string
	read  time.Time
}

// catalogs are the accounts' lists, by user and token, while the process runs.
type catalogs struct {
	mu     sync.Mutex
	lists  map[string]*catalog
	failed map[string]time.Time
	flight singleflight.Group
}

func newCatalogs() *catalogs {
	return &catalogs{lists: map[string]*catalog{}, failed: map[string]time.Time{}}
}

func catalogKey(creds Creds) string { return creds.UserID + "\x00" + secretKey(creds.AuthToken) }

// Models reads an account's list now, as the provider's list is refreshed: every row with a key, enabled or not, as
// chat serves both (live_catalog.go), then Sonus and Cantus when the list left them out. A row's window and output
// are the list's own, else StaticModels' for its key.
func (c *Client) Models(ctx context.Context, creds Creds) ([]Model, error) {
	list, err := c.readCatalog(ctx, creds)
	if err != nil {
		return nil, err
	}

	models := make([]Model, 0, len(list.configs)+2)

	for _, key := range slices.Sorted(maps.Keys(list.configs)) {
		config := list.configs[key]
		display, _ := config["display_name"].(string)

		// The list's own window and output, else StaticModels' (issue #1752), else live_catalog.go's default window.
		window, output := tokens(config["max_input_tokens"]), tokens(config["max_output_tokens"])
		staticWindow, staticOutput, known := StaticLimits(key)

		switch {
		case window == 0 && known:
			window = staticWindow
		case window == 0:
			window = defaultWindow
		}

		if output == 0 {
			output = staticOutput
		}

		models = append(models, Model{Key: key, DisplayName: display, Window: window, Output: output})
	}

	for _, key := range []string{"smodel", "cmodel"} {
		if _, ok := list.configs[key]; !ok {
			i := slices.IndexFunc(StaticModels, func(m Model) bool { return m.Key == key })
			models = append(models, StaticModels[i])
		}
	}

	return models, nil
}

// ModelConfig is the key Qoder knows a model by and the model_config a chat echoes back: from the account's list,
// read when it is not known or more than an hour old and once more when the model is missing from it, else Sonus's
// or Cantus's own (qoderModelConfig). A model none of them knows is ErrUnknownModel.
func (c *Client) ModelConfig(ctx context.Context, creds Creds, model string) (string, map[string]any, error) {
	if list := c.cachedCatalog(creds); list != nil {
		if key, config := list.config(model); config != nil {
			return key, config, nil
		}
	}

	list, err := c.readCatalogOnce(ctx, creds)
	if err == nil {
		if key, config := list.config(model); config != nil {
			return key, config, nil
		}
	}

	key := resolveKey(nil, model)
	if config, ok := staticConfigs[key]; ok {
		return key, copyConfig(config, key), nil
	}

	if err != nil {
		return "", nil, err
	}

	return "", nil, fmt.Errorf("%w: %q", ErrUnknownModel, model)
}

// ErrUnknownModel says neither the account's list nor the static rows have a model_config for the model.
var ErrUnknownModel = errors.New("qoder: the account's model list has no such model")

// readCatalogOnce reads an account's list unless a read failed within catalogRetry and none was ever read
// (qoderCatalogRetryHoldoff), many requests waiting for one read.
func (c *Client) readCatalogOnce(ctx context.Context, creds Creds) (*catalog, error) {
	key := catalogKey(creds)

	c.catalogs.mu.Lock()
	failed, held := c.catalogs.failed[key]
	_, listed := c.catalogs.lists[key]
	c.catalogs.mu.Unlock()

	if held && !listed && c.now().Sub(failed) < catalogRetry {
		return nil, errors.New("qoder: the model list could not be read just now; trying again shortly")
	}

	got, err, _ := c.catalogs.flight.Do(key, func() (any, error) {
		return c.readCatalog(context.WithoutCancel(ctx), creds)
	})
	if err != nil {
		return nil, err
	}

	list, _ := got.(*catalog)

	return list, nil
}

func (c *Client) cachedCatalog(creds Creds) *catalog {
	c.catalogs.mu.Lock()
	defer c.catalogs.mu.Unlock()

	list := c.catalogs.lists[catalogKey(creds)]
	if list == nil || c.now().Sub(list.read) >= catalogLife {
		return nil
	}

	return list
}

// readCatalog is the COSY-signed GET of the model list (qoderFetchCatalogOnce).
func (c *Client) readCatalog(ctx context.Context, creds Creds) (*catalog, error) {
	key := catalogKey(creds)
	address := c.inference(creds.AuthToken) + modelListPath

	list, err := c.fetchCatalog(ctx, creds, address)

	c.catalogs.mu.Lock()
	defer c.catalogs.mu.Unlock()

	if err != nil {
		c.catalogs.failed[key] = c.now()

		return nil, err
	}

	c.catalogs.lists[key] = list
	delete(c.catalogs.failed, key)

	return list, nil
}

func (c *Client) fetchCatalog(ctx context.Context, creds Creds, address string) (*catalog, error) {
	headers, err := Sign(nil, address, creds, c.now(), nil)
	if err != nil {
		return nil, err
	}

	headers["Accept"] = "application/json"
	// gzip makes Qoder's CDN validate the signature again (qoder_catalog.go).
	headers["Accept-Encoding"] = "identity"
	headers["User-Agent"] = userAgent

	answer, err := c.call(ctx, http.MethodGet, address, headers, nil)
	if err != nil {
		return nil, fmt.Errorf("qoder: reading the model list: %w", err)
	}

	var parsed struct {
		Chat []map[string]any `json:"chat"`
	}

	if err := json.Unmarshal(answer, &parsed); err != nil {
		return nil, fmt.Errorf("qoder: the model list is not JSON: %w", err)
	}

	configs := map[string]map[string]any{}

	for _, entry := range parsed.Chat {
		if key, _ := entry["key"].(string); key != "" {
			configs[key] = entry
		}
	}

	if len(configs) == 0 {
		return nil, errors.New("qoder: the model list carried no models")
	}

	return &catalog{configs: configs, names: catalogNames(configs), read: c.now()}, nil
}

// config is the key and a copy of the model_config of a model this list has, by its key, its display name's id or
// an alias; nil when it has none.
func (l *catalog) config(model string) (string, map[string]any) {
	key := resolveKey(l.names, model)

	config, ok := l.configs[key]
	if !ok {
		return key, nil
	}

	return key, copyConfig(config, key)
}

// copyConfig is a copy of a model_config with its key, since a request changes its own (qoderDefensiveCopy).
func copyConfig(config map[string]any, key string) map[string]any {
	out := maps.Clone(config)
	out["key"] = key

	return out
}

// resolveKey is the key of a model's name: Qoder's own prefix off (qoder/ or qd/), then the list's names, then the
// aliases, else the name as it is (qoder_aliases.go qoderResolveModelKey, qoder_request.go qoderModelKey).
func resolveKey(names map[string]string, model string) string {
	key := strings.TrimSpace(model)
	if prefix, rest, found := strings.Cut(key, "/"); found && (prefix == "qoder" || prefix == "qd") {
		key = rest
	}

	if canonical, ok := names[key]; ok {
		return canonical
	}

	if canonical, ok := names[strings.ToLower(key)]; ok {
		return canonical
	}

	if alias, ok := aliases[strings.ToLower(key)]; ok {
		return alias
	}

	return key
}

// catalogNames maps every key to itself and each display name's id to its key, a name taken by no key and no
// earlier name, the keys in order (qoder_aliases.go qoderCatalogNames).
func catalogNames(configs map[string]map[string]any) map[string]string {
	keys := slices.Sorted(maps.Keys(configs))
	names := make(map[string]string, len(keys)*2)

	for _, key := range keys {
		names[key] = key
	}

	for _, key := range keys {
		display, _ := configs[key]["display_name"].(string)
		if id := advertisedID(display, key); id != "" {
			if _, held := names[id]; !held {
				names[id] = key
			}
		}
	}

	return names
}

// advertisedID is a display name as a model id, "" when it cannot be one (qoder_aliases.go QoderAdvertisedID).
func advertisedID(display, key string) string {
	parts := strings.FieldsFunc(strings.ToLower(display), func(r rune) bool { return unicode.IsSpace(r) || r == '-' })

	id := strings.Join(parts, "-")
	if id == "" || len(id) > 64 {
		return ""
	}

	alnum := false

	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			alnum = true
		case r == '.' || r == '_' || r == '-':
		default:
			return ""
		}
	}

	if !alnum || strings.EqualFold(id, key) {
		return ""
	}

	return id
}

// tokens reads a token count the list gives as a number or a string; 0 when it gives none.
func tokens(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int64(n)
		}
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil && parsed > 0 {
			return parsed
		}
	}

	return 0
}
