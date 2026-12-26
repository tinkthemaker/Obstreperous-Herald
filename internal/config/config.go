// Package config loads Edition's runtime configuration from environment
// variables. Unset or empty variables fall back to the documented defaults.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// ScheduleTime is a wall-clock hour and minute in the configured timezone.
type ScheduleTime struct {
	Hour   int
	Minute int
}

// WeeklySchedule is a single weekly wall-clock slot in the configured timezone.
type WeeklySchedule struct {
	Weekday time.Weekday
	Hour    int
	Minute  int
}

// Config holds Edition's runtime configuration.
type Config struct {
	DatabasePath         string
	Addr                 string
	Password             string
	PasswordHash         string
	SessionSecret        string
	APIToken             string
	AuthDisabled         bool
	PublicURL            string
	RPID                 string
	RPOrigins            []string
	OIDC                 OIDCConfig
	LunaRouteBaseURL     string
	LunaRouteAPIKey      string
	EmbedEndpoint        AIEndpoint
	DeciderEndpoint      AIEndpoint
	LLMEndpoint          AIEndpoint
	EmbedModel           string
	DeciderModel         string
	LLMModel             string
	AllowPrivateFeeds    bool
	PollerWorkers        int
	ClusterWindowDays    int
	StorySimThreshold    float32
	StoryDecideThreshold float64
	TopicDecideThreshold float64
	DimThreshold         float64
	EmbedBackfill        bool
	Timezone             string
	RetentionDays        int
	UnreadRetentionDays  int
	SocialRetentionDays  int
	RetentionVacuum      bool
	EditionSchedule      []ScheduleTime
	WeeklySchedule       *WeeklySchedule
	LLMConcurrency       int
	AIDailyTokenBudget   int64
}

// RetentionEnabled reports whether any automatic retention limit is set.
func (c Config) RetentionEnabled() bool {
	return c.RetentionDays > 0 || c.UnreadRetentionDays > 0 || c.SocialRetentionDays > 0
}

const (
	defaultDatabasePath     = "edition.db"
	defaultAddr             = ":8080"
	defaultLunaRouteBaseURL = "https://gw.lunaroute.com/v1"
	defaultEmbedModel       = "emb-qwen3"
	defaultDeciderModel     = "pplx-decider-v1.3"
	defaultLLMModel         = "deepseek-4.1-flash-background"
	defaultTimezone         = "UTC"
	defaultOllamaBaseURL    = "http://localhost:11434/v1"
)

// AI provider names accepted by EDITION_{EMBED,DECIDER,LLM}_PROVIDER.
const (
	ProviderLunaRoute = "lunaroute"
	ProviderOllama    = "ollama"
	ProviderOpenAI    = "openai"
)

// OllamaEmbedPrefix namespaces embedding vectors produced through the Ollama
// provider. EmbedModel carries it so stored vectors from different providers
// never share a vector space; the Ollama client strips it before each call.
const OllamaEmbedPrefix = ProviderOllama + "/"

// AIEndpoint is where one AI role (embeddings, decisions, or text generation)
// sends its requests. Every provider speaks /embeddings. LunaRoute and Ollama
// also share the /systemone and /responses request shapes, while an openai
// endpoint uses /chat/completions for decisions and text generation.
type AIEndpoint struct {
	Provider string
	BaseURL  string
	APIKey   string
}

// Ready reports whether the role can make requests. LunaRoute needs an API
// key; other endpoints were chosen explicitly and a local server needs none.
func (e AIEndpoint) Ready() bool {
	return e.Provider == ProviderOllama || e.Provider == ProviderOpenAI || e.APIKey != ""
}

// AIEndpoints returns the embeddings, decision, and text-generation
// endpoints. A role left unset, as in a Config built without Load, uses
// LunaRoute with LunaRouteBaseURL and LunaRouteAPIKey.
func (c Config) AIEndpoints() (embed, decider, llm AIEndpoint) {
	legacy := AIEndpoint{Provider: ProviderLunaRoute, BaseURL: c.LunaRouteBaseURL, APIKey: c.LunaRouteAPIKey}
	resolve := func(e AIEndpoint) AIEndpoint {
		if e.Provider == "" {
			return legacy
		}
		return e
	}
	return resolve(c.EmbedEndpoint), resolve(c.DeciderEndpoint), resolve(c.LLMEndpoint)
}

// AIReady reports whether every AI role can make requests. When it is false
// Edition runs in feed-only mode.
func (c Config) AIReady() bool {
	return len(c.MissingAIRoles()) == 0
}

