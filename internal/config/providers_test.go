package config_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/obra/edition/internal/config"
)

func TestLegacyConfigUsesLunaRouteForEveryRole(t *testing.T) {
	clearEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AIReady() {
		t.Fatal("AIReady() = true without any key, want feed-only mode")
	}
	if got, want := cfg.MissingAIRoles(), []string{"embeddings", "decisions", "text generation"}; !slices.Equal(got, want) {
		t.Fatalf("MissingAIRoles() = %v, want %v", got, want)
	}

	t.Setenv("LUNAROUTE_API_KEY", "luna-key")
	t.Setenv("LUNAROUTE_BASE_URL", "https://gw.example.test/v1")
	cfg, err = config.Load()
	if err != nil {
		t.Fatalf("Load with key: %v", err)
	}
	if !cfg.AIReady() {
		t.Fatalf("AIReady() = false with LUNAROUTE_API_KEY; missing %v", cfg.MissingAIRoles())
	}
	want := config.AIEndpoint{Provider: "lunaroute", BaseURL: "https://gw.example.test/v1", APIKey: "luna-key"}
	for name, got := range map[string]config.AIEndpoint{"embed": cfg.EmbedEndpoint, "decider": cfg.DeciderEndpoint, "llm": cfg.LLMEndpoint} {
		if got != want {
			t.Errorf("%s endpoint = %+v, want %+v", name, got, want)
		}
	}
	if cfg.EmbedModel != "emb-qwen3" {
		t.Errorf("EmbedModel = %q, want the unprefixed legacy name", cfg.EmbedModel)
	}
}

func TestZeroValueEndpointsResolveToLunaRoute(t *testing.T) {
	cfg := config.Config{LunaRouteBaseURL: "https://gw.example.test/v1", LunaRouteAPIKey: "k"}
	embed, decider, llm := cfg.AIEndpoints()
	want := config.AIEndpoint{Provider: "lunaroute", BaseURL: "https://gw.example.test/v1", APIKey: "k"}
	if embed != want || decider != want || llm != want {
		t.Fatalf("AIEndpoints() = %+v %+v %+v, want %+v", embed, decider, llm, want)
	}
	if !cfg.AIReady() {
		t.Fatal("AIReady() = false for a literal config with a LunaRoute key")
	}
}

func TestPerRoleOverridesTakePrecedence(t *testing.T) {
	clearEnv(t)
	t.Setenv("LUNAROUTE_API_KEY", "luna-key")
	t.Setenv("EDITION_DECIDER_API_KEY", "decider-key")
	t.Setenv("EDITION_DECIDER_BASE_URL", "https://decider.example.test/v1/")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.DeciderEndpoint; got.APIKey != "decider-key" || got.BaseURL != "https://decider.example.test/v1" {
		t.Fatalf("DeciderEndpoint = %+v, want its own key and trimmed URL", got)
	}
	if got := cfg.EmbedEndpoint.APIKey; got != "luna-key" {
		t.Fatalf("EmbedEndpoint.APIKey = %q, want the LunaRoute fallback", got)
	}
}

