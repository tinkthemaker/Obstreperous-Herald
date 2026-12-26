package app

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/lunaroute"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

// ollamaMaxConcurrent bounds in-flight requests per Ollama role so a local
// server on a small host is not flooded and hosted plans stay inside their
// concurrency limits. OpenAI-compatible roles on plain HTTP, which are almost
// always local servers, use the same bound.
const ollamaMaxConcurrent = 2

// AIClients holds the client for each AI role.
type AIClients struct {
	Embedder model.Embedder
	Decider  model.Decider
	LLM      model.TextGenerator
}

// NewAIClients builds one client per AI role from cfg, so each role can use
// its own provider, endpoint, and key. A nil httpClient uses the default
// client.
func NewAIClients(cfg config.Config, httpClient *http.Client) AIClients {
	return NewAIClientsWithTelemetry(cfg, httpClient, nil, nil)
}

// NewAIClientsWithDB builds AI clients wired to the database's ai_usage_daily
// ledger and optional daily token budget guard. Both the server and CLI
// maintenance commands share this constructor so budget limits apply uniformly.
func NewAIClientsWithDB(cfg config.Config, d *db.DB, httpClient *http.Client) (AIClients, *service.AIUsageService) {
	aiUsage := service.NewAIUsageService(d)
	var budgetCheck lunaroute.BudgetCheck
	if cfg.AIDailyTokenBudget > 0 {
		limit := cfg.AIDailyTokenBudget
		budgetCheck = func(checkCtx context.Context) error {
			return aiUsage.CheckBudget(checkCtx, limit)
		}
	}
	usageHook := func(ev lunaroute.UsageEvent) {
		recCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := aiUsage.Record(recCtx, ev); err != nil {
			slog.Warn("record ai usage failed", "role", ev.Role, "error", err)
		}
	}
	return NewAIClientsWithTelemetry(cfg, httpClient, usageHook, budgetCheck), aiUsage
}

// NewAIClientsWithTelemetry builds one client per AI role and attaches
// optional usage telemetry and pre-flight budget checks to every role client.
func NewAIClientsWithTelemetry(cfg config.Config, httpClient *http.Client, hook lunaroute.UsageHook, budgetCheck lunaroute.BudgetCheck) AIClients {
	embed, decider, llm := cfg.AIEndpoints()
	embedClient := newRoleClient("embed", embed, 0, httpClient, hook, budgetCheck)
	deciderClient := newRoleClient("decider", decider, 0, httpClient, hook, budgetCheck)
	llmClient := newRoleClient("llm", llm, cfg.LLMConcurrency, httpClient, hook, budgetCheck)

	var embedder model.Embedder = embedClient
	if embed.Provider == config.ProviderOllama {
		embedder = ollamaEmbedder{inner: embedder}
	}
	clients := AIClients{
		Embedder: embedder,
		Decider:  deciderClient,
		LLM:      llmClient,
	}
	if decider.Provider == config.ProviderOpenAI {
		clients.Decider = lunaroute.NewChatClient(deciderClient)
	}
	if llm.Provider == config.ProviderOpenAI {
		clients.LLM = lunaroute.NewChatClient(llmClient)
	}
	return clients
}

func newRoleClient(role string, endpoint config.AIEndpoint, overrideLimit int, httpClient *http.Client, hook lunaroute.UsageHook, budgetCheck lunaroute.BudgetCheck) *lunaroute.Client {
	client := lunaroute.NewClient(endpoint.BaseURL, endpoint.APIKey, httpClient)
	if endpoint.Provider == config.ProviderOllama || endpoint.Provider == config.ProviderOpenAI {
		client.SetProviderLabel(endpoint.Provider)
	}
	if overrideLimit > 0 {
		client.SetMaxConcurrent(overrideLimit)
	} else if limit := maxConcurrentRequests(endpoint); limit > 0 {
		client.SetMaxConcurrent(limit)
	}
	if hook != nil {
		client.SetUsageHook(role, hook)
	}
	if budgetCheck != nil {
		client.SetBudgetCheck(budgetCheck)
	}
	return client
}

// maxConcurrentRequests returns the in-flight request limit for endpoint, or 0
// for the client's default.
func maxConcurrentRequests(endpoint config.AIEndpoint) int {
	switch {
	case endpoint.Provider == config.ProviderOllama,
		endpoint.Provider == config.ProviderOpenAI && strings.HasPrefix(strings.ToLower(endpoint.BaseURL), "http://"):
		return ollamaMaxConcurrent
	default:
		return 0
	}
}

// ollamaEmbedder strips the storage namespace from the model name before
// calling Ollama, so vectors are stored as "ollama/<model>" while the server
// sees "<model>".
type ollamaEmbedder struct {
	inner model.Embedder
}

func (e ollamaEmbedder) Embed(ctx context.Context, modelName string, texts []string) ([][]float32, error) {
	return e.inner.Embed(ctx, strings.TrimPrefix(modelName, config.OllamaEmbedPrefix), texts)
}
