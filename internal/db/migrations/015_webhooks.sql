-- Outbound SSRF-safe signed webhook subscriptions and delivery dedupe log.
CREATE TABLE webhooks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL,
	secret_enc BLOB,
	events_json TEXT NOT NULL,
	topic_id INTEGER REFERENCES topics(id) ON DELETE SET NULL,
	min_independent_sources INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1 CONSTRAINT webhooks_enabled_check CHECK (enabled IN (0, 1)),
	last_status INTEGER,
	last_error TEXT,
	last_delivered_at TEXT,
	failure_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now')),
	updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now'))
);

CREATE TABLE webhook_sent_events (
	webhook_id INTEGER NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
	dedupe_key TEXT NOT NULL,
	sent_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now')),
	PRIMARY KEY (webhook_id, dedupe_key)
);
