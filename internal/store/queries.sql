-- Profile queries

-- name: GetProfile :one
SELECT id, resume_json, narrative, priorities_ranked, voice_examples, updated_at
FROM profile
ORDER BY id
LIMIT 1;

-- name: UpsertProfileResume :exec
INSERT INTO profile (id, resume_json, updated_at)
VALUES (1, $1, now())
ON CONFLICT (id) DO UPDATE
  SET resume_json = EXCLUDED.resume_json,
      updated_at = now();

-- name: UpsertProfileNarrative :exec
INSERT INTO profile (id, narrative, priorities_ranked, updated_at)
VALUES (1, $1, $2, now())
ON CONFLICT (id) DO UPDATE
  SET narrative = EXCLUDED.narrative,
      priorities_ranked = EXCLUDED.priorities_ranked,
      updated_at = now();

-- name: UpsertProfilePriorities :exec
INSERT INTO profile (id, priorities_ranked, updated_at)
VALUES (1, $1, now())
ON CONFLICT (id) DO UPDATE
  SET priorities_ranked = EXCLUDED.priorities_ranked,
      updated_at = now();

-- Settings queries

-- name: GetSetting :one
SELECT value FROM settings WHERE key = $1;

-- name: SetSetting :exec
INSERT INTO settings (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

-- Events queries

-- name: InsertEvent :exec
INSERT INTO events (lead_id, type, payload_json, at)
VALUES ($1, $2, $3, now());

-- Leads queries

-- name: InsertLead :one
INSERT INTO leads (company_id, title, url, jd_text, source, dedup_hash, status)
VALUES ($1, $2, $3, $4, $5, $6, 'sourced')
ON CONFLICT (dedup_hash) DO UPDATE SET title = EXCLUDED.title
RETURNING id;

-- name: ListPendingLeads :many
SELECT id, company_id, title, url, jd_text, source, status, dedup_hash
FROM leads
WHERE status = 'sourced'
ORDER BY id;

-- Companies queries

-- name: UpsertCompany :one
INSERT INTO companies (name, domain, size_class, source, email_pattern)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (domain) DO UPDATE
  SET name = EXCLUDED.name,
      size_class = COALESCE(EXCLUDED.size_class, companies.size_class)
RETURNING id;
