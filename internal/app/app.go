// Package app wires Edition's feeds, clustering, ranking, service, and HTTP
// layers into one runnable application.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/obra/edition/internal/api"
	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/ranking"
	"github.com/obra/edition/internal/service"
	"github.com/obra/edition/internal/social"
	"github.com/obra/edition/web"
)

const (
	// queueWorkers is how many background job workers RunServer starts.
	queueWorkers = 4
	// topicDiscoveryInterval is how often the server rediscovers topics.
	topicDiscoveryInterval = 24 * time.Hour
	// editionSchedulerInterval is how often the server checks for fresh
	// edition material.
	editionSchedulerInterval = 6 * time.Hour
	// editionDedupeWindow buckets scheduled edition generation jobs.
	editionDedupeWindow = 6 * time.Hour
	// embedBackfillBatchSize is how many archive articles one backfill pass
	// embeds.
	embedBackfillBatchSize = 64
	// embedBackfillJobYield is how long backfill waits while live pipeline
	// jobs are pending or running.
	embedBackfillJobYield = 5 * time.Second
	// embedBackfillBatchPause spaces archive batches so live embedding keeps
	// priority on LunaRoute.
	embedBackfillBatchPause = 500 * time.Millisecond
	// embedBackfillIdleInterval is how long backfill sleeps once every article
	// has an embedding.
	embedBackfillIdleInterval = 30 * time.Minute
	// embedBackfillInitialBackoff is the first retry delay after an error.
	embedBackfillInitialBackoff = 5 * time.Second
	// embedBackfillMaxBackoff caps error retry delays.
	embedBackfillMaxBackoff = 5 * time.Minute
	// initialTopicDiscoveryArticles is the minimum number of embedded articles
	// before startup topic discovery runs.
	initialTopicDiscoveryArticles = 20
	// defaultTopicLookbackDays matches the pipeline's default discovery window.
	defaultTopicLookbackDays = 30
	// shutdownTimeout bounds graceful HTTP shutdown.
	shutdownTimeout = 10 * time.Second
	// feedHTTPTimeout bounds each outbound feed or article request.
	feedHTTPTimeout = 30 * time.Second
	// socialHTTPTimeout bounds outbound social connector requests when no client is supplied.
	socialHTTPTimeout = 15 * time.Second
	// socialSchedulerInterval checks for due social polls, follow syncs, and backlinks.
	socialSchedulerInterval = 5 * time.Minute
	// socialPollInterval bounds how often each enabled social source polls its timeline.
	socialPollInterval = 10 * time.Minute
	// socialFollowsInterval bounds how often each enabled social source refreshes follows.
	socialFollowsInterval = 12 * time.Hour
	// socialBacklinkWindow limits automatic backlink enrichment to recent clusters.
	socialBacklinkWindow = 72 * time.Hour
	// socialBacklinkBatchLimit caps backlink enrichment jobs enqueued per tick.
	socialBacklinkBatchLimit = 15
	// retentionInterval is how often automatic retention runs when enabled.
	retentionInterval = 24 * time.Hour
	// sourceSweepInterval is how often stories missing an independent source
	// count are filled in.
	sourceSweepInterval = 10 * time.Minute
	// jobCleanupInterval is how often finished jobs are cleaned up.
	jobCleanupInterval = 24 * time.Hour
)

// App holds every wired subsystem of an Edition server.
type App struct {
	Cfg              config.Config
	DB               *db.DB
	Queue            *jobs.Queue
	Poller           *feeds.Poller
	Hydrator         *feeds.Hydrator
	Discoverer       *feeds.Discoverer
	OPML             *feeds.OPMLService
	Embedder         *clustering.ArticleEmbedder
	Clusterer        *clustering.StoryClusterer
	Overviewer       *clustering.OverviewGenerator
	Topics           *clustering.TopicManager
	EditionGenerator *clustering.EditionGenerator
	SocialClusterer  *clustering.SocialClusterer
	Ranker           *ranking.Ranker
	Stream           *service.StreamService
	Mutations        *service.MutationService
	Feeds            *service.FeedService
	TopicService     *service.TopicService
	Editions         *service.EditionService
	Coverage         *service.CoverageService
	PromptService    *service.PromptService
	AIUsage          *service.AIUsageService
	Webhooks         *service.WebhookService
	OutFeeds         *service.OutFeedService
	Comparisons      *service.ComparisonService
	Social           *service.SocialService
	Retention        *service.RetentionService
	Search           *service.SearchService
	Ask              *service.AskService
	Auth             *api.AuthManager
	AuthService      *service.AuthService
	Passkeys         *service.PasskeyService
	DeviceAuth       *service.DeviceAuthService
	Handler          http.Handler

	ownsDB  bool
	aiReady bool
}

// options collects the overrides New accepts.
type options struct {
	db          *db.DB
	httpClient  *http.Client
	blueskyOpts social.BlueskyOptions
	embedder    model.Embedder
	decider     model.Decider
	llm         model.TextGenerator
	baseURL     string
}

// Option overrides one dependency of New, primarily for tests.
type Option func(*options)

// WithDB makes the app use d instead of opening one from the configuration.
// The caller keeps ownership of the database.
func WithDB(d *db.DB) Option {
	return func(o *options) { o.db = d }
}

// WithHTTPClient makes the app use client for feed fetching and LunaRoute.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.httpClient = client }
}

// WithBlueskyOptions overrides the Bluesky connector options, primarily for tests.
func WithBlueskyOptions(opts social.BlueskyOptions) Option {
	return func(o *options) { o.blueskyOpts = opts }
}

// WithLunaRouteClients replaces the configured AI clients. Any nil client
// falls back to the client built from the configuration.
func WithLunaRouteClients(embedder model.Embedder, decider model.Decider, llm model.TextGenerator) Option {
	return func(o *options) {
		o.embedder = embedder
		o.decider = decider
		o.llm = llm
	}
}

// WithLunaRouteBaseURL overrides the configured LunaRoute base URL.
func WithLunaRouteBaseURL(baseURL string) Option {
	return func(o *options) { o.baseURL = baseURL }
}

