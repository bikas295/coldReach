# Sidedoor — System Design

> **Source of truth** for architecture, data model, and state machines.
> Reflects the *actual* implementation as of Day 5 (Days 6–7 still planned).

---

## 1. Overview

Sidedoor is a personal job-outreach pipeline. It discovers job leads from
multiple sources, scores them with an LLM, resolves contact email addresses,
drafts cold emails, and lets the user approve/send via a Telegram bot.

**Core philosophy:**
- Job postings are *company-discovery signals*, not role-match signals
- Every interesting company gets an email, regardless of exact role fit
- Human approval is mandatory — no auto-send path exists
- Additive data model: leads are never deleted, only archived

**Full pipeline:**
```
discover → hard-filter → LLM-score → resolve contacts → draft email
→ Telegram approval → send via Gmail → follow-up sequences → reply detection
```

---

## 2. Architecture

```
┌─────────────────────────────────────────┐
│  cmd/server (long-running)              │
│  • Telegram bot (polling mode)          │
│  • /queue: inline keyboard approval     │
│  • /add <url>: manual lead ingestion    │
│  • /settings, /priorities               │
└──────────────┬──────────────────────────┘
               │
        Postgres (Neon)
               │
┌──────────────▼──────────────────────────┐
│  cmd/pipeline (on-demand / cron)        │
│  discover | score | contacts | draft    │
│  send | top | followup (Day 6)          │
└─────────────────────────────────────────┘
```

- Two binaries, one shared Postgres database (Neon free tier)
- No microservices, no message queue, no Redis
- All config via `.env` → `internal/config.Load()`
- Secrets never appear in code or logs

---

## 3. Data Model

Full DDL in `migrations/001_initial.sql`. Summary:

| Table | Key columns | Notes |
|-------|-------------|-------|
| `profile` | `resume_json`, `narrative`, `priorities_ranked` | Single row; updated via Telegram chat or ingest-resume |
| `companies` | `name`, `domain`, `state`, `email_pattern` | Upserted by domain; state machine PROSPECTING→ACTIVE→ARCHIVED |
| `leads` | `title`, `jd_text`, `status`, `dedup_hash`, `posted_at` | Deduped by SHA-256(`company\|title`); status drives pipeline |
| `scores` | `lead_id`, `fit_score` (0–10), `subscores_json`, `reasons_json` | One row per lead; `reasons_json = {reasons:[], red_flags:[]}` |
| `contacts` | `company_id`, `name`, `role`, `email`, `found_via`, `suppressed` | Up to 3 per company, ranked by role seniority |
| `emails` | `lead_id`, `contact_id`, `kind`, `draft`, `status`, `gmail_msg_id`, `thread_id` | `draft` stores `subject|||body`; status = draft→approved/skipped→sent |
| `sequences` | `lead_id`, `contact_id`, `state`, `next_action_at` | Follow-up state machine (Day 6) |
| `replies` | `email_id`, `classification`, `extracted_json` | Inbound reply tracking (Day 6) |
| `events` | `lead_id`, `type`, `payload_json`, `at` | Append-only audit log |
| `credit_ledger` | `provider`, `used`, `quota` | Tracks Hunter/Apollo API credit usage |
| `settings` | `key`, `value` | Runtime config: `priority_order`, `max_exp_years`, `lead_ttl_days` |

### Lead status lifecycle
```
sourced
  ├─→ filtered          (failed hard filter: wrong role type, too old)
  ├─→ archived          (ArchiveStaleLeads TTL: uncontacted after N days)
  └─→ scored
        └─→ sent        (email dispatched)
```

### Email status lifecycle
```
draft → approved → sent
      → skipped
```

---

## 4. Discovery

### Sources
| Source | Mechanism | Volume |
|--------|-----------|--------|
| Greenhouse | Public job board API per company slug | watchlist-driven |
| Lever | Public job board API per company slug | watchlist-driven |
| Ashby | Public job board API per company slug | watchlist-driven |
| HN Who's Hiring | Algolia `search_by_date` API (NOT `search`) | ~200–400/month |
| RemoteOK | Public JSON feed | ~100–200/month |

**Critical:** HN must use `search_by_date` endpoint. The `search` endpoint returns
relevance-ranked results and surfaces 2020 posts.

### Deduplication
- Hash: `SHA-256(strings.ToLower(company + "|" + title))`
- Stored in `leads.dedup_hash` (UNIQUE constraint)
- Batch check: `WHERE dedup_hash = ANY($1)` — one round-trip for all leads
- ON CONFLICT DO UPDATE (so title typo fixes are picked up)

### Company name cleaning
`cleanCompanyName()` and `deriveCompanyDomain()` in `internal/discovery/remoteok.go`:
- Strips `(YC X25)`, `(YC W24)` parenthetical tags
- Strips `·` separator chars from HN post format
- Applies to both company name stored in DB and domain derived from it

---

## 5. Hard Filter

`internal/scoring/filter.go` — runs in Go before any LLM call (free).

**Criteria (in order):**
1. **Age**: reject if `posted_at` > 45 days ago
2. **Seniority exclusion**: if `max_exp_years ≤ 3`, reject staff/principal/VP/director titles
3. **Include check**: title must contain at least one engineering keyword (or JD must contain backend/golang/distributed keywords for generic titles)
4. **Exclude check**: exclude sales/marketing/HR/PM/legal — `support engineer` only excluded if title doesn't also contain `software engineer`

**Experience is NOT a hard filter.** Over-experienced leads still pass, tagged
`ExperienceFlag = "over_experience"`. They're still valuable as cold-email company targets.

