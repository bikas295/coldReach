package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Queries wraps a pgxpool and exposes typed query methods.
type Queries struct {
	pool *pgxpool.Pool
}

// New returns a Queries bound to pool. pool may be nil (queries will return errors).
func New(pool *pgxpool.Pool) *Queries {
	return &Queries{pool: pool}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// NullText holds an optional TEXT value.
type NullText struct {
	String string
	Valid  bool
}

// TextFromString returns a valid NullText.
func TextFromString(s string) NullText {
	return NullText{String: s, Valid: true}
}

// Profile represents a row in the profile table.
type Profile struct {
	ID               int
	ResumeJSON       json.RawMessage
	Narrative        NullText
	PrioritiesRanked json.RawMessage
	VoiceExamples    json.RawMessage
	UpdatedAt        time.Time
}

func (q *Queries) checkPool() error {
	if q.pool == nil {
		return fmt.Errorf("store: no database connection")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Profile
// ---------------------------------------------------------------------------

// GetProfile fetches the single profile row (id=1 convention).
func (q *Queries) GetProfile(ctx context.Context) (*Profile, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	row := q.pool.QueryRow(ctx, `
		SELECT id, resume_json, narrative, priorities_ranked, voice_examples, updated_at
		FROM profile ORDER BY id LIMIT 1`)

	var p Profile
	var narrativeStr *string
	var resumeRaw, prioritiesRaw, voiceRaw []byte
	err := row.Scan(&p.ID, &resumeRaw, &narrativeStr, &prioritiesRaw, &voiceRaw, &p.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, fmt.Errorf("store: no profile found")
	}
	if err != nil {
		return nil, fmt.Errorf("store: GetProfile: %w", err)
	}
	p.ResumeJSON = json.RawMessage(resumeRaw)
	p.PrioritiesRanked = json.RawMessage(prioritiesRaw)
	p.VoiceExamples = json.RawMessage(voiceRaw)
	if narrativeStr != nil {
		p.Narrative = TextFromString(*narrativeStr)
	}
	return &p, nil
}

// UpsertProfileResume inserts or updates the resume_json in the profile table.
func (q *Queries) UpsertProfileResume(ctx context.Context, resumeJSON json.RawMessage) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO profile (resume_json, updated_at)
		VALUES ($1, now())
		ON CONFLICT (id) DO UPDATE SET resume_json = EXCLUDED.resume_json, updated_at = now()`,
		[]byte(resumeJSON),
	)
	if err != nil {
		// No conflict key on profile; use INSERT with id=1 pattern
		_, err = q.pool.Exec(ctx, `
			INSERT INTO profile (id, resume_json, updated_at)
			VALUES (1, $1, now())
			ON CONFLICT (id) DO UPDATE SET resume_json = EXCLUDED.resume_json, updated_at = now()`,
			[]byte(resumeJSON),
		)
	}
	return err
}

// UpsertProfileNarrativeParams holds params for UpsertProfileNarrative.
type UpsertProfileNarrativeParams struct {
	Narrative        NullText
	PrioritiesRanked json.RawMessage
}

// UpsertProfileNarrative updates narrative and priorities_ranked.
func (q *Queries) UpsertProfileNarrative(ctx context.Context, params UpsertProfileNarrativeParams) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	var narrative *string
	if params.Narrative.Valid {
		narrative = &params.Narrative.String
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO profile (id, narrative, priorities_ranked, updated_at)
		VALUES (1, $1, $2, now())
		ON CONFLICT (id) DO UPDATE
		  SET narrative = EXCLUDED.narrative,
		      priorities_ranked = EXCLUDED.priorities_ranked,
		      updated_at = now()`,
		narrative, []byte(params.PrioritiesRanked),
	)
	return err
}

// UpsertProfilePriorities stores priorities_ranked as a JSON array of strings.
func (q *Queries) UpsertProfilePriorities(ctx context.Context, prioritiesJSON json.RawMessage) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO profile (id, priorities_ranked, updated_at)
		VALUES (1, $1, now())
		ON CONFLICT (id) DO UPDATE
		  SET priorities_ranked = EXCLUDED.priorities_ranked,
		      updated_at = now()`,
		[]byte(prioritiesJSON),
	)
	return err
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

// GetSetting retrieves a settings value by key.
func (q *Queries) GetSetting(ctx context.Context, key string) (string, error) {
	if err := q.checkPool(); err != nil {
		return "", err
	}
	var value string
	err := q.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&value)
	if err == pgx.ErrNoRows {
		return "", fmt.Errorf("store: setting %q not found", key)
	}
	return value, err
}

// SetSetting upserts a key/value pair in settings.
func (q *Queries) SetSetting(ctx context.Context, key, value string) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		key, value,
	)
	return err
}

// ---------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------

// InsertEventParams holds fields for an event row.
type InsertEventParams struct {
	LeadID      *int
	Type        string
	PayloadJSON json.RawMessage
}

// InsertEvent appends an audit event.
func (q *Queries) InsertEvent(ctx context.Context, p InsertEventParams) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO events (lead_id, type, payload_json, at)
		VALUES ($1, $2, $3, now())`,
		p.LeadID, p.Type, []byte(p.PayloadJSON),
	)
	return err
}

