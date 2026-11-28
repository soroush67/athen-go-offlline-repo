INSERT INTO repositories (name, type, upstream_url, description, enabled)
VALUES ('internal-hosted', 'hosted', '', 'مخزن داخلی برای module‌های private', true)
ON CONFLICT DO NOTHING;