---

## 6. LLM Scoring

`internal/scoring/scorer.go`

- Batch size: 15 leads per LLM call
- Sleep between batches: 22 seconds (calibrated to Groq's 12k TPM limit)
- Subscores: `comp`, `equity`, `learning`, `mission`, `team`, `brand`
- Weights loaded from `settings.priority_order` (set via Telegram `/priorities`)
- Scores stored in `scores` table; lead status → `scored`
- Leads that fail hard filter → status `filtered`

**LLM chain:**
```
Gemini (isHardBlocked? → skip immediately) → Groq llama-3.3-70b-versatile
  → 429 retry with parsed delay → llama-3.1-8b-instant → gemma2-9b-it
```

Gemini is geo-blocked in India (`limit: 0` in 429 body). `isHardBlocked()` in
`internal/llm/gemini.go` detects this and skips all Gemini models immediately.
Groq is the effective primary LLM.

---

## 7. Contact Resolution

`internal/contact/resolver.go` — waterfall for each company needing contacts.

**Order:**
1. **MX verify** (`DomainHasMX`) — DNS check; skips companies with no mail server
2. **Hunter.io** domain-search — returns up to 10 emails with names, roles, seniority
3. **Apollo.io** — free plan returns 403 on search endpoints; effectively disabled
4. **GitHub commit emails** — searches for company's GitHub org, extracts commit author emails matching `@domain`

**Post-resolution:**
- Contacts ranked by `roleScore()`: CTO (100) > VP Engineering (90) > Dir Engineering (80) > EM (70) > Tech Lead (60) > generic engineer (20)
- Top 3 stored per company
- `contacts.found_via` tracks the source

**Known limitations:**
- Hunter.io key tied to work email (expires when work email expires)
- Apollo.io free plan requires upgrade to `Basic` ($49/mo) to enable domain search
- GitHub fallback only finds engineers who use company email in git commits

---

## 8. Email Drafting

`internal/drafter/drafter.go`

**Two-pass LLM process:**
1. **Draft pass**: prompt includes candidate profile, company context, JD excerpt, score reasons
2. **Critique pass**: LLM reviews its own draft and tightens it (targets <110 words)

**Storage format**: `emails.draft` = `subject|||body` (single field, split on `|||`)

**Prompt philosophy:**
- Lead with company angle, not role angle
- Be specific about ONE thing that stands out about the company
- No "I hope this finds you well" openers
- End with a single low-friction ask (15-min chat)
- Under 130 words in draft pass, targeting <110 after critique

**Only drafts leads with:**
- `leads.status = 'scored'`
- `scores.fit_score >= 7.0`
- At least one contact for the company
- No existing email draft

---

## 9. Approval & Send

### Telegram flow
`/queue` → shows oldest draft → inline keyboard:
- ✅ **Send**: dispatches via Gmail SMTP immediately, marks `status='sent'`, shows next draft
- ❌ **Skip**: marks `status='skipped'`, shows next draft

If `GMAIL_ADDRESS`/`GMAIL_APP_PASSWORD` not configured: marks `status='approved'`,
user runs `make send` separately.

### Gmail SMTP
`internal/gmail/smtp.go` — plain SMTP over StartTLS (port 587).
- No OAuth2, no extra dependencies
- App Password required (16 chars from `myaccount.google.com/apppasswords`)
- Sending limit: 500/day (Gmail free tier)

### Daily cap
`DAILY_CAP` env var (default 10) enforced in `pipeline send` via `ListApprovedEmails(ctx, cfg.DailyCap)`.

---

## 10. Days 6–7 (Planned)

### Day 6: Follow-up state machine

**`pipeline followup` command:**
- Check `sequences` table for rows where `next_action_at <= NOW()`
- Draft follow-up bump referencing original email thread
- Send via Gmail with same `thread_id` (for Gmail threading)
- Bump cadence: +3 days, +7 days, +14 days

**Reply detection:**
- Poll Gmail IMAP for replies matching known thread IDs
- Classify: `interested` / `not_now` / `wrong_person` / `bounce` / `auto_reply`
- On `interested`: push Telegram notification immediately
- Store in `replies` table; update sequence state

**GitHub Actions deployment:**
- Nightly cron: `discover → score → contacts → draft`
- Approval still via Telegram (no changes to human-in-the-loop)
- Secrets in GitHub Actions secrets

### Day 7: Web dashboard

- `templ` + HTMX, served by `cmd/server`
- Read-only metrics: pipeline funnel, top leads, reply rates
- Approval queue (mirror of `/queue` Telegram flow)
- No auth needed (localhost only)

---

## 11. Key Constants & Thresholds

| Constant | Value | Location | Reason |
|----------|-------|----------|--------|
| `batchSize` | 15 | `scoring/scorer.go` | Groq context window headroom |
| `batchSleepSeconds` | 22 | `scoring/scorer.go` | Groq 12k TPM limit (15 leads × ~300 tokens × 60s = 22s minimum) |
| `batchSleepSeconds` | 22 | `scoring/scorer.go` | Do NOT lower; causes 429 cascade |
| Min fit score for drafting | 7.0 | `store/queries.go:ListLeadsForDrafting` | Threshold for "worth cold-emailing" |
| Lead age cutoff | 45 days | `scoring/filter.go` | Beyond this, posting is likely filled |
| Lead TTL (archive) | 30 days default | `settings.lead_ttl_days` | Configurable via DB |
| Contact limit per company | 3 | `contact/resolver.go` | Keep outreach targeted |
| Daily send cap | 10 default | `config + settings` | Configurable via `/settings cap N` |
