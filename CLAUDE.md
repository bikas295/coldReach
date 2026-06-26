# Sidedoor — CLAUDE.md (agent handoff)

> **Read this entire file before touching any code.**
> It reflects the actual state of the project, not the original plan.
> `docs/DESIGN.md` has architecture and data-model details.

---

## What this project is

Sidedoor is Bikash's personal job-outreach pipeline. It discovers job leads,
scores them with an LLM, resolves contact emails, drafts cold emails, and
lets Bikash approve/send via a Telegram bot. Everything runs locally (Mac)
against a Neon Postgres database. No infra beyond Neon + Telegram + Gmail.

**Core philosophy:**
- Job postings are company-discovery signals, not role-match signals
- Email every interesting company regardless of exact role fit
- Human approval is mandatory before any email is sent — never auto-send
- Additive system: never delete leads; archive stale ones after a TTL

---

## Actual stack (what's really running)

| Layer | Reality |
|-------|---------|
| Language | Go 1.25 |
| DB | Postgres on Neon (pgx/v5 + pgxpool, hand-written queries — no sqlc/GORM) |
| Migrations | goose (`$(go env GOPATH)/bin/goose`) |
| Telegram | go-telegram-bot-api/v5, polling mode |
| LLM primary | **Groq** (`llama-3.3-70b-versatile` → `llama-3.1-8b-instant` → `gemma2-9b-it`) |
| LLM secondary | Gemini (`gemini-2.0-flash` → `gemini-2.0-flash-lite` → `gemini-1.5-flash-8b`) — **geo-blocked in India; `limit:0` detected and skipped immediately** |
| Email send | Gmail SMTP + App Password (stdlib `net/smtp`, no OAuth) |
| Contact resolution | Hunter.io → Apollo.io (free tier = useless for search) → GitHub commit emails → MX verify |
| Discovery sources | Greenhouse, Lever, Ashby (watchlist), HN Who's Hiring (Algolia `search_by_date`), RemoteOK |

---

## Project layout

```
cmd/
  pipeline/main.go     — batch CLI: discover, score, contacts, draft, send, top
  server/main.go       — Telegram bot (long-running)
internal/
  config/config.go     — all env vars loaded once
  store/
    db.go              — pgxpool.New wrapper
    queries.go         — ALL DB queries (hand-written, no sqlc)
  discovery/
    runner.go          — orchestrates sources, batch dedup, per-source 90s timeout
    greenhouse.go      — Greenhouse public API
    lever.go           — Lever public API
    ashby.go           — Ashby public API
    hn.go              — HN Who's Hiring via Algolia search_by_date
    remoteok.go        — RemoteOK API; also has deriveCompanyDomain + cleanCompanyName
  scoring/
    scorer.go          — RunScoring: hard filter → LLM batch (15/call) → store
    filter.go          — HardFilter, HardFilterWithExp, parseMinExp
    weights.go         — LoadPriorityOrder, WeightsFromRanking, SavePriorityOrder
  llm/
    gemini.go          — GenerateJSON, Generate (unified entry point), isHardBlocked
    groq.go            — CallGroq with model fallback chain + 429 retry
    pdf.go             — ExtractPDFText (ledongthuc/pdf)
  contact/
    resolver.go        — RunContactResolution waterfall orchestrator
    hunter.go          — Hunter.io domain-search API
    apollo.go          — Apollo.io (silently skips 403s — free plan unusable)
    github.go          — GitHub commit email extraction (free fallback)
    pattern.go         — GuessEmails, DomainHasMX, roleScore, isTechRole
  drafter/
    drafter.go         — RunDrafter: draft pass + critique pass, stores in emails table
  gmail/
    smtp.go            — SendEmail via Gmail SMTP + App Password
data/
  watchlist.yaml       — ~80 companies for Greenhouse/Lever/Ashby polling
migrations/
  001_initial.sql      — full schema
```

---

## Environment variables (.env)

```bash
DATABASE_URL=postgresql://...neon.tech/neondb?sslmode=require&channel_binding=require
TELEGRAM_BOT_TOKEN=...
TELEGRAM_CHAT_ID=1274563668          # Bikash's personal chat ID
GEMINI_API_KEY=...                   # geo-blocked; Groq is the real primary
GROQ_API_KEY=...                     # primary LLM
HUNTER_API_KEY=...                   # contact resolution (expires with work email)
APOLLO_API_KEY=...                   # set but useless — free plan blocks domain search
GITHUB_TOKEN=                        # optional; raises GH rate limit 60→5000/hr
GMAIL_ADDRESS=                       # e.g. bikashboro@gmail.com
GMAIL_APP_PASSWORD=                  # 16-char from myaccount.google.com/apppasswords
DAILY_CAP=10
```

