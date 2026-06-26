-- +goose Up
CREATE TABLE profile (
  id SERIAL PRIMARY KEY,
  resume_json JSONB,
  narrative TEXT,
  priorities_ranked JSONB,
  voice_examples JSONB,
  updated_at TIMESTAMPTZ DEFAULT now()
);

CREATE TABLE companies (
  id SERIAL PRIMARY KEY,
  name TEXT NOT NULL,
  domain TEXT NOT NULL UNIQUE,
  size_class TEXT,
  state TEXT NOT NULL DEFAULT 'PROSPECTING',
  source TEXT,
  email_pattern TEXT,
  cooldown_until TIMESTAMPTZ
);

CREATE TABLE leads (
  id SERIAL PRIMARY KEY,
  company_id INT REFERENCES companies(id),
  title TEXT NOT NULL,
  url TEXT,
  jd_text TEXT,
  source TEXT,
  posted_at TIMESTAMPTZ,
  status TEXT NOT NULL DEFAULT 'sourced',
  dedup_hash TEXT NOT NULL UNIQUE
);

CREATE TABLE scores (
  lead_id INT PRIMARY KEY REFERENCES leads(id),
  fit_score NUMERIC(4,2),
  subscores_json JSONB,
  reasons_json JSONB,
  scored_at TIMESTAMPTZ DEFAULT now()
);

CREATE TABLE contacts (
  id SERIAL PRIMARY KEY,
  company_id INT REFERENCES companies(id),
  name TEXT,
  role TEXT,
  email TEXT NOT NULL,
  verify_status TEXT,
  found_via TEXT,
  suppressed BOOLEAN NOT NULL DEFAULT false,
  UNIQUE(email)
);

CREATE TABLE emails (
  id SERIAL PRIMARY KEY,
  lead_id INT REFERENCES leads(id),
  contact_id INT REFERENCES contacts(id),
  kind TEXT NOT NULL,
  draft TEXT,
  final TEXT,
  status TEXT NOT NULL DEFAULT 'draft',
  gmail_msg_id TEXT,
  thread_id TEXT,
  sent_at TIMESTAMPTZ
);

CREATE TABLE sequences (
  id SERIAL PRIMARY KEY,
  lead_id INT REFERENCES leads(id),
  contact_id INT REFERENCES contacts(id),
  state TEXT NOT NULL DEFAULT 'PENDING',
  next_action_at TIMESTAMPTZ
);

CREATE TABLE replies (
  id SERIAL PRIMARY KEY,
  email_id INT REFERENCES emails(id),
  classification TEXT,
  extracted_json JSONB,
  action_taken TEXT,
  received_at TIMESTAMPTZ DEFAULT now()
);

CREATE TABLE events (
  id SERIAL PRIMARY KEY,
  lead_id INT REFERENCES leads(id),
  type TEXT NOT NULL,
  payload_json JSONB,
  at TIMESTAMPTZ DEFAULT now()
);

CREATE TABLE credit_ledger (
  provider TEXT PRIMARY KEY,
  used INT NOT NULL DEFAULT 0,
  quota INT NOT NULL DEFAULT 0,
  resets_at TIMESTAMPTZ
);

CREATE TABLE settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS settings, credit_ledger, events, replies, sequences, emails, contacts, scores, leads, companies, profile;
