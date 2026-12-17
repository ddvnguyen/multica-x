-- M-959: the resolver's hot path is "open lease on this member/model that has
-- not expired". A partial index with now() in the predicate is rejected
-- (functions in index predicates must be IMMUTABLE), so the index is plain
-- and the expiry filter stays in the query, where it can use the index range.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_tier_session_lease_member_expiry
    ON tier_session_lease (tier_member_id, expires_at DESC);