-- Only approved plans are public: a paid plan waiting for (or refused by) review is visible to its host alone.
CREATE OR REPLACE VIEW plans_discoverable AS
 SELECT id, city_id, host_id, venue_id, title, description, category_id, starts_at, ends_at, capacity, confirmed_count,
        price_minor, currency, status, location, created_at, updated_at, join_mode, visibility, community_id,
        requires_entitlement, series_id
   FROM plans p
  WHERE status = 'published'::plan_status AND visibility = 'public'::plan_visibility AND review_status = 'approved'
    AND (series_id IS NULL OR id = (SELECT s.id FROM plans s
          WHERE s.series_id = p.series_id AND s.status = 'published'::plan_status AND s.review_status = 'approved' AND s.starts_at > now()
          ORDER BY s.starts_at LIMIT 1));
