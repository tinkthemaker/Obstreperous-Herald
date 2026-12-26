-- Deterministic pre-AI rules applied as feed articles arrive.
CREATE TABLE feed_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL DEFAULT '',
	feed_id INTEGER REFERENCES feeds(id) ON DELETE CASCADE,
	priority INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1 CONSTRAINT feed_rules_enabled_check CHECK (enabled IN (0, 1)),
	title_regex TEXT NOT NULL DEFAULT '',
	url_regex TEXT NOT NULL DEFAULT '',
	author_regex TEXT NOT NULL DEFAULT '',
	min_words INTEGER NOT NULL DEFAULT 0,
	max_words INTEGER NOT NULL DEFAULT 0,
	action TEXT NOT NULL CONSTRAINT feed_rules_action_check
		CHECK (action IN ('drop_before_embed', 'auto_mark_read', 'auto_save', 'assign_topic')),
	action_topic_id INTEGER REFERENCES topics(id) ON DELETE CASCADE,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now')),
	updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now'))
);

CREATE INDEX idx_feed_rules_lookup ON feed_rules (enabled, feed_id, priority, id);

ALTER TABLE articles ADD COLUMN ai_excluded INTEGER NOT NULL DEFAULT 0
	CONSTRAINT articles_ai_excluded_check CHECK (ai_excluded IN (0, 1));
ALTER TABLE article_topics ADD COLUMN source TEXT NOT NULL DEFAULT 'ai';