---

## Make targets (complete list)

```bash
make discover          # run all discovery sources, store new leads
make score             # hard-filter + LLM-score all sourced leads
make top N=30          # print top 30 scored leads by fit_score
make contacts N=30     # resolve contacts for top 30 companies
make draft N=20        # LLM-draft cold emails for top 20 leads with contacts
make send              # send all approved emails (up to DAILY_CAP)
make migrate           # goose up
make migrate-down      # goose down one step
make build             # build both binaries to bin/
make run-server        # start Telegram bot
make test              # go test ./...
```

---

## Telegram bot commands

| Command | What it does |
|---------|-------------|
| `/start` | Show loaded profile summary |
| `/priorities` | Guided priority ranking (1–6) |
| `/queue` | Show next pending draft with ✅ Send / ❌ Skip buttons |
| `/settings` | Show current settings |
| `/settings cap <N>` | Set daily send cap |
| `/settings priorities 3,1,2,6,4,5` | Reorder priorities |
| `/add <url>` | Manually add a job URL (LLM extracts details) |

---

## Lead lifecycle (status column)

```
sourced → [hard filter fails] → filtered
sourced → [age > 45 days, no contact] → archived (via ArchiveStaleLeads TTL)
sourced → scored → [email drafted] → draft in emails table
emails: draft → [Telegram ✅] → sent  (or approved → pipeline send)
emails: draft → [Telegram ❌] → skipped
leads:  scored → [email sent] → sent
```

---

## Days 1–5: what was built

### Day 1–2: Discovery + DB
- Full schema (see `migrations/001_initial.sql`)
- Greenhouse, Lever, Ashby watchlist adapters
- HN Who's Hiring via Algolia (`search_by_date` — critical: `search` returns stale 2020 posts)
- RemoteOK adapter
- Batch dedup: one `WHERE dedup_hash = ANY($1)` round-trip (not N queries)
- Per-source 90s timeout to prevent hangs
- `pipeline discover` stored ~1500+ leads on first run