// MissingAIRoles names the roles that are not ready, for operator messages.
func (c Config) MissingAIRoles() []string {
	embed, decider, llm := c.AIEndpoints()
	var missing []string
	for _, role := range []struct {
		name     string
		endpoint AIEndpoint
	}{
		{"embeddings", embed},
		{"decisions", decider},
		{"text generation", llm},
	} {
		if !role.endpoint.Ready() {
			missing = append(missing, role.name)
		}
	}
	return missing
}

// OIDCConfig configures optional OpenID Connect sign-in. It is enabled when
// Issuer is set.
type OIDCConfig struct {
	Issuer        string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	Scopes        []string
	UsernameClaim string
	AllowedUsers  []string
	ProviderName  string
	Only          bool
}

// Enabled reports whether OIDC sign-in is configured.
func (c OIDCConfig) Enabled() bool { return c.Issuer != "" }

const (
	oidcCallbackPath         = "/api/auth/oidc/callback"
	defaultOIDCUsernameClaim = "preferred_username"
	defaultOIDCProviderName  = "SSO"
)

var defaultOIDCScopes = []string{"openid", "profile", "email"}

// loadOIDC reads and validates the EDITION_OIDC_* variables. publicURL fills
// in the redirect URL when EDITION_OIDC_REDIRECT_URL is unset.
func loadOIDC(publicURL string) (OIDCConfig, error) {
	cfg := OIDCConfig{
		Issuer:        strings.TrimRight(os.Getenv("EDITION_OIDC_ISSUER"), "/"),
		ClientID:      os.Getenv("EDITION_OIDC_CLIENT_ID"),
		ClientSecret:  os.Getenv("EDITION_OIDC_CLIENT_SECRET"),
		RedirectURL:   os.Getenv("EDITION_OIDC_REDIRECT_URL"),
		Scopes:        stringListEnv("EDITION_OIDC_SCOPES"),
		UsernameClaim: stringEnv("EDITION_OIDC_USERNAME_CLAIM", defaultOIDCUsernameClaim),
		AllowedUsers:  stringListEnv("EDITION_OIDC_ALLOWED_USERS"),
		ProviderName:  stringEnv("EDITION_OIDC_PROVIDER_NAME", defaultOIDCProviderName),
	}
	var err error
	if cfg.Only, err = boolEnv("EDITION_OIDC_ONLY", false); err != nil {
		return OIDCConfig{}, err
	}
	if !cfg.Enabled() {
		if cfg.Only {
			return OIDCConfig{}, fmt.Errorf("EDITION_OIDC_ONLY requires EDITION_OIDC_ISSUER")
		}
		return OIDCConfig{}, nil
	}
	if cfg.ClientID == "" {
		return OIDCConfig{}, fmt.Errorf("EDITION_OIDC_CLIENT_ID is required when EDITION_OIDC_ISSUER is set")
	}
	if len(cfg.AllowedUsers) == 0 {
		return OIDCConfig{}, fmt.Errorf("EDITION_OIDC_ALLOWED_USERS is required when EDITION_OIDC_ISSUER is set")
	}
	if cfg.RedirectURL == "" {
		if publicURL == "" {
			return OIDCConfig{}, fmt.Errorf("EDITION_OIDC_REDIRECT_URL or EDITION_PUBLIC_URL is required when EDITION_OIDC_ISSUER is set")
		}
		cfg.RedirectURL = publicURL + oidcCallbackPath
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = append([]string(nil), defaultOIDCScopes...)
	}
	return cfg, nil
}