// ---------------------------------------------------------------------------
// Leads
// ---------------------------------------------------------------------------

// Lead represents a minimal lead row.
type Lead struct {
	ID        int
	CompanyID *int
	Title     string
	URL       *string
	JDText    *string
	Source    *string
	Status    string
	DedupHash string
}

// InsertLeadParams holds fields for inserting a lead.
type InsertLeadParams struct {
	CompanyID *int
	Title     string
	URL       *string
	JDText    *string
	Source    *string
	DedupHash string
}

// InsertLead inserts a new lead; returns the new row ID.
func (q *Queries) InsertLead(ctx context.Context, p InsertLeadParams) (int, error) {
	if err := q.checkPool(); err != nil {
		return 0, err
	}
	var id int
	err := q.pool.QueryRow(ctx, `
		INSERT INTO leads (company_id, title, url, jd_text, source, dedup_hash, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'sourced')
		ON CONFLICT (dedup_hash) DO UPDATE SET title = EXCLUDED.title
		RETURNING id`,
		p.CompanyID, p.Title, p.URL, p.JDText, p.Source, p.DedupHash,
	).Scan(&id)
	return id, err
}

// ListPendingLeads returns leads in status 'sourced'.
func (q *Queries) ListPendingLeads(ctx context.Context) ([]Lead, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT id, company_id, title, url, jd_text, source, status, dedup_hash
		FROM leads WHERE status = 'sourced' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: ListPendingLeads: %w", err)
	}
	defer rows.Close()

	var leads []Lead
	for rows.Next() {
		var l Lead
		if err := rows.Scan(&l.ID, &l.CompanyID, &l.Title, &l.URL, &l.JDText, &l.Source, &l.Status, &l.DedupHash); err != nil {
			return nil, err
		}
		leads = append(leads, l)
	}
	return leads, rows.Err()
}

// ---------------------------------------------------------------------------
// Companies
// ---------------------------------------------------------------------------

// UpsertCompanyParams holds fields for upserting a company.
type UpsertCompanyParams struct {
	Name         string
	Domain       string
	SizeClass    *string
	Source       *string
	EmailPattern *string
}