// New opens the database unless one is supplied, applies migrations, wires
// every subsystem, and registers the background job handlers.
func New(ctx context.Context, cfg config.Config, opts ...Option) (*App, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	d := o.db
	ownsDB := false
	if d == nil {
		var err error
		d, err = db.Open(ctx, cfg.DatabasePath)
		if err != nil {
			return nil, fmt.Errorf("app: open database: %w", err)
		}
		ownsDB = true
	}
	if err := db.Migrate(ctx, d); err != nil {
		if ownsDB {
			d.Close()
		}
		return nil, fmt.Errorf("app: migrate database: %w", err)
	}

	httpClient := o.httpClient
	if httpClient == nil {
		httpClient = feeds.NewSafeHTTPClient(feedHTTPTimeout, cfg.AllowPrivateFeeds)
	}

	if o.baseURL != "" {
		cfg = withLunaRouteBaseURL(cfg, o.baseURL)
	}
	aiClients, aiUsage := NewAIClientsWithDB(cfg, d, o.httpClient)

	embedder := o.embedder
	if embedder == nil {
		embedder = aiClients.Embedder
	}
	decider := o.decider
	if decider == nil {
		decider = aiClients.Decider
	}
	llm := o.llm
	if llm == nil {
		llm = aiClients.LLM
	}

	queue := jobs.NewQueue(d)
	discoverer := feeds.NewDiscoverer(httpClient)
	poller := feeds.NewPoller(d, httpClient, queue, cfg.PollerWorkers).WithDiscoverer(discoverer)
	hydrator := feeds.NewHydrator(d, httpClient)
	opml := feeds.NewOPMLService(d)
	ruleService := service.NewRuleService(d)
	promptService := service.NewPromptService(d)

	articleEmbedder := clustering.NewArticleEmbedder(d, embedder, queue, cfg.EmbedModel)
	clusterer := clustering.NewStoryClusterer(d, decider, queue, clustering.StoryConfig{
		EmbedModel:      cfg.EmbedModel,
		DeciderModel:    cfg.DeciderModel,
		SimThreshold:    cfg.StorySimThreshold,
		DecideThreshold: cfg.StoryDecideThreshold,
	})
	sanitizeHTML := func(raw string) string {
		clean, _ := feeds.SanitizeHTML(raw)
		return clean
	}
	overviewer := clustering.NewOverviewGenerator(d, llm, cfg.LLMModel, sanitizeHTML).
		WithPromptResolver(promptService)
	editionGenerator := clustering.NewEditionGenerator(d, llm, cfg.LLMModel, cfg.Timezone, sanitizeHTML).
		WithPromptResolver(promptService).
		WithMaxTopicWorkers(cfg.LLMConcurrency)
	topics := clustering.NewTopicManager(d, decider, llm, clustering.TopicConfig{
		EmbedModel:      cfg.EmbedModel,
		DeciderModel:    cfg.DeciderModel,
		LLMModel:        cfg.LLMModel,
		DecideThreshold: cfg.TopicDecideThreshold,
	}).WithEmbedder(embedder).WithPromptResolver(promptService)
	ranker := ranking.NewRanker(d, cfg.EmbedModel, cfg.DimThreshold)

	aiReady := cfg.AIReady() || (o.embedder != nil && o.decider != nil && o.llm != nil)
	// Coverage only talks to the embedding and decider models when AI is
	// configured; otherwise interactive lookups fall back to stored vectors.
	var coverageEmbedder model.Embedder
	var coverageDecider model.Decider
	if aiReady {
		coverageEmbedder = embedder
		coverageDecider = decider
	}
	editionService := service.NewEditionService(d, queue, aiReady)
	coverageService := service.NewCoverageService(d, coverageEmbedder, coverageDecider,
		cfg.EmbedModel, cfg.DeciderModel)
	comparisonService := service.NewComparisonService(d).WithSourceGroups(clusterer.SourceGroups())
	if aiReady {
		comparisonService = comparisonService.WithAI(service.ComparisonAI{
			LLM: llm, LLMModel: cfg.LLMModel, Decider: decider, DeciderModel: cfg.DeciderModel,
		})
	}
	bskyOpts := o.blueskyOpts
	if bskyOpts.HTTPClient == nil {
		if o.httpClient != nil {
			bskyOpts.HTTPClient = o.httpClient
		} else {
			bskyOpts.HTTPClient = feeds.NewSafeHTTPClient(socialHTTPTimeout, cfg.AllowPrivateFeeds)
		}
	}
	blueskyConnector := social.NewBlueskyConnector(bskyOpts)
	jsonFeedConnector := social.NewJSONFeedConnector(social.JSONFeedOptions{HTTPClient: bskyOpts.HTTPClient})
	feedbackConnector := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: bskyOpts.HTTPClient})
	hnConnector := social.NewHNConnector(social.DiscussionOptions{HTTPClient: bskyOpts.HTTPClient})
	lobstersConnector := social.NewLobstersConnector(social.DiscussionOptions{HTTPClient: bskyOpts.HTTPClient})
	socialService := service.NewSocialService(d, map[string]social.SocialConnector{
		"bluesky":  blueskyConnector,
		"jsonfeed": jsonFeedConnector,
		"feedback": feedbackConnector,
		"hn":       hnConnector,
		"lobsters": lobstersConnector,
	}, queue, aiReady).WithEmbedModel(cfg.EmbedModel)
	socialClusterer := clustering.NewSocialClusterer(d, embedder, decider, promptService, clustering.SocialClusterConfig{
		EmbedModel:   cfg.EmbedModel,
		DeciderModel: cfg.DeciderModel,
	})
	stream := service.NewStreamService(d).WithEditions(editionService).WithSocial(socialService)
	searchService := service.NewSearchService(d, coverageEmbedder, cfg.EmbedModel, stream)
	var askLLM model.TextGenerator
	if aiReady {
		askLLM = llm
	}
	askService := service.NewAskService(d, searchService, askLLM, cfg.LLMModel)
	mutations := service.NewMutationService(d, ranker)
	retentionService := service.NewRetentionService(d).WithSourceGroups(clusterer.SourceGroups())
	feedService := service.NewFeedService(d, discoverer, poller, opml).
		WithEmbedModel(cfg.EmbedModel)
	topicService := service.NewTopicService(d, queue)
	if aiReady {
		topicService = topicService.WithPreviewer(topics)
	}
	tokenService := service.NewTokenService(d)
	webhookHTTP := feeds.NewSafeHTTPClient(15*time.Second, cfg.AllowPrivateFeeds)
	if o.httpClient != nil {
		webhookHTTP = o.httpClient
	}
	webhookService := service.NewWebhookService(d, webhookHTTP, queue)
	outFeedService := service.NewOutFeedService(d, editionService, cfg.PublicURL)
	savedService := service.NewSavedService(d, httpClient, queue, stream, aiReady).WithWebhooks(webhookService)
	mutations = mutations.WithWebhooks(webhookService)

	authService := service.NewAuthService(d)
	sessionSecret := cfg.SessionSecret
	var err error
	if sessionSecret == "" {
		sessionSecret, err = authService.EnsureSessionSecret(ctx)
		if err != nil {
			if ownsDB {
				d.Close()
			}
			return nil, fmt.Errorf("app: resolve session secret: %w", err)
		}
	}
	passkeyService := service.NewPasskeyService(d, authService, cfg.PublicURL, cfg.RPID, cfg.RPOrigins)
	deviceAuthService := service.NewDeviceAuthService(d, tokenService, cfg.PublicURL)
	loginLimiter := api.NewRateLimiter(10, 5*time.Minute)
	passkeyBeginLimiter := api.NewRateLimiter(20, 5*time.Minute)
	deviceStartLimiter := api.NewRateLimiter(10, 5*time.Minute)
	deviceTokenLimiter := api.NewRateLimiter(60, 5*time.Minute)
	deviceApproveLimiter := api.NewRateLimiter(15, 5*time.Minute)

	auth, err := api.NewAuthManager(cfg.Password, cfg.PasswordHash, sessionSecret)
	if err != nil {
		if ownsDB {
			d.Close()
		}
		return nil, fmt.Errorf("app: configure auth: %w", err)
	}
	auth = auth.WithAPIToken(cfg.APIToken).
		WithTokenVerifier(tokenService).
		WithAuthStore(authStoreAdapter{auth: authService}).
		WithAuthDisabled(cfg.AuthDisabled).
		WithLoginRateLimiter(loginLimiter).
		WithSecureCookies(strings.HasPrefix(strings.ToLower(cfg.PublicURL), "https://")).
		WithPasskeysEnabled(func(r *http.Request) bool {
			return passkeyService.PasskeysEnabledForOrigin(api.RequestOrigin(r))
		}).
		WithOIDC(cfg.OIDC.Enabled(), cfg.OIDC.Only, cfg.OIDC.ProviderName)

	var oidcLogin *api.OIDCLogin
	if cfg.OIDC.Enabled() {
		oidcLogin = api.NewOIDCLogin(api.OIDCSettings{
			Issuer:        cfg.OIDC.Issuer,
			ClientID:      cfg.OIDC.ClientID,
			ClientSecret:  cfg.OIDC.ClientSecret,
			RedirectURL:   cfg.OIDC.RedirectURL,
			Scopes:        cfg.OIDC.Scopes,
			UsernameClaim: cfg.OIDC.UsernameClaim,
			AllowedUsers:  cfg.OIDC.AllowedUsers,
		}, auth, authService, loginLimiter, nil)
	}

	spaFS, err := web.DistFS()
	if err != nil {
		if ownsDB {
			d.Close()
		}
		return nil, fmt.Errorf("app: load web assets: %w", err)
	}

	handler := api.NewRouter(api.RouterDeps{
		Auth:                 auth,
		AuthService:          authService,
		Passkeys:             passkeyService,
		DeviceAuth:           deviceAuthService,
		LoginLimiter:         loginLimiter,
		PasskeyBeginLimiter:  passkeyBeginLimiter,
		DeviceStartLimiter:   deviceStartLimiter,
		DeviceTokenLimiter:   deviceTokenLimiter,
		DeviceApproveLimiter: deviceApproveLimiter,
		Stream:               stream,
		Mutations:            mutations,
		Feeds:                feedService,
		Rules:                ruleService,
		Topics:               topicService,
		Editions:             editionService,
		Coverage:             coverageService,
		Comparisons:          comparisonService,
		Prompts:              promptService,
		AISettings:           service.NewAISettingsService(d),
		AIUsage:              aiUsage,
		AIDailyTokenBudget:   cfg.AIDailyTokenBudget,
		Saved:                savedService,
		Webhooks:             webhookService,
		OutFeeds:             outFeedService,
		Search:               searchService,
		Ask:                  askService,
		Tokens:               tokenService,
		Social:               socialService,
		OIDC:                 oidcLogin,
		SPAFS:                spaFS,
	})

	application := &App{
		Cfg:              cfg,
		DB:               d,
		Queue:            queue,
		Poller:           poller,
		Hydrator:         hydrator,
		Discoverer:       discoverer,
		OPML:             opml,
		Embedder:         articleEmbedder,
		Clusterer:        clusterer,
		Overviewer:       overviewer,
		Topics:           topics,
		EditionGenerator: editionGenerator,
		SocialClusterer:  socialClusterer,
		Ranker:           ranker,
		Stream:           stream,
		Mutations:        mutations,
		Feeds:            feedService,
		TopicService:     topicService,
		Editions:         editionService,
		Coverage:         coverageService,
		PromptService:    promptService,
		AIUsage:          aiUsage,
		Webhooks:         webhookService,
		OutFeeds:         outFeedService,
		Comparisons:      comparisonService,
		Social:           socialService,
		Retention:        retentionService,
		Search:           searchService,
		Ask:              askService,
		Auth:             auth,
		AuthService:      authService,
		Passkeys:         passkeyService,
		DeviceAuth:       deviceAuthService,
		Handler:          handler,
		ownsDB:           ownsDB,
		aiReady:          aiReady,
	}
	application.registerHandlers()
	if !aiReady {
		if err := queue.HoldDelayed(AIJobKinds...); err != nil {
			return nil, err
		}
	}

	if !auth.Enabled() {
		slog.Info("authentication disabled: set EDITION_PASSWORD or EDITION_PASSWORD_HASH to require login")
	} else if required, err := auth.SetupRequired(ctx); err == nil && required {
		slog.Info("authentication onboarding pending: complete first-run setup in the web UI")
	} else {
		slog.Info("authentication enabled")
	}
	return application, nil
}

