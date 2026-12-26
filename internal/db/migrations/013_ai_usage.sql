-- Daily aggregate telemetry for AI requests, token usage, latency, and
-- provider errors per role, provider, and model.
CREATE TABLE ai_usage_daily (
	day TEXT NOT NULL,
	role TEXT NOT NULL,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	requests INTEGER NOT NULL DEFAULT 0,
	errors INTEGER NOT NULL DEFAULT 0,
	http_402 INTEGER NOT NULL DEFAULT 0,
	http_429 INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	total_latency_ms INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (day, role, provider, model)
);