// DedupHashExists checks whether a lead with the given dedup_hash already exists.
func (q *Queries) DedupHashExists(ctx context.Context, hash string) (bool, error) {
	if err := q.checkPool(); err != nil {
		return false, err
	}
	var exists bool
	err := q.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM leads WHERE dedup_hash = $1)`, hash,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("store: DedupHashExists: %w", err)
	}
	return exists, nil
}

// GetExistingDedupHashes returns a set of hashes from the provided list that
// already exist in the leads table. One round-trip instead of N.
func (q *Queries) GetExistingDedupHashes(ctx context.Context, hashes []string) (map[string]bool, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx,
		`SELECT dedup_hash FROM leads WHERE dedup_hash = ANY($1)`, hashes,
	)
	if err != nil {
		return nil, fmt.Errorf("store: GetExistingDedupHashes: %w", err)
	}
	defer rows.Close()

	existing := make(map[string]bool, len(hashes))
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		existing[h] = true
	}
	return existing, rows.Err()
}

// ---------------------------------------------------------------------------
// Scoring
// ---------------------------------------------------------------------------

// ScoredLead is a lead enriched with company name for scoring.
type ScoredLead struct {
	ID        int
	CompanyID *int
	Company   string // from companies join
	Title     string
	JDText    string // empty string if null
	Source    string // empty string if null
	PostedAt  *time.Time
}

// ListUnscoredLeads returns up to `limit` leads with status='sourced'.
// Joins with companies to get company name and domain.
func (q *Queries) ListUnscoredLeads(ctx context.Context, limit int) ([]ScoredLead, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT l.id, l.company_id, COALESCE(c.name, ''), l.title,
		       COALESCE(l.jd_text, ''), COALESCE(l.source, ''), l.posted_at
		FROM leads l
		LEFT JOIN companies c ON c.id = l.company_id
		WHERE l.status = 'sourced'
		ORDER BY l.id
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: ListUnscoredLeads: %w", err)
	}
	defer rows.Close()

	var leads []ScoredLead
	for rows.Next() {
		var l ScoredLead
		if err := rows.Scan(&l.ID, &l.CompanyID, &l.Company, &l.Title, &l.JDText, &l.Source, &l.PostedAt); err != nil {
			return nil, err
		}
		leads = append(leads, l)
	}
	return leads, rows.Err()
}

// UpsertScoreParams holds fields for inserting or updating a score row.
type UpsertScoreParams struct {
	LeadID        int
	FitScore      float64
	SubScoresJSON json.RawMessage
	ReasonsJSON   json.RawMessage
}

// UpsertScore inserts or updates a score row.
func (q *Queries) UpsertScore(ctx context.Context, p UpsertScoreParams) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO scores (lead_id, fit_score, subscores_json, reasons_json, scored_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (lead_id) DO UPDATE
		  SET fit_score = EXCLUDED.fit_score,
		      subscores_json = EXCLUDED.subscores_json,
		      reasons_json = EXCLUDED.reasons_json,
		      scored_at = now()`,
		p.LeadID, p.FitScore, []byte(p.SubScoresJSON), []byte(p.ReasonsJSON),
	)
	if err != nil {
		return fmt.Errorf("store: UpsertScore: %w", err)
	}
	return nil
}

// UpdateLeadStatus sets the status field on a lead row.
func (q *Queries) UpdateLeadStatus(ctx context.Context, leadID int, status string) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `UPDATE leads SET status = $1 WHERE id = $2`, status, leadID)
	if err != nil {
		return fmt.Errorf("store: UpdateLeadStatus: %w", err)
	}
	return nil
}

// ArchiveStaleLeads sets status='archived' for uncontacted leads (sourced/scored)
// older than ttlDays. Leads with any sent email are never touched.
func (q *Queries) ArchiveStaleLeads(ctx context.Context, ttlDays int) (int64, error) {
	if err := q.checkPool(); err != nil {
		return 0, err
	}
	result, err := q.pool.Exec(ctx, `
		UPDATE leads SET status = 'archived'
		WHERE status IN ('sourced', 'scored')
		  AND id NOT IN (SELECT DISTINCT lead_id FROM emails WHERE lead_id IS NOT NULL)
		  AND (NOW() - (SELECT MIN(at) FROM events WHERE events.lead_id = leads.id)) > make_interval(days => $1)`,
		ttlDays,
	)
	if err != nil {
		return 0, fmt.Errorf("store: ArchiveStaleLeads: %w", err)
	}
	return result.RowsAffected(), nil
}

// TopLead is a scored lead with its score data for display.
type TopLead struct {
	LeadID   int
	Company  string
	Title    string
	URL      string
	FitScore float64
	Reasons  json.RawMessage
	RedFlags json.RawMessage
	ScoredAt time.Time
}

