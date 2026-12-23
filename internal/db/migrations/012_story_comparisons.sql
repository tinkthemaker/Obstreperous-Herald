-- The latest AI comparison of a story's sources. input_hash covers everything
-- the comparison was made from, so a mismatch means it is out of date.
CREATE TABLE story_comparisons (
	cluster_id INTEGER PRIMARY KEY REFERENCES story_clusters(id) ON DELETE CASCADE,
	input_hash TEXT NOT NULL,
	model TEXT NOT NULL,
	result_json TEXT NOT NULL,
	generated_at TEXT NOT NULL
);