// Load reads the configuration from the environment.
func Load() (Config, error) {
	cfg := Config{
		DatabasePath:     stringEnv("EDITION_DB_PATH", defaultDatabasePath),
		Addr:             stringEnv("EDITION_ADDR", defaultAddr),
		Password:         os.Getenv("EDITION_PASSWORD"),
		PasswordHash:     os.Getenv("EDITION_PASSWORD_HASH"),
		SessionSecret:    os.Getenv("EDITION_SESSION_SECRET"),
		APIToken:         os.Getenv("EDITION_API_TOKEN"),
		PublicURL:        strings.TrimRight(os.Getenv("EDITION_PUBLIC_URL"), "/"),
		RPID:             os.Getenv("EDITION_RP_ID"),
		RPOrigins:        stringListEnv("EDITION_RP_ORIGINS"),
		LunaRouteBaseURL: stringEnv("LUNAROUTE_BASE_URL", defaultLunaRouteBaseURL),
		LunaRouteAPIKey:  os.Getenv("LUNAROUTE_API_KEY"),
		EmbedModel:       stringEnv("EDITION_EMBED_MODEL", defaultEmbedModel),
		DeciderModel:     stringEnv("EDITION_DECIDER_MODEL", defaultDeciderModel),
		LLMModel:         stringEnv("EDITION_LLM_MODEL", defaultLLMModel),
		Timezone:         stringEnv("EDITION_TIMEZONE", defaultTimezone),
	}

	var err error
	if cfg.EmbedEndpoint, err = loadAIEndpoint(cfg, "EMBED"); err != nil {
		return Config{}, err
	}
	if cfg.DeciderEndpoint, err = loadAIEndpoint(cfg, "DECIDER"); err != nil {
		return Config{}, err
	}
	if cfg.LLMEndpoint, err = loadAIEndpoint(cfg, "LLM"); err != nil {
		return Config{}, err
	}
	if cfg.EmbedEndpoint.Provider == ProviderOllama && !strings.HasPrefix(cfg.EmbedModel, OllamaEmbedPrefix) {
		cfg.EmbedModel = OllamaEmbedPrefix + cfg.EmbedModel
	}

	if cfg.AuthDisabled, err = boolEnv("EDITION_AUTH_DISABLED", false); err != nil {
		return Config{}, err
	}
	if cfg.AllowPrivateFeeds, err = boolEnv("EDITION_ALLOW_PRIVATE_FEEDS", false); err != nil {
		return Config{}, err
	}
	if cfg.PollerWorkers, err = intEnv("EDITION_POLLER_WORKERS", 8); err != nil {
		return Config{}, err
	}
	if cfg.ClusterWindowDays, err = intEnv("EDITION_CLUSTER_WINDOW_DAYS", 30); err != nil {
		return Config{}, err
	}
	if cfg.StorySimThreshold, err = float32Env("EDITION_STORY_SIM_THRESHOLD", 0.72); err != nil {
		return Config{}, err
	}
	if cfg.StoryDecideThreshold, err = float64Env("EDITION_STORY_DECIDE_THRESHOLD", 0.70); err != nil {
		return Config{}, err
	}
	if cfg.TopicDecideThreshold, err = float64Env("EDITION_TOPIC_DECIDE_THRESHOLD", 0.65); err != nil {
		return Config{}, err
	}
	if cfg.DimThreshold, err = float64Env("EDITION_DIM_THRESHOLD", -0.35); err != nil {
		return Config{}, err
	}
	if cfg.EmbedBackfill, err = boolEnv("EDITION_EMBED_BACKFILL", true); err != nil {
		return Config{}, err
	}
	if cfg.RetentionDays, err = intEnv("EDITION_RETENTION_DAYS", 0); err != nil {
		return Config{}, err
	}
	if cfg.RetentionDays < 0 {
		return Config{}, fmt.Errorf("EDITION_RETENTION_DAYS: must not be negative")
	}
	if cfg.UnreadRetentionDays, err = intEnv("EDITION_UNREAD_RETENTION_DAYS", 0); err != nil {
		return Config{}, err
	}
	if cfg.UnreadRetentionDays < 0 {
		return Config{}, fmt.Errorf("EDITION_UNREAD_RETENTION_DAYS: must not be negative")
	}
	// An unset or empty EDITION_SOCIAL_RETENTION_DAYS inherits the article
	// retention window, while an explicit "0" turns social pruning off.
	socialRaw := os.Getenv("EDITION_SOCIAL_RETENTION_DAYS")
	if socialRaw == "" {
		cfg.SocialRetentionDays = cfg.RetentionDays
	} else {
		if cfg.SocialRetentionDays, err = intEnv("EDITION_SOCIAL_RETENTION_DAYS", 0); err != nil {
			return Config{}, err
		}
		if cfg.SocialRetentionDays < 0 {
			return Config{}, fmt.Errorf("EDITION_SOCIAL_RETENTION_DAYS: must not be negative")
		}
	}
	if cfg.RetentionVacuum, err = boolEnv("EDITION_RETENTION_VACUUM", false); err != nil {
		return Config{}, err
	}
	if cfg.EditionSchedule, err = parseEditionSchedule(os.Getenv("EDITION_SCHEDULE")); err != nil {
		return Config{}, err
	}
	if cfg.WeeklySchedule, err = parseWeeklySchedule(os.Getenv("EDITION_WEEKLY_SCHEDULE")); err != nil {
		return Config{}, err
	}
	if cfg.LLMConcurrency, err = intEnv("EDITION_LLM_CONCURRENCY", 0); err != nil {
		return Config{}, err
	}
	if cfg.LLMConcurrency < 0 {
		return Config{}, fmt.Errorf("EDITION_LLM_CONCURRENCY: must not be negative")
	}
	if rawBudget := strings.TrimSpace(os.Getenv("EDITION_AI_DAILY_TOKEN_BUDGET")); rawBudget != "" {
		budget, err := strconv.ParseInt(rawBudget, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("EDITION_AI_DAILY_TOKEN_BUDGET: invalid integer %q", rawBudget)
		}
		if budget < 0 {
			return Config{}, fmt.Errorf("EDITION_AI_DAILY_TOKEN_BUDGET: must not be negative")
		}
		cfg.AIDailyTokenBudget = budget
	}
	if cfg.OIDC, err = loadOIDC(cfg.PublicURL); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// loadAIEndpoint reads EDITION_<role>_PROVIDER, _BASE_URL, and _API_KEY.
// LunaRoute roles fall back to LUNAROUTE_BASE_URL and LUNAROUTE_API_KEY, so
// existing installs behave exactly as before. Ollama roles default to a local
// server and inherit OLLAMA_API_KEY only for https:// endpoints, and must name
// their model explicitly because the default model names are LunaRoute's.
// OpenAI-compatible roles must also name their base URL, and use only their own
// key so that no other provider's key is sent to an arbitrary server.
func loadAIEndpoint(cfg Config, role string) (AIEndpoint, error) {
	prefix := "EDITION_" + role + "_"
	provider := strings.ToLower(strings.TrimSpace(os.Getenv(prefix + "PROVIDER")))
	if provider == "" {
		provider = ProviderLunaRoute
	}
	endpoint := AIEndpoint{
		Provider: provider,
		BaseURL:  strings.TrimRight(os.Getenv(prefix+"BASE_URL"), "/"),
		APIKey:   os.Getenv(prefix + "API_KEY"),
	}
	switch provider {
	case ProviderLunaRoute:
		if endpoint.BaseURL == "" {
			endpoint.BaseURL = cfg.LunaRouteBaseURL
		}
		if endpoint.APIKey == "" {
			endpoint.APIKey = cfg.LunaRouteAPIKey
		}
	case ProviderOllama:
		if strings.TrimSpace(os.Getenv(prefix+"MODEL")) == "" {
			return AIEndpoint{}, fmt.Errorf("%sMODEL is required when %sPROVIDER is %q", prefix, prefix, provider)
		}
		if endpoint.BaseURL == "" {
			endpoint.BaseURL = defaultOllamaBaseURL
		}
		parsed, err := url.Parse(endpoint.BaseURL)
		if err != nil || parsed.Host == "" {
			return AIEndpoint{}, fmt.Errorf("%sBASE_URL %q is not an absolute URL", prefix, endpoint.BaseURL)
		}
		// OLLAMA_API_KEY is shared by cloud and local roles in a hybrid setup.
		// Only inherit it for HTTPS so a cloud key is never sent in plaintext
		// to a local Ollama server.
		if endpoint.APIKey == "" && parsed.Scheme == "https" {
			endpoint.APIKey = os.Getenv("OLLAMA_API_KEY")
		}
		if endpoint.APIKey == "" && strings.EqualFold(parsed.Hostname(), "ollama.com") {
			return AIEndpoint{}, fmt.Errorf("%sAPI_KEY or OLLAMA_API_KEY is required for %s", prefix, endpoint.BaseURL)
		}
	case ProviderOpenAI:
		for _, name := range []string{"BASE_URL", "MODEL"} {
			if strings.TrimSpace(os.Getenv(prefix+name)) == "" {
				return AIEndpoint{}, fmt.Errorf("%s%s is required when %sPROVIDER is %q", prefix, name, prefix, provider)
			}
		}
		parsed, err := url.Parse(endpoint.BaseURL)
		if err != nil || parsed.Host == "" {
			return AIEndpoint{}, fmt.Errorf("%sBASE_URL %q is not an absolute URL", prefix, endpoint.BaseURL)
		}
		if parsed.RawQuery != "" {
			return AIEndpoint{}, fmt.Errorf("%sBASE_URL must not contain a query, because request paths are added to the end", prefix)
		}
	default:
		return AIEndpoint{}, fmt.Errorf("%sPROVIDER: unknown provider %q (want %q, %q, or %q)", prefix, provider, ProviderLunaRoute, ProviderOllama, ProviderOpenAI)
	}
	return endpoint, nil
}

func stringEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// stringListEnv splits a comma-separated environment variable into trimmed,
// non-empty values. An unset or blank variable yields a nil slice.
func stringListEnv(key string) []string {
	raw := os.Getenv(key)
	if raw == "" {
		return nil
	}
	var values []string
	for _, part := range strings.Split(raw, ",") {
		if value := strings.TrimSpace(part); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func boolEnv(key string, fallback bool) (bool, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func intEnv(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func float32Env(key string, fallback float32) (float32, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(raw, 32)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return float32(value), nil
}

func float64Env(key string, fallback float64) (float64, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}