// authStoreAdapter adapts the SQLite-backed AuthService to the API's AuthStore.
type authStoreAdapter struct {
	auth *service.AuthService
}

// UserCount reports how many owner accounts exist.
func (a authStoreAdapter) UserCount(ctx context.Context) (int, error) {
	return a.auth.UserCount(ctx)
}

// PasskeyCount reports how many passkeys are enrolled across all users.
func (a authStoreAdapter) PasskeyCount(ctx context.Context) (int, error) {
	return a.auth.PasskeyCount(ctx)
}

// GetUserByID loads one user for session status; a missing user is not an
// error so a stale cookie just reports unauthenticated.
func (a authStoreAdapter) GetUserByID(ctx context.Context, id int64) (*api.AuthUser, error) {
	user, err := a.auth.GetUserByID(ctx, id)
	if errors.Is(err, service.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return toAPIAuthUser(user), nil
}

// AuthenticatePassword verifies a username/password pair.
func (a authStoreAdapter) AuthenticatePassword(ctx context.Context, username, password string) (*api.AuthUser, error) {
	user, err := a.auth.AuthenticatePassword(ctx, username, password)
	if err != nil {
		return nil, err
	}
	return toAPIAuthUser(user), nil
}

func toAPIAuthUser(user *model.User) *api.AuthUser {
	if user == nil {
		return nil
	}
	return &api.AuthUser{
		ID:             user.ID,
		Username:       user.Username,
		SessionVersion: user.SessionVersion,
		PasskeyCount:   user.PasskeyCount,
	}
}

// articlePayload is the job payload shared by article-scoped handlers.
type articlePayload struct {
	ArticleID int64 `json:"article_id"`
}

// clusterPayload is the job payload for cluster-scoped handlers.
type clusterPayload struct {
	ClusterID int64 `json:"cluster_id"`
}

// topicDiscoverPayload is the job payload for topic discovery.
type topicDiscoverPayload struct {
	LookbackDays int `json:"lookback_days"`
}

// topicBackfillPayload is the job payload for custom topic backfill.
type topicBackfillPayload struct {
	TopicID      int64 `json:"topic_id"`
	LookbackDays int   `json:"lookback_days"`
}

// socialSourcePayload is the job payload for source-scoped social jobs.
type socialSourcePayload struct {
	SourceID int64 `json:"source_id"`
}

// socialBacklinkPayload is the job payload for social backlink lookups.
type socialBacklinkPayload struct {
	CanonicalURL string `json:"canonical_url"`
	Platform     string `json:"platform,omitempty"`
}

// socialPostPayload is the job payload for social post embedding and clustering.
type socialPostPayload struct {
	SocialPostID int64 `json:"social_post_id"`
}

// registerHandlers installs every background pipeline handler on the queue.
func (a *App) registerHandlers() {
	a.Queue.Register(jobs.KindHydrate, func(ctx context.Context, payload []byte) error {
		var p articlePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Hydrator.HydrateArticle(ctx, p.ArticleID); err != nil {
			return fmt.Errorf("hydrate article %d: %w", p.ArticleID, err)
		}
		if err := a.Clusterer.SourceGroups().RecomputeArticle(ctx, p.ArticleID); err != nil && ctx.Err() == nil {
			slog.Warn("group sources after fetching article", "article_id", p.ArticleID, "error", err)
		}
		if !a.aiReady {
			return nil
		}
		// Use an empty dedupe key so re-hydrating a previously embedded article
		// still enqueues a fresh embedding pass over the new extracted text.
		if err := a.Queue.Enqueue(ctx, jobs.KindEmbed, "", p); err != nil {
			return fmt.Errorf("enqueue embed for article %d: %w", p.ArticleID, err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindEmbed, func(ctx context.Context, payload []byte) error {
		var p articlePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Embedder.EmbedArticle(ctx, p.ArticleID); err != nil {
			return fmt.Errorf("embed article %d: %w", p.ArticleID, err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindStoryCluster, func(ctx context.Context, payload []byte) error {
		var p articlePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if _, err := a.Clusterer.ClusterArticle(ctx, p.ArticleID); err != nil {
			return fmt.Errorf("cluster article %d: %w", p.ArticleID, err)
		}
		if err := a.Queue.Enqueue(ctx, jobs.KindRankRefresh, rankRefreshDedupeKey(time.Now()), struct{}{}); err != nil {
			return fmt.Errorf("enqueue rank refresh after article %d: %w", p.ArticleID, err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindClusterOverview, func(ctx context.Context, payload []byte) error {
		var p clusterPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Overviewer.GenerateOverview(ctx, p.ClusterID); err != nil {
			return fmt.Errorf("generate overview for cluster %d: %w", p.ClusterID, err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindTopicAssign, func(ctx context.Context, payload []byte) error {
		var p articlePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Topics.AssignArticleTopics(ctx, p.ArticleID); err != nil {
			return fmt.Errorf("assign topics to article %d: %w", p.ArticleID, err)
		}
		if err := a.Queue.Enqueue(ctx, jobs.KindRankRefresh, rankRefreshDedupeKey(time.Now()), struct{}{}); err != nil {
			return fmt.Errorf("enqueue rank refresh after article %d: %w", p.ArticleID, err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindTopicDiscover, func(ctx context.Context, payload []byte) error {
		var p topicDiscoverPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		lookbackDays := p.LookbackDays
		if lookbackDays <= 0 {
			lookbackDays = defaultTopicLookbackDays
		}
		if err := a.Topics.DiscoverTopics(ctx, lookbackDays); err != nil {
			return fmt.Errorf("discover topics: %w", err)
		}
		if err := a.Queue.Enqueue(ctx, jobs.KindRankRefresh, rankRefreshDedupeKey(time.Now()), struct{}{}); err != nil {
			return fmt.Errorf("enqueue rank refresh after topic discovery: %w", err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindTopicBackfill, func(ctx context.Context, payload []byte) error {
		var p topicBackfillPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if p.TopicID <= 0 {
			return fmt.Errorf("topic backfill: missing topic_id")
		}
		if _, err := a.Topics.BackfillTopic(ctx, p.TopicID, p.LookbackDays); err != nil {
			return fmt.Errorf("backfill topic %d: %w", p.TopicID, err)
		}
		if err := a.Queue.Enqueue(ctx, jobs.KindRankRefresh, rankRefreshDedupeKey(time.Now()), struct{}{}); err != nil {
			return fmt.Errorf("enqueue rank refresh after topic %d backfill: %w", p.TopicID, err)
		}
		return nil
	})

	a.Queue.Register(jobs.KindRankRefresh, func(ctx context.Context, _ []byte) error {
		if err := a.Ranker.RecomputeRecent(ctx); err != nil {
			return fmt.Errorf("recompute ranking: %w", err)
		}
		return nil
	})

	a.registerAIHandler(jobs.KindEditionGenerate, func(ctx context.Context, _ []byte) error {
		edition, err := a.EditionGenerator.GenerateEdition(ctx, time.Now().UTC())
		if err != nil {
			if editionEmptyContent(err) {
				slog.Info("edition generation skipped: no fresh stories", "reason", err)
				return nil
			}
			return fmt.Errorf("generate edition: %w", err)
		}
		slog.Info("edition generated", "edition_id", edition.ID, "title", edition.Title)
		if a.Webhooks != nil {
			if whErr := a.Webhooks.Emit(ctx, service.WebhookEventEditionGenerated, fmt.Sprintf("edition:%d", edition.ID), map[string]any{
				"edition_id": edition.ID, "cadence": edition.Cadence, "title": edition.Title,
				"source_article_count": edition.SourceArticleCount,
			}, service.WebhookEmitOptions{}); whErr != nil {
				slog.Warn("emit edition webhook failed", "edition_id", edition.ID, "error", whErr)
			}
		}
		return nil
	})

	a.registerAIHandler(jobs.KindWeeklyEditionGenerate, func(ctx context.Context, _ []byte) error {
		edition, err := a.EditionGenerator.GenerateWeeklyEdition(ctx, time.Now().UTC())
		if err != nil {
			if editionEmptyContent(err) {
				slog.Info("weekly edition generation skipped: no fresh stories", "reason", err)
				return nil
			}
			return fmt.Errorf("generate weekly edition: %w", err)
		}
		slog.Info("weekly edition generated", "edition_id", edition.ID, "title", edition.Title)
		if a.Webhooks != nil {
			if whErr := a.Webhooks.Emit(ctx, service.WebhookEventEditionGenerated, fmt.Sprintf("edition:%d", edition.ID), map[string]any{
				"edition_id": edition.ID, "cadence": edition.Cadence, "title": edition.Title,
				"source_article_count": edition.SourceArticleCount,
			}, service.WebhookEmitOptions{}); whErr != nil {
				slog.Warn("emit weekly edition webhook failed", "edition_id", edition.ID, "error", whErr)
			}
		}
		return nil
	})

	a.Queue.Register(jobs.KindWebhookDeliver, func(ctx context.Context, payload []byte) error {
		var p service.WebhookDeliverPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		return a.Webhooks.Deliver(ctx, p)
	})

	a.Queue.Register(service.JobKindSocialFollowsSync, func(ctx context.Context, payload []byte) error {
		var p socialSourcePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Social.RunSyncFollows(ctx, p.SourceID); err != nil {
			return fmt.Errorf("sync follows for source %d: %w", p.SourceID, err)
		}
		return nil
	})

	a.Queue.Register(service.JobKindSocialTimelinePoll, func(ctx context.Context, payload []byte) error {
		var p socialSourcePayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Social.RunPollTimeline(ctx, p.SourceID); err != nil {
			return fmt.Errorf("poll timeline for source %d: %w", p.SourceID, err)
		}
		if err := a.Queue.Enqueue(ctx, jobs.KindRankRefresh, rankRefreshDedupeKey(time.Now()), struct{}{}); err != nil {
			return fmt.Errorf("enqueue rank refresh after social poll %d: %w", p.SourceID, err)
		}
		return nil
	})

	a.Queue.Register(service.JobKindSocialBacklink, func(ctx context.Context, payload []byte) error {
		var p socialBacklinkPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.Social.RunBacklinkFetchPlatform(ctx, p.CanonicalURL, p.Platform); err != nil {
			return fmt.Errorf("fetch social backlinks for %q (%s): %w", p.CanonicalURL, p.Platform, err)
		}
		return nil
	})

	a.registerAIHandler(service.JobKindSocialEmbedPost, func(ctx context.Context, payload []byte) error {
		var p socialPostPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.SocialClusterer.EmbedPost(ctx, p.SocialPostID); err != nil {
			return fmt.Errorf("embed social post %d: %w", p.SocialPostID, err)
		}
		dedupeKey := fmt.Sprintf("social_cluster_post:%d", p.SocialPostID)
		if err := a.Queue.Enqueue(ctx, service.JobKindSocialClusterPost, dedupeKey, p); err != nil {
			return fmt.Errorf("enqueue cluster for social post %d: %w", p.SocialPostID, err)
		}
		return nil
	})

	a.registerAIHandler(service.JobKindSocialClusterPost, func(ctx context.Context, payload []byte) error {
		var p socialPostPayload
		if err := decodeJobPayload(payload, &p); err != nil {
			return err
		}
		if err := a.SocialClusterer.ClusterPost(ctx, p.SocialPostID); err != nil {
			return fmt.Errorf("cluster social post %d: %w", p.SocialPostID, err)
		}
		if err := a.SocialClusterer.AssignTopics(ctx, p.SocialPostID); err != nil {
			return fmt.Errorf("assign topics for social post %d: %w", p.SocialPostID, err)
		}
		return nil
	})

	a.Queue.Register(jobs.KindRetentionPrune, func(ctx context.Context, _ []byte) error {
		res, err := a.Retention.Prune(ctx, service.PruneOptions{
			ArticleDays:         a.Cfg.RetentionDays,
			UnreadArticleDays:   a.Cfg.UnreadRetentionDays,
			SocialDays:          a.Cfg.SocialRetentionDays,
			Vacuum:              a.Cfg.RetentionVacuum,
			VacuumOnlyIfDeleted: true,
		})
		if err != nil {
			return fmt.Errorf("retention prune: %w", err)
		}
		slog.Info("retention prune complete",
			"articles_deleted", res.ArticlesDeleted,
			"read_articles_deleted", res.ReadArticlesDeleted,
			"unread_articles_deleted", res.UnreadArticlesDeleted,
			"article_embeddings_deleted", res.ArticleEmbeddingsDeleted,
			"clusters_deleted", res.ClustersDeleted,
			"clusters_updated", res.ClustersUpdated,
			"social_posts_deleted", res.SocialPostsDeleted,
			"social_embeddings_deleted", res.SocialEmbeddingsDeleted,
			"social_accounts_deleted", res.SocialAccountsDeleted,
			"backlink_cache_deleted", res.BacklinkCacheDeleted,
			"coverage_cache_deleted", res.CoverageCacheDeleted,
			"feedback_deleted", res.FeedbackDeleted,
			"jobs_deleted", res.JobsDeleted,
			"vacuumed", res.Vacuumed)
		return nil
	})
}

// editionEmptyContent reports whether the generator found nothing to publish.
func editionEmptyContent(err error) bool {
	return errors.Is(err, clustering.ErrEditionEmpty)
}

// AIJobKinds lists the job kinds that need an AI provider. Without one, a fresh
// job of these kinds finishes without doing anything, and one delayed by an
// outage waits.
var AIJobKinds = []string{
	jobs.KindEmbed,
	jobs.KindStoryCluster,
	jobs.KindClusterOverview,
	jobs.KindTopicAssign,
	jobs.KindTopicDiscover,
	jobs.KindTopicBackfill,
	jobs.KindEditionGenerate,
	jobs.KindWeeklyEditionGenerate,
	service.JobKindSocialEmbedPost,
	service.JobKindSocialClusterPost,
}

// registerAIHandler installs an AI-backed handler that no-ops when the app has
// no AI provider configured. Jobs left over from an import or from a server
// that previously had a key then finish cleanly instead of dead-lettering.
// It panics if kind is missing from AIJobKinds.
func (a *App) registerAIHandler(kind string, fn func(ctx context.Context, payload []byte) error) {
	if !slices.Contains(AIJobKinds, kind) {
		panic(fmt.Sprintf("AI job kind %q is missing from AIJobKinds", kind))
	}
	a.Queue.Register(kind, func(ctx context.Context, payload []byte) error {
		if !a.aiReady {
			return nil
		}
		return fn(ctx, payload)
	})
}

// rankRefreshDedupeKey buckets background rank_refresh jobs into 30-second
// windows so bursty clustering/topic batches do not queue hundreds of duplicate
// full-window recomputations.
func rankRefreshDedupeKey(now time.Time) string {
	return fmt.Sprintf("rank_refresh:%d", now.UTC().Unix()/30)
}

// decodeJobPayload decodes one JSON job payload into dst.
func decodeJobPayload(payload []byte, dst any) error {
	if err := json.Unmarshal(payload, dst); err != nil {
		return fmt.Errorf("decode job payload: %w", err)
	}
	return nil
}

// RunServer starts the feed poller, job workers, and, when AI is configured,
// periodic topic discovery, the edition scheduler, and the low-priority
// embedding backfill, plus the HTTP server. It returns when ctx is canceled or
// the server stops with an error, after a graceful shutdown.
func (a *App) RunServer(ctx context.Context) error {
	if a.ownsDB {
		defer a.DB.Close()
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup

	// Load the int8 vector slab in the background so /api/health answers
	// immediately on boot instead of waiting for a large archive to warm.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if a.Cfg.EmbedModel == "" {
			return
		}
		if err := a.DB.Vectors().Warm(ctx, a.Cfg.EmbedModel); err != nil && ctx.Err() == nil {
			slog.Warn("warm vector index", "model", a.Cfg.EmbedModel, "error", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := a.Poller.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("feed poller stopped", "error", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := a.Queue.Run(ctx, queueWorkers); err != nil {
			slog.Error("job queue stopped", "error", err)
		}
	}()

	if !a.aiReady {
		slog.Warn("AI jobs are disabled: set LUNAROUTE_API_KEY, or choose a provider for each AI role, to run embedding, clustering, and topic jobs",
			"missing_roles", strings.Join(a.Cfg.MissingAIRoles(), ", "))
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runSocialScheduler(ctx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runJobCleanup(ctx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runSourceSweep(ctx)
	}()

	if a.Cfg.RetentionEnabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.runRetentionScheduler(ctx)
		}()
	}

	if a.aiReady {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.runTopicDiscovery(ctx)
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			a.runEditionScheduler(ctx)
		}()

		if a.Cfg.WeeklySchedule != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.runWeeklyEditionScheduler(ctx, *a.Cfg.WeeklySchedule)
			}()
		}

		if a.Cfg.EmbedBackfill {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.runEmbedBackfill(ctx)
			}()
		}
	}

	server := &http.Server{
		Addr:              a.Cfg.Addr,
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
			a.Comparisons.Shutdown()
			wg.Wait()
			return fmt.Errorf("app: serve HTTP: %w", err)
		}
	}

	// Requests waiting for a comparison would hold up the HTTP shutdown.
	a.Comparisons.Shutdown()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()
	shutdownErr := server.Shutdown(shutdownCtx)

	cancel()
	wg.Wait()

	if shutdownErr != nil {
		return fmt.Errorf("app: shut down HTTP server: %w", shutdownErr)
	}
	return nil
}

// runSocialScheduler checks for due social polls, follow syncs, and backlink
// enrichment at startup and every socialSchedulerInterval.
func (a *App) runSocialScheduler(ctx context.Context) {
	if err := a.enqueueDueSocialJobs(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
		slog.Error("enqueue initial social jobs", "error", err)
	}

	ticker := time.NewTicker(socialSchedulerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.enqueueDueSocialJobs(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
				slog.Error("enqueue periodic social jobs", "error", err)
			}
		}
	}
}

// runJobCleanup deletes old finished jobs at startup and every
// jobCleanupInterval whether or not article retention is enabled.
func (a *App) runJobCleanup(ctx context.Context) {
	a.cleanupFinishedJobs(ctx)

	ticker := time.NewTicker(jobCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.cleanupFinishedJobs(ctx)
		}
	}
}

func (a *App) cleanupFinishedJobs(ctx context.Context) {
	deleted, err := a.Queue.CleanupFinished(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("cleanup finished jobs", "error", err)
		}
		return
	}
	if deleted > 0 {
		slog.Info("cleaned up finished jobs", "deleted", deleted)
	}
}

// runSourceSweep fills in missing independent source counts at startup and
// every sourceSweepInterval. The first pass covers stories from before an
// upgrade. It needs no AI provider.
func (a *App) runSourceSweep(ctx context.Context) {
	a.sweepSourceGroups(ctx)

	ticker := time.NewTicker(sourceSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.sweepSourceGroups(ctx)
		}
	}
}

func (a *App) sweepSourceGroups(ctx context.Context) {
	updated, err := a.Clusterer.SourceGroups().Sweep(ctx, time.Now().Add(-clustering.SourceGroupWindow))
	if err != nil && ctx.Err() == nil {
		slog.Error("group story sources", "error", err)
	}
	if updated > 0 {
		slog.Info("grouped story sources", "stories", updated)
	}
}

// runRetentionScheduler enqueues one retention pass at startup and every
// retentionInterval thereafter.
func (a *App) runRetentionScheduler(ctx context.Context) {
	if err := a.enqueueRetentionPrune(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
		slog.Error("enqueue initial retention prune", "error", err)
	}

	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.enqueueRetentionPrune(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
				slog.Error("enqueue periodic retention prune", "error", err)
			}
		}
	}
}

// enqueueRetentionPrune queues one retention pass deduped per UTC day.
func (a *App) enqueueRetentionPrune(ctx context.Context, now time.Time) error {
	dedupeKey := fmt.Sprintf("retention_prune:%s", now.UTC().Format("2006-01-02"))
	return a.Queue.EnqueueOnce(ctx, jobs.KindRetentionPrune, dedupeKey, struct{}{})
}

// enqueueDueSocialJobs schedules due timeline polls, follow syncs, and
// multi-source cluster backlink lookups.
func (a *App) enqueueDueSocialJobs(ctx context.Context, now time.Time) error {
	nowUTC := now.UTC()
	pollCutoff := nowUTC.Add(-socialPollInterval)
	followsCutoff := nowUTC.Add(-socialFollowsInterval)

	type dueSource struct {
		id              int64
		platform        string
		authMode        string
		cfgJSON         string
		followsSyncedAt *time.Time
		lastSyncedAt    *time.Time
	}
	rows, err := a.DB.Query(ctx, `
		SELECT id, platform, auth_mode, config_json, follows_synced_at, last_synced_at
		FROM social_sources
		WHERE enabled = 1
		ORDER BY id ASC`)
	if err != nil {
		return fmt.Errorf("query enabled social sources: %w", err)
	}
	var sources []dueSource
	for rows.Next() {
		var s dueSource
		if err := rows.Scan(&s.id, &s.platform, &s.authMode, &s.cfgJSON,
			db.ScanNullTime(&s.followsSyncedAt), db.ScanNullTime(&s.lastSyncedAt)); err != nil {
			rows.Close()
			return fmt.Errorf("scan social source: %w", err)
		}
		sources = append(sources, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate social sources: %w", err)
	}
	rows.Close()

	var networkPlatforms []string
	seenNetPlat := make(map[string]bool)
	pollBucket := nowUTC.Unix() / int64(socialPollInterval/time.Second)
	followsBucket := nowUTC.Unix() / int64(socialFollowsInterval/time.Second)
	for _, s := range sources {
		if s.authMode == "push_only" {
			continue
		}
		cfg := model.SocialSourceConfig{VoiceScope: "follows_and_network"}
		if strings.TrimSpace(s.cfgJSON) != "" && s.cfgJSON != "{}" {
			_ = json.Unmarshal([]byte(s.cfgJSON), &cfg)
		}
		if cfg.VoiceScope == "" {
			cfg.VoiceScope = "follows_and_network"
		}
		if !seenNetPlat[s.platform] && cfg.VoiceScope == "follows_and_network" && (a.Social == nil || a.Social.HasBacklinks(s.platform)) {
			seenNetPlat[s.platform] = true
			networkPlatforms = append(networkPlatforms, s.platform)
		}
		if s.lastSyncedAt == nil || !s.lastSyncedAt.After(pollCutoff) {
			dedupeKey := fmt.Sprintf("social_timeline_poll:%d:%d", s.id, pollBucket)
			if err := a.Queue.EnqueueOnce(ctx, service.JobKindSocialTimelinePoll, dedupeKey, socialSourcePayload{SourceID: s.id}); err != nil {
				return fmt.Errorf("enqueue social timeline poll for source %d: %w", s.id, err)
			}
		}
		if (a.Social == nil || a.Social.HasFollows(s.platform)) && (s.followsSyncedAt == nil || !s.followsSyncedAt.After(followsCutoff)) {
			dedupeKey := fmt.Sprintf("social_follows_sync:%d:%d", s.id, followsBucket)
			if err := a.Queue.EnqueueOnce(ctx, service.JobKindSocialFollowsSync, dedupeKey, socialSourcePayload{SourceID: s.id}); err != nil {
				return fmt.Errorf("enqueue social follows sync for source %d: %w", s.id, err)
			}
		}
	}

	if len(networkPlatforms) == 0 {
		return nil
	}

	nowStr := db.FormatTime(nowUTC)
	windowStart := db.FormatTime(nowUTC.Add(-socialBacklinkWindow))
	backlinkBucket := nowUTC.Unix() / int64(socialSchedulerInterval/time.Second)
	for _, networkPlatform := range networkPlatforms {
		urlRows, err := a.DB.Query(ctx, `
			SELECT COALESCE(NULLIF(trim(a.canonical_url), ''), a.url) AS target_url
			FROM story_clusters sc
			JOIN story_cluster_articles sca ON sca.cluster_id = sc.id
			JOIN articles a ON a.id = sca.article_id
			JOIN feeds f ON f.id = a.feed_id
			WHERE sc.distinct_feed_count >= 2
			  AND sc.last_published_at >= ?
			  AND f.kind NOT IN ('manual', 'social')
			  AND COALESCE(NULLIF(trim(a.canonical_url), ''), a.url) LIKE 'http%'
			  AND NOT EXISTS (
				SELECT 1 FROM social_backlink_cache sbc
				WHERE sbc.platform = ?
				  AND sbc.canonical_url = COALESCE(NULLIF(trim(a.canonical_url), ''), a.url)
				  AND sbc.expires_at > ?
			  )
			ORDER BY sc.last_published_at DESC, sc.id DESC, a.published_at DESC, a.id ASC
			LIMIT 60`, windowStart, networkPlatform, nowStr)
		if err != nil {
			return fmt.Errorf("query cluster backlink candidates for %s: %w", networkPlatform, err)
		}
		var candidates []string
		seenURLs := make(map[string]bool)
		for urlRows.Next() {
			var rawURL string
			if err := urlRows.Scan(&rawURL); err != nil {
				urlRows.Close()
				return fmt.Errorf("scan cluster backlink URL: %w", err)
			}
			cu := feeds.CanonicalizeURL(feeds.SafeHTTPURL(rawURL))
			if cu == "" || seenURLs[cu] {
				continue
			}
			seenURLs[cu] = true
			candidates = append(candidates, cu)
			if len(candidates) >= socialBacklinkBatchLimit {
				break
			}
		}
		if err := urlRows.Err(); err != nil {
			urlRows.Close()
			return fmt.Errorf("iterate cluster backlink URLs: %w", err)
		}
		urlRows.Close()

		for _, cu := range candidates {
			dedupeKey := fmt.Sprintf("social_backlink_fetch:%s:%s:%d", networkPlatform, cu, backlinkBucket)
			if err := a.Queue.EnqueueOnce(ctx, service.JobKindSocialBacklink, dedupeKey, socialBacklinkPayload{CanonicalURL: cu, Platform: networkPlatform}); err != nil {
				return fmt.Errorf("enqueue backlink fetch for %q (%s): %w", cu, networkPlatform, err)
			}
		}
	}
	return nil
}

// runTopicDiscovery performs the startup discovery gate and then asks for a
// fresh discovery every topicDiscoveryInterval.
func (a *App) runTopicDiscovery(ctx context.Context) {
	a.maybeDiscoverInitialTopics(ctx)

	ticker := time.NewTicker(topicDiscoveryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.enqueueTopicDiscovery(ctx, ""); err != nil && ctx.Err() == nil {
				slog.Error("enqueue periodic topic discovery", "error", err)
			}
		}
	}
}

// maybeDiscoverInitialTopics enqueues discovery at startup when no topic is
// active yet and enough articles are embedded to make clustering meaningful.
func (a *App) maybeDiscoverInitialTopics(ctx context.Context) {
	var activeTopics, embeddedArticles int
	err := a.DB.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM topics WHERE status = 'active'),
			(SELECT count(*) FROM article_embeddings)`).Scan(&activeTopics, &embeddedArticles)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("check initial topic discovery", "error", err)
		}
		return
	}
	if activeTopics != 0 || embeddedArticles < initialTopicDiscoveryArticles {
		return
	}
	if err := a.enqueueTopicDiscovery(ctx, ""); err != nil && ctx.Err() == nil {
		slog.Error("enqueue initial topic discovery", "error", err)
	}
}

// hasUnfinishedJob reports whether a job of kind is waiting or running. During
// a long AI outage it keeps scheduled jobs from stacking up and then all
// running, and costing money, at once.
func (a *App) hasUnfinishedJob(ctx context.Context, kind string) (bool, error) {
	var unfinished bool
	if err := a.DB.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = ? AND status IN ('pending', 'running'))`,
		kind).Scan(&unfinished); err != nil {
		return false, fmt.Errorf("check unfinished %s job: %w", kind, err)
	}
	return unfinished, nil
}

// enqueueTopicDiscovery queues one topic discovery job for the configured
// window unless one is already waiting or running.
func (a *App) enqueueTopicDiscovery(ctx context.Context, dedupeKey string) error {
	if unfinished, err := a.hasUnfinishedJob(ctx, jobs.KindTopicDiscover); err != nil || unfinished {
		return err
	}
	lookbackDays := a.Cfg.ClusterWindowDays
	if lookbackDays <= 0 {
		lookbackDays = defaultTopicLookbackDays
	}
	return a.Queue.Enqueue(ctx, jobs.KindTopicDiscover, dedupeKey,
		topicDiscoverPayload{LookbackDays: lookbackDays})
}

// runEditionScheduler enqueues the first edition at startup when the archive
// has material, then triggers on the configured wall-clock EDITION_SCHEDULE
// (or every six hours when unset).
func (a *App) runEditionScheduler(ctx context.Context) {
	a.maybeGenerateInitialEdition(ctx)

	if len(a.Cfg.EditionSchedule) > 0 {
		loc, err := time.LoadLocation(a.Cfg.Timezone)
		if err != nil {
			loc = time.UTC
		}
		for {
			next := NextScheduledSlot(time.Now(), loc, a.Cfg.EditionSchedule)
			wait := time.Until(next)
			if wait < 0 {
				wait = 0
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				hasNew, err := a.EditionGenerator.HasNewArticlesSinceLatest(ctx)
				if err != nil {
					if ctx.Err() == nil {
						slog.Error("check for new edition material", "error", err)
					}
					continue
				}
				if !hasNew {
					continue
				}
				dedupe := fmt.Sprintf("edition_generate:%s", next.In(loc).Format("2006-01-02-15-04"))
				if err := a.enqueueEditionGenerationWithKey(ctx, dedupe); err != nil && ctx.Err() == nil {
					slog.Error("enqueue scheduled edition generation", "error", err)
				}
			}
		}
	}

	ticker := time.NewTicker(editionSchedulerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hasNew, err := a.EditionGenerator.HasNewArticlesSinceLatest(ctx)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("check for new edition material", "error", err)
				}
				continue
			}
			if !hasNew {
				continue
			}
			if err := a.enqueueEditionGeneration(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("enqueue periodic edition generation", "error", err)
			}
		}
	}
}

func (a *App) runWeeklyEditionScheduler(ctx context.Context, sched config.WeeklySchedule) {
	loc, err := time.LoadLocation(a.Cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	for {
		next := NextWeeklySlot(time.Now(), loc, sched)
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			now := time.Now()
			hasNew, err := a.EditionGenerator.HasNewArticlesForWeekly(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("check for weekly edition material", "error", err)
				}
				continue
			}
			if !hasNew {
				continue
			}
			if unfinished, err := a.hasUnfinishedJob(ctx, jobs.KindWeeklyEditionGenerate); err != nil || unfinished {
				if err != nil && ctx.Err() == nil {
					slog.Error("check unfinished weekly edition job", "error", err)
				}
				continue
			}
			year, week := next.In(loc).ISOWeek()
			dedupe := fmt.Sprintf("weekly_edition_generate:%04d-W%02d", year, week)
			if err := a.Queue.EnqueueOnce(ctx, jobs.KindWeeklyEditionGenerate, dedupe, struct{}{}); err != nil && ctx.Err() == nil {
				slog.Error("enqueue weekly edition generation", "error", err)
			}
		}
	}
}

// maybeGenerateInitialEdition enqueues the first edition when none exists and
// the archive has at least one active topic plus recent articles.
func (a *App) maybeGenerateInitialEdition(ctx context.Context) {
	var editions int
	if err := a.DB.QueryRow(ctx, `SELECT count(*) FROM editions`).Scan(&editions); err != nil {
		if ctx.Err() == nil {
			slog.Error("check initial edition", "error", err)
		}
		return
	}
	if editions > 0 {
		return
	}
	hasNew, err := a.EditionGenerator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("check initial edition material", "error", err)
		}
		return
	}
	if !hasNew {
		return
	}
	if err := a.enqueueEditionGeneration(ctx, time.Now()); err != nil && ctx.Err() == nil {
		slog.Error("enqueue initial edition generation", "error", err)
	}
}

// enqueueEditionGeneration queues one generation job deduped by a six-hour
// bucket so scheduled checks cannot stack up. It does nothing while an earlier
// job is still waiting or running.
func (a *App) enqueueEditionGeneration(ctx context.Context, now time.Time) error {
	bucket := now.UTC().Unix() / int64(editionDedupeWindow/time.Second)
	return a.enqueueEditionGenerationWithKey(ctx, fmt.Sprintf("edition_generate:%d", bucket))
}

func (a *App) enqueueEditionGenerationWithKey(ctx context.Context, dedupeKey string) error {
	if unfinished, err := a.hasUnfinishedJob(ctx, jobs.KindEditionGenerate); err != nil || unfinished {
		return err
	}
	return a.Queue.EnqueueOnce(ctx, jobs.KindEditionGenerate, dedupeKey, struct{}{})
}

// runEmbedBackfill embeds the historical archive in the background while
// yielding to live pipeline jobs.
func (a *App) runEmbedBackfill(ctx context.Context) {
	backoff := embedBackfillInitialBackoff
	for {
		if ctx.Err() != nil {
			return
		}

		live, err := a.liveJobCount(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("embed backfill: count live jobs", "error", err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextEmbedBackfillBackoff(backoff)
			continue
		}
		if live > 0 {
			if !sleepCtx(ctx, embedBackfillJobYield) {
				return
			}
			continue
		}

		embedded, err := a.Embedder.EmbedArchiveBatch(ctx, embedBackfillBatchSize)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("embed backfill: embed archive batch", "error", err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextEmbedBackfillBackoff(backoff)
			continue
		}
		backoff = embedBackfillInitialBackoff
		if embedded == 0 {
			if !sleepCtx(ctx, embedBackfillIdleInterval) {
				return
			}
			continue
		}
		if !sleepCtx(ctx, embedBackfillBatchPause) {
			return
		}
	}
}

// liveJobCount counts running and runnable pipeline jobs, including the live
// embed/cluster chain the backfill must not compete with. Jobs waiting for a
// later retry are left out, because one can wait for days during an outage.
func (a *App) liveJobCount(ctx context.Context) (int64, error) {
	var count int64
	if err := a.DB.QueryRow(ctx, `
		SELECT count(*) FROM jobs
		WHERE status = 'running' OR (status = 'pending' AND run_after <= ?)`, db.Now()).Scan(&count); err != nil {
		return 0, fmt.Errorf("count live jobs: %w", err)
	}
	return count, nil
}

// nextEmbedBackfillBackoff doubles the retry delay up to the cap.
func nextEmbedBackfillBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > embedBackfillMaxBackoff {
		return embedBackfillMaxBackoff
	}
	return next
}

// sleepCtx waits for d or until ctx is canceled, reporting whether the wait
// completed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// withLunaRouteBaseURL points every LunaRoute role at baseURL.
func withLunaRouteBaseURL(cfg config.Config, baseURL string) config.Config {
	cfg.LunaRouteBaseURL = baseURL
	for _, endpoint := range []*config.AIEndpoint{&cfg.EmbedEndpoint, &cfg.DeciderEndpoint, &cfg.LLMEndpoint} {
		if endpoint.Provider == config.ProviderLunaRoute {
			endpoint.BaseURL = baseURL
		}
	}
	return cfg
}