func TestOllamaRoles(t *testing.T) {
	clearEnv(t)
	t.Setenv("EDITION_EMBED_PROVIDER", "ollama")
	t.Setenv("EDITION_EMBED_MODEL", "embeddinggemma-2:270m")
	t.Setenv("EDITION_DECIDER_PROVIDER", "Ollama")
	t.Setenv("EDITION_DECIDER_MODEL", "clef")
	t.Setenv("EDITION_DECIDER_BASE_URL", "https://ollama.com/v1")
	t.Setenv("EDITION_LLM_PROVIDER", "ollama")
	t.Setenv("EDITION_LLM_MODEL", "glm-5.3-flash")
	t.Setenv("EDITION_LLM_BASE_URL", "https://ollama.com/v1")
	t.Setenv("OLLAMA_API_KEY", "ollama-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.AIReady() {
		t.Fatalf("AIReady() = false; missing %v", cfg.MissingAIRoles())
	}
	if got, want := cfg.EmbedEndpoint, (config.AIEndpoint{Provider: "ollama", BaseURL: "http://localhost:11434/v1"}); got != want {
		t.Errorf("EmbedEndpoint = %+v, want %+v", got, want)
	}
	if got := cfg.DeciderEndpoint; got.Provider != "ollama" || got.BaseURL != "https://ollama.com/v1" || got.APIKey != "ollama-key" {
		t.Errorf("DeciderEndpoint = %+v", got)
	}
	if cfg.EmbedModel != "ollama/embeddinggemma-2:270m" {
		t.Errorf("EmbedModel = %q, want the ollama/ storage namespace", cfg.EmbedModel)
	}
	if cfg.DeciderModel != "clef" || cfg.LLMModel != "glm-5.3-flash" {
		t.Errorf("DeciderModel, LLMModel = %q, %q; want them unchanged", cfg.DeciderModel, cfg.LLMModel)
	}

	t.Setenv("EDITION_EMBED_MODEL", "ollama/embeddinggemma-2:270m")
	cfg, err = config.Load()
	if err != nil {
		t.Fatalf("Load with prefixed model: %v", err)
	}
	if cfg.EmbedModel != "ollama/embeddinggemma-2:270m" {
		t.Errorf("EmbedModel = %q, want no double prefix", cfg.EmbedModel)
	}
}

func TestOllamaAPIKeyIsOnlyInheritedOverHTTPS(t *testing.T) {
	clearEnv(t)
	t.Setenv("OLLAMA_API_KEY", "ollama-key")
	t.Setenv("EDITION_EMBED_PROVIDER", "ollama")
	t.Setenv("EDITION_EMBED_MODEL", "embeddinggemma-2:270m")
	t.Setenv("EDITION_EMBED_BASE_URL", "http://host.docker.internal:11434/v1")
	t.Setenv("EDITION_DECIDER_PROVIDER", "ollama")
	t.Setenv("EDITION_DECIDER_MODEL", "clef")
	t.Setenv("EDITION_DECIDER_BASE_URL", "https://ollama.com/v1")
	t.Setenv("EDITION_LLM_PROVIDER", "ollama")
	t.Setenv("EDITION_LLM_MODEL", "glm-5.3-flash")
	t.Setenv("EDITION_LLM_BASE_URL", "https://ollama.com/v1")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.EmbedEndpoint; got.Provider != "ollama" || got.BaseURL != "http://host.docker.internal:11434/v1" || got.APIKey != "" {
		t.Fatalf("EmbedEndpoint = %+v, want plaintext HTTP Ollama to keep the key empty", got)
	}
	if got := cfg.DeciderEndpoint.APIKey; got != "ollama-key" {
		t.Fatalf("DeciderEndpoint.APIKey = %q, want OLLAMA_API_KEY for HTTPS", got)
	}
	if got := cfg.LLMEndpoint.APIKey; got != "ollama-key" {
		t.Fatalf("LLMEndpoint.APIKey = %q, want OLLAMA_API_KEY for HTTPS", got)
	}
}

func TestExplicitOllamaRoleAPIKeyOverPlaintextHTTPIsHonored(t *testing.T) {
	clearEnv(t)
	t.Setenv("OLLAMA_API_KEY", "ollama-key")
	t.Setenv("EDITION_EMBED_PROVIDER", "ollama")
	t.Setenv("EDITION_EMBED_MODEL", "embeddinggemma-2:270m")
	t.Setenv("EDITION_EMBED_BASE_URL", "http://localhost:11434/v1")
	t.Setenv("EDITION_EMBED_API_KEY", "explicit-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.EmbedEndpoint.APIKey; got != "explicit-key" {
		t.Fatalf("EmbedEndpoint.APIKey = %q, want the explicit per-role key", got)
	}
}

func TestLocalOllamaEmbeddingsNeedNoKeyButOtherRolesStillDo(t *testing.T) {
	clearEnv(t)
	t.Setenv("EDITION_EMBED_PROVIDER", "ollama")
	t.Setenv("EDITION_EMBED_MODEL", "embeddinggemma-2:270m")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AIReady() {
		t.Fatal("AIReady() = true with no LunaRoute key for decisions and generation")
	}
	if got, want := cfg.MissingAIRoles(), []string{"decisions", "text generation"}; !slices.Equal(got, want) {
		t.Fatalf("MissingAIRoles() = %v, want %v", got, want)
	}
}

