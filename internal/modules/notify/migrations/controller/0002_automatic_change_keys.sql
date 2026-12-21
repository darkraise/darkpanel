-- The failure of an automatic deploy or update is an event of one change or
-- one refused commit, so its key is stored once, like change.failed's. Of
-- events stored before with the same key the first stays.
DELETE FROM notify_events
    WHERE kind IN ('stack.deploy_failed', 'image.auto_update_failed')
      AND id NOT IN (SELECT min(id) FROM notify_events
          WHERE kind IN ('stack.deploy_failed', 'image.auto_update_failed') GROUP BY kind, dedupe_key);
CREATE UNIQUE INDEX notify_events_automatic_key ON notify_events (dedupe_key)
    WHERE kind IN ('stack.deploy_failed', 'image.auto_update_failed');