### Day 3: Scoring
- Hard filter in Go: include/exclude keyword lists, seniority exclusion, age cutoff (45 days)
- `HardFilterWithExp`: experience is a soft signal only — over-experienced leads still pass (they're cold-email company targets), tagged `"over_experience"`
- LLM batch scoring: 15 leads/call, 22s sleep between batches (Groq TPM limit)
- Subscores: comp, equity, learning, mission, team, brand
- Gemini geo-block (`limit:0`) detected in <1s → immediate Groq fallback (was wasting 4+ min before fix)
- Groq model fallback: `llama-3.3-70b-versatile` → retry with parsed delay → `llama-3.1-8b-instant` → `gemma2-9b-it`
- Lead TTL archival: `ArchiveStaleLeads` removes stale uncontacted leads (configurable TTL, default 30 days)
- Priority weights: stored in `settings` table, loaded at score time

### Day 4: Contact Resolution
- MX verify as first free check (filters phantom YC startup domains like `mindfortai(ycx25).com`)
- Hunter.io domain-search: 119 contacts stored across 14 companies in first run
- Apollo.io: free plan returns 403 on all search endpoints — silently skipped
- GitHub commit email extraction: matches company org → fetches recent commits → filters for `@domain` emails (found ClickHouse, Amplitude contacts)
- Company name cleaning: strips `(YC X25)` / `(YC W24)` tags, `·` separators
- Contact ranking by role (CTO > VP Engineering > Director > Engineer)
- Store up to 3 best contacts per company

### Day 5: Draft + Approve + Send
- `drafter.RunDrafter`: two-pass LLM drafting (draft → critique) stored in `emails` table as `subject|||body`
- Cold email philosophy in prompt: company-discovery angle, not role-match angle
- Telegram `/queue`: shows drafts with inline ✅/❌ keyboard
- On ✅: sends immediately via Gmail SMTP if credentials set, else marks `approved`
- On ❌: marks `skipped`, auto-advances to next draft
- `pipeline send`: sends all `approved` emails up to `DAILY_CAP`
- Gmail SMTP with App Password (stdlib only, no OAuth2)

---

## Days 6–7: what remains

### Day 6: Follow-up state machine + reply detection

**Follow-up sequences:**
- After send: schedule bump1 at +3 days, bump2 at +7 days, bump3 at +14 days
- `sequences` table: `state` = PENDING → SENT → (REPLIED | FOLLOWUP_1 → FOLLOWUP_2 → CLOSED)
- `pipeline followup` command: checks `sequences` table, sends due bumps
- Each bump references the original `thread_id` (for Gmail threading)

**Reply detection:**
- Poll Gmail INBOX via SMTP IMAP or Gmail API for replies matching known thread IDs
- Classify reply: `interested`, `not_now`, `wrong_person`, `bounce`, `auto_reply`
- On `interested`: notify Telegram immediately
- On `not_now` / `wrong_person`: mark sequence CLOSED
- Store in `replies` table

**GitHub Actions deployment:**
- Nightly cron: `discover` → `score` → `contacts` → `draft`
- User still approves manually in Telegram
- Secrets stored in GitHub Actions secrets

### Day 7: Web dashboard (templ + HTMX)

- Read-only metrics dashboard at `http://localhost:8080`
- Pages: pipeline overview, top leads, draft queue, sent emails, reply tracker
- Use `templ` for templates, HTMX for dynamic updates (no separate frontend)
- No auth needed (runs locally, Telegram is the interface for actions)

---

## Known issues and observations

### LLM
- **Gemini is geo-blocked in India** (`limit:0` in 429 body). `isHardBlocked()` detects this in `gemini.go` and skips immediately. Groq is the effective primary.
- **Groq TPM limit**: 12,000 tokens/minute on free tier. `batchSleepSeconds = 22` prevents most 429s. Retry with parsed delay + model fallback handles the rest.
- Groq's `llama-3.1-8b-instant` has higher TPM limits than `llama-3.3-70b-versatile` — good fallback for scoring.

### Contact resolution
- **Hunter.io** tied to work email that will expire. Alternative: sign up with custom domain email (`$3/yr domain + free forwarding`).
- **Apollo.io free plan** is useless for domain search (`mixed_people/search` and `people/search` both return 403). Only good for enriching people you already know.
- **GitHub commit emails** are a solid free fallback for engineering-heavy companies — many engineers use company emails in their git config.
- Many YC companies listed in HN posts don't have real domains yet (no MX records) — MX check correctly filters them.

### Discovery
- HN Algolia: must use `search_by_date` endpoint, not `search`. The `search` endpoint returns relevance-ranked results and surfaces 2020 posts.
- The `(YC X25)` pattern in company names was corrupting derived domains — fixed in `cleanCompanyName()` and `deriveCompanyDomain()`.
- First discovery run stored ~1500 leads; subsequent runs are additive (dedup hash prevents duplication).

### Gmail
- Gmail SMTP + App Password is the simpler path vs OAuth2. Requires 2FA enabled on Google account.
- App Password is 16 chars from `myaccount.google.com/apppasswords`.
- Sending limit: 500 emails/day (Gmail free tier). Way above what this pipeline needs.

### Draft quality
- The critique pass noticeably tightens drafts. The cold-email-company philosophy in the prompt produces more interesting emails than role-focused ones.
- Hunter returns many non-engineering contacts (sales, HR). The contact ranking by `roleScore()` ensures engineering managers/CTOs are stored first, but Hunter's free tier often only returns what it has — which skews non-technical for large companies.

---

## How to resume this project

```bash
cd /Users/bikas/Desktop/coldReach
cp .env.example .env   # fill in your keys (see .env section above)
make migrate           # run goose migrations against Neon DB
make discover          # pull fresh leads (~5 min first time)
make score             # score all unscored leads (~10-15 min with Groq)
make contacts          # resolve contacts for top companies
make draft N=10        # draft cold emails for top 10
make run-server        # start Telegram bot, then /queue to review
```

---

## Files NOT to modify without understanding

- `internal/store/queries.go` — all DB queries live here; changing column names or types without a matching migration will break things silently
- `internal/scoring/scorer.go` — `batchSleepSeconds = 22` is calibrated to Groq's TPM limit; lowering it causes 429 cascades
- `internal/llm/gemini.go` — `isHardBlocked()` must check for `limit: 0` in the error string to distinguish geo-block from transient 429
- `migrations/001_initial.sql` — add new migrations as `002_*.sql`, never edit 001