// ListTopScoredLeads returns leads with fit_score >= minScore ordered by score desc.
func (q *Queries) ListTopScoredLeads(ctx context.Context, minScore float64, limit int) ([]TopLead, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT l.id, COALESCE(c.name,''), l.title, COALESCE(l.url,''),
		       s.fit_score, s.reasons_json, s.subscores_json, s.scored_at
		FROM scores s
		JOIN leads l ON l.id = s.lead_id
		LEFT JOIN companies c ON c.id = l.company_id
		WHERE s.fit_score >= $1
		ORDER BY s.fit_score DESC
		LIMIT $2`, minScore, limit)
	if err != nil {
		return nil, fmt.Errorf("store: ListTopScoredLeads: %w", err)
	}
	defer rows.Close()

	var leads []TopLead
	for rows.Next() {
		var l TopLead
		var reasonsRaw, subScoresRaw []byte
		if err := rows.Scan(&l.LeadID, &l.Company, &l.Title, &l.URL, &l.FitScore, &reasonsRaw, &subScoresRaw, &l.ScoredAt); err != nil {
			return nil, err
		}
		l.Reasons = json.RawMessage(reasonsRaw)
		l.RedFlags = json.RawMessage(subScoresRaw)
		leads = append(leads, l)
	}
	return leads, rows.Err()
}

// ---------------------------------------------------------------------------
// Companies
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Contacts
// ---------------------------------------------------------------------------

// Contact represents a row in the contacts table.
type Contact struct {
	ID           int
	CompanyID    *int
	Name         string
	Role         string
	Email        string
	VerifyStatus string
	FoundVia     string
	Suppressed   bool
}

// InsertContactParams holds fields for inserting a contact.
type InsertContactParams struct {
	CompanyID    *int
	Name         string
	Role         string
	Email        string
	VerifyStatus string
	FoundVia     string
}

// InsertContact inserts a contact row; ignores duplicates (ON CONFLICT DO NOTHING).
// Returns the new row ID, or 0 on a duplicate-key skip.
func (q *Queries) InsertContact(ctx context.Context, p InsertContactParams) (int, error) {
	if err := q.checkPool(); err != nil {
		return 0, err
	}
	var id int
	err := q.pool.QueryRow(ctx, `
		INSERT INTO contacts (company_id, name, role, email, verify_status, found_via)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (email) DO UPDATE
		  SET verify_status = COALESCE(EXCLUDED.verify_status, contacts.verify_status)
		RETURNING id`,
		p.CompanyID, p.Name, p.Role, p.Email, p.VerifyStatus, p.FoundVia,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("store: InsertContact: %w", err)
	}
	return id, nil
}

// GetContactsByCompanyID returns all non-suppressed contacts for a company.
func (q *Queries) GetContactsByCompanyID(ctx context.Context, companyID int) ([]Contact, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT id, company_id, COALESCE(name,''), COALESCE(role,''), email,
		       COALESCE(verify_status,''), COALESCE(found_via,''), suppressed
		FROM contacts
		WHERE company_id = $1 AND suppressed = false
		ORDER BY id`, companyID)
	if err != nil {
		return nil, fmt.Errorf("store: GetContactsByCompanyID: %w", err)
	}
	defer rows.Close()

	var contacts []Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.ID, &c.CompanyID, &c.Name, &c.Role, &c.Email,
			&c.VerifyStatus, &c.FoundVia, &c.Suppressed); err != nil {
			return nil, err
		}
		contacts = append(contacts, c)
	}
	return contacts, rows.Err()
}

// CompanyForContact holds the fields needed by the contact resolver.
type CompanyForContact struct {
	CompanyID   int
	CompanyName string
	Domain      string
	TopScore    float64
}

// ListCompaniesNeedingContacts returns up to `limit` companies that have
// scored leads but no contacts yet. Ordered by best fit_score descending.
func (q *Queries) ListCompaniesNeedingContacts(ctx context.Context, limit int) ([]CompanyForContact, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT c.id, COALESCE(c.name,''), c.domain, MAX(s.fit_score) AS top_score
		FROM companies c
		JOIN leads l ON l.company_id = c.id
		JOIN scores s ON s.lead_id = l.id
		WHERE l.status = 'scored'
		  AND c.id NOT IN (
		      SELECT DISTINCT company_id FROM contacts
		      WHERE company_id IS NOT NULL AND suppressed = false
		  )
		GROUP BY c.id, c.name, c.domain
		ORDER BY top_score DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: ListCompaniesNeedingContacts: %w", err)
	}
	defer rows.Close()

	var companies []CompanyForContact
	for rows.Next() {
		var co CompanyForContact
		if err := rows.Scan(&co.CompanyID, &co.CompanyName, &co.Domain, &co.TopScore); err != nil {
			return nil, err
		}
		companies = append(companies, co)
	}
	return companies, rows.Err()
}

// UpdateContactVerifyStatus sets the verify_status on a contact.
func (q *Queries) UpdateContactVerifyStatus(ctx context.Context, contactID int, status string) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx,
		`UPDATE contacts SET verify_status = $1 WHERE id = $2`, status, contactID)
	return err
}

