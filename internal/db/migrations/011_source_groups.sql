-- Articles that carry the same text share a source group, named by the ID of
-- its earliest article. NULL means not computed yet, never "independent".
ALTER TABLE story_cluster_articles ADD COLUMN source_group_id INTEGER;
ALTER TABLE story_cluster_articles ADD COLUMN source_group_reason TEXT;
ALTER TABLE story_clusters ADD COLUMN independent_source_count INTEGER;