func TestOpenAIRoles(t *testing.T) {
	clearEnv(t)
	// Keys for other providers must never reach an openai endpoint.
	t.Setenv("LUNAROUTE_API_KEY", "luna-key")
	t.Setenv("OLLAMA_API_KEY", "ollama-key")
	for _, role := range []string{"EMBED", "DECIDER", "LLM"} {
		t.Setenv("EDITION_"+role+"_PROVIDER", "OpenAI")
		t.Setenv("EDITION_"+role+"_BASE_URL", "https://ai.example.test/v1/")
		t.Setenv("EDITION_"+role+"_MODEL", "vendor/model")
	}
	t.Setenv("EDITION_LLM_API_KEY", "llm-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.AIReady() {
		t.Fatalf("AIReady() = false; missing %v", cfg.MissingAIRoles())
	}
	want := config.AIEndpoint{Provider: "openai", BaseURL: "https://ai.example.test/v1"}
	if cfg.EmbedEndpoint != want || cfg.DeciderEndpoint != want {
		t.Errorf("EmbedEndpoint, DeciderEndpoint = %+v, %+v; want %+v with no inherited key", cfg.EmbedEndpoint, cfg.DeciderEndpoint, want)
	}
	if want.APIKey = "llm-key"; cfg.LLMEndpoint != want {
		t.Errorf("LLMEndpoint = %+v, want %+v", cfg.LLMEndpoint, want)
	}
	if cfg.EmbedModel != "vendor/model" {
		t.Errorf("EmbedModel = %q, want the name unchanged so existing vectors stay usable", cfg.EmbedModel)
	}
}

// Compose must pass an unset model through as empty. Filling in LunaRoute's
// default would hide a missing model from the required-model checks.
func TestComposeLeavesUnsetModelsEmpty(t *testing.T) {
	compose, err := os.ReadFile("../../compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"EMBED", "DECIDER", "LLM"} {
		if want := "${EDITION_" + role + "_MODEL:-}"; !strings.Contains(string(compose), want) {
			t.Errorf("compose.yaml does not contain %s", want)
		}
	}
}

func TestInvalidProviderSettings(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unknown provider", map[string]string{"EDITION_LLM_PROVIDER": "acme"}, `EDITION_LLM_PROVIDER: unknown provider "acme" (want "lunaroute", "ollama", or "openai")`},
		{"openai without model", map[string]string{"EDITION_LLM_PROVIDER": "openai", "EDITION_LLM_BASE_URL": "https://ai.example.test/v1"}, "EDITION_LLM_MODEL is required"},
		{"openai without base URL", map[string]string{"EDITION_LLM_PROVIDER": "openai", "EDITION_LLM_MODEL": "m"}, "EDITION_LLM_BASE_URL is required"},
		{"openai base URL with a query", map[string]string{"EDITION_LLM_PROVIDER": "openai", "EDITION_LLM_MODEL": "m", "EDITION_LLM_BASE_URL": "https://ai.example.test/v1?api-version=1"}, "must not contain a query"},
		{"openai with relative base URL", map[string]string{"EDITION_LLM_PROVIDER": "openai", "EDITION_LLM_MODEL": "m", "EDITION_LLM_BASE_URL": "localhost:1234/v1"}, "is not an absolute URL"},
		{"ollama without model", map[string]string{"EDITION_DECIDER_PROVIDER": "ollama"}, "EDITION_DECIDER_MODEL is required"},
		{"relative base URL", map[string]string{"EDITION_EMBED_PROVIDER": "ollama", "EDITION_EMBED_MODEL": "m", "EDITION_EMBED_BASE_URL": "localhost:11434"}, "is not an absolute URL"},
		{"cloud without key", map[string]string{"EDITION_LLM_PROVIDER": "ollama", "EDITION_LLM_MODEL": "glm-5.3-flash", "EDITION_LLM_BASE_URL": "https://ollama.com/v1"}, "EDITION_LLM_API_KEY or OLLAMA_API_KEY is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