// IncrementCreditUsed increments the `used` counter in credit_ledger for a provider.
// Upserts the row if it doesn't exist yet.
func (q *Queries) IncrementCreditUsed(ctx context.Context, provider string, n int) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		INSERT INTO credit_ledger (provider, used, quota)
		VALUES ($1, $2, 0)
		ON CONFLICT (provider) DO UPDATE
		  SET used = credit_ledger.used + $2`,
		provider, n,
	)
	return err
}

// ---------------------------------------------------------------------------
// Companies (continued)
// ---------------------------------------------------------------------------

// UpsertCompany inserts or updates a company by domain; returns the row ID.
func (q *Queries) UpsertCompany(ctx context.Context, p UpsertCompanyParams) (int, error) {
	if err := q.checkPool(); err != nil {
		return 0, err
	}
	var id int
	err := q.pool.QueryRow(ctx, `
		INSERT INTO companies (name, domain, size_class, source, email_pattern)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (domain) DO UPDATE
		  SET name = EXCLUDED.name,
		      size_class = COALESCE(EXCLUDED.size_class, companies.size_class)
		RETURNING id`,
		p.Name, p.Domain, p.SizeClass, p.Source, p.EmailPattern,
	).Scan(&id)
	return id, err
}

// ---------------------------------------------------------------------------
// Emails / Drafts
// ---------------------------------------------------------------------------

// LeadForDrafting holds everything the drafter needs for one lead.
type LeadForDrafting struct {
	LeadID       int
	Title        string
	JDText       string
	Company      string
	Domain       string
	FitScore     float64
	ReasonsJSON  json.RawMessage
	ContactID    int
	ContactName  string
	ContactRole  string
	ContactEmail string
}

// ListLeadsForDrafting returns up to `limit` scored leads (score ≥ 7.0) that
// have a contact but no draft email yet. One lead per company, highest score first.
func (q *Queries) ListLeadsForDrafting(ctx context.Context, limit int) ([]LeadForDrafting, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT DISTINCT ON (l.company_id)
		    l.id, l.title, COALESCE(l.jd_text,''), COALESCE(c.name,''), c.domain,
		    s.fit_score, s.reasons_json,
		    ct.id, COALESCE(ct.name,''), COALESCE(ct.role,''), ct.email
		FROM leads l
		JOIN scores s ON s.lead_id = l.id
		JOIN companies c ON c.id = l.company_id
		JOIN contacts ct ON ct.company_id = c.id AND ct.suppressed = false
		WHERE l.status = 'scored'
		  AND s.fit_score >= 7.0
		  AND l.id NOT IN (SELECT lead_id FROM emails WHERE lead_id IS NOT NULL)
		ORDER BY l.company_id, s.fit_score DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: ListLeadsForDrafting: %w", err)
	}
	defer rows.Close()

	var leads []LeadForDrafting
	for rows.Next() {
		var l LeadForDrafting
		var reasonsRaw []byte
		if err := rows.Scan(
			&l.LeadID, &l.Title, &l.JDText, &l.Company, &l.Domain,
			&l.FitScore, &reasonsRaw,
			&l.ContactID, &l.ContactName, &l.ContactRole, &l.ContactEmail,
		); err != nil {
			return nil, err
		}
		l.ReasonsJSON = json.RawMessage(reasonsRaw)
		leads = append(leads, l)
	}
	return leads, rows.Err()
}

// InsertDraftEmailParams holds fields for a new draft email row.
type InsertDraftEmailParams struct {
	LeadID    int
	ContactID int
	Subject   string
	Body      string
}

// InsertDraftEmail inserts a draft email row and returns the new email ID.
func (q *Queries) InsertDraftEmail(ctx context.Context, p InsertDraftEmailParams) (int, error) {
	if err := q.checkPool(); err != nil {
		return 0, err
	}
	var id int
	err := q.pool.QueryRow(ctx, `
		INSERT INTO emails (lead_id, contact_id, kind, draft, status)
		VALUES ($1, $2, 'initial', $3, 'draft')
		RETURNING id`,
		p.LeadID, p.ContactID, p.Subject+"|||"+p.Body,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("store: InsertDraftEmail: %w", err)
	}
	return id, nil
}

// PendingDraft is a draft email awaiting user approval.
type PendingDraft struct {
	EmailID      int
	LeadID       int
	ContactID    int
	Company      string
	Title        string
	ContactName  string
	ContactRole  string
	ContactEmail string
	Subject      string
	Body         string
	FitScore     float64
}

// ListPendingDrafts returns all draft emails (status='draft') ordered by fit_score desc.
func (q *Queries) ListPendingDrafts(ctx context.Context) ([]PendingDraft, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT e.id, e.lead_id, e.contact_id,
		       COALESCE(c.name,''), l.title,
		       COALESCE(ct.name,''), COALESCE(ct.role,''), ct.email,
		       e.draft,
		       s.fit_score
		FROM emails e
		JOIN leads l ON l.id = e.lead_id
		JOIN companies c ON c.id = l.company_id
		JOIN contacts ct ON ct.id = e.contact_id
		JOIN scores s ON s.lead_id = l.id
		WHERE e.status = 'draft'
		ORDER BY s.fit_score DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: ListPendingDrafts: %w", err)
	}
	defer rows.Close()

	var drafts []PendingDraft
	for rows.Next() {
		var d PendingDraft
		var raw string
		if err := rows.Scan(
			&d.EmailID, &d.LeadID, &d.ContactID,
			&d.Company, &d.Title,
			&d.ContactName, &d.ContactRole, &d.ContactEmail,
			&raw, &d.FitScore,
		); err != nil {
			return nil, err
		}
		parts := splitDraft(raw)
		d.Subject = parts[0]
		d.Body = parts[1]
		drafts = append(drafts, d)
	}
	return drafts, rows.Err()
}

// GetPendingDraftByID returns a single draft email by ID.
func (q *Queries) GetPendingDraftByID(ctx context.Context, emailID int) (*PendingDraft, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	var d PendingDraft
	var raw string
	err := q.pool.QueryRow(ctx, `
		SELECT e.id, e.lead_id, e.contact_id,
		       COALESCE(c.name,''), l.title,
		       COALESCE(ct.name,''), COALESCE(ct.role,''), ct.email,
		       e.draft,
		       s.fit_score
		FROM emails e
		JOIN leads l ON l.id = e.lead_id
		JOIN companies c ON c.id = l.company_id
		JOIN contacts ct ON ct.id = e.contact_id
		JOIN scores s ON s.lead_id = l.id
		WHERE e.id = $1`, emailID,
	).Scan(
		&d.EmailID, &d.LeadID, &d.ContactID,
		&d.Company, &d.Title,
		&d.ContactName, &d.ContactRole, &d.ContactEmail,
		&raw, &d.FitScore,
	)
	if err != nil {
		return nil, fmt.Errorf("store: GetPendingDraftByID %d: %w", emailID, err)
	}
	parts := splitDraft(raw)
	d.Subject = parts[0]
	d.Body = parts[1]
	return &d, nil
}

// SetEmailStatus updates the status of an email row.
func (q *Queries) SetEmailStatus(ctx context.Context, emailID int, status string) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx,
		`UPDATE emails SET status = $1 WHERE id = $2`, status, emailID)
	return err
}

// MarkEmailSent updates status to 'sent', stores gmail_msg_id and thread_id.
func (q *Queries) MarkEmailSent(ctx context.Context, emailID int, gmailMsgID, threadID string) error {
	if err := q.checkPool(); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		UPDATE emails
		SET status = 'sent', gmail_msg_id = $2, thread_id = $3, sent_at = now()
		WHERE id = $1`,
		emailID, gmailMsgID, threadID,
	)
	return err
}

// ApprovedEmail holds what's needed to actually send an email.
type ApprovedEmail struct {
	EmailID      int
	LeadID       int
	Company      string
	ContactEmail string
	Subject      string
	Body         string
}

// ListApprovedEmails returns emails with status='approved', up to limit.
func (q *Queries) ListApprovedEmails(ctx context.Context, limit int) ([]ApprovedEmail, error) {
	if err := q.checkPool(); err != nil {
		return nil, err
	}
	rows, err := q.pool.Query(ctx, `
		SELECT e.id, e.lead_id, COALESCE(c.name,''), ct.email, e.draft
		FROM emails e
		JOIN leads l ON l.id = e.lead_id
		JOIN companies c ON c.id = l.company_id
		JOIN contacts ct ON ct.id = e.contact_id
		WHERE e.status = 'approved'
		ORDER BY e.id
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: ListApprovedEmails: %w", err)
	}
	defer rows.Close()

	var emails []ApprovedEmail
	for rows.Next() {
		var e ApprovedEmail
		var raw string
		if err := rows.Scan(&e.EmailID, &e.LeadID, &e.Company, &e.ContactEmail, &raw); err != nil {
			return nil, err
		}
		parts := splitDraft(raw)
		e.Subject = parts[0]
		e.Body = parts[1]
		emails = append(emails, e)
	}
	return emails, rows.Err()
}

// splitDraft splits the stored "subject|||body" string into [subject, body].
func splitDraft(raw string) [2]string {
	parts := strings.SplitN(raw, "|||", 2)
	if len(parts) == 2 {
		return [2]string{parts[0], parts[1]}
	}
	return [2]string{"", raw}
}
