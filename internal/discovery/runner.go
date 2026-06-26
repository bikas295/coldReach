package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/bboro/sidedoor/internal/config"
	"github.com/bboro/sidedoor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// perSourceTimeout is the maximum time a single source may take.
// 24 companies × 15 s worst-case = 360 s — cap the whole source at 90 s instead.
const perSourceTimeout = 90 * time.Second

// RunDiscovery runs all enabled sources, deduplicates against DB, and stores new leads.
// Returns the count of new leads stored.
func RunDiscovery(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, watchlistPath string) (int, error) {
	// 1. Load watchlist
	wl, err := LoadWatchlist(watchlistPath)
	if err != nil {
		return 0, fmt.Errorf("discovery: load watchlist: %w", err)
	}
	log.Printf("discovery: watchlist loaded — greenhouse:%d lever:%d ashby:%d",
		len(wl.Greenhouse), len(wl.Lever), len(wl.Ashby))

	// 2. Build profile from DB (extract keywords from resume)
	q := store.New(pool)
	profile := buildProfile(ctx, q)

	// 3. Initialise sources
	sources := []Source{
		NewGreenhouseSource(wl.Greenhouse),
		NewLeverSource(wl.Lever),
		NewAshbySource(wl.Ashby),
		NewHNSource(),
		NewRemoteOKSource(),
	}

	// 4. Fetch from all sources (collect everything first, then batch-dedup)
	type taggedLead struct {
		raw        RawLead
		sourceName string
	}
	var allLeads []taggedLead

	for _, src := range sources {
		name := src.Name()
		log.Printf("discovery: fetching source %s", name)

		srcCtx, srcCancel := context.WithTimeout(ctx, perSourceTimeout)
		leads, err := src.Fetch(srcCtx, profile)
		srcCancel()
		if err != nil {
			log.Printf("discovery: source %s error: %v (continuing)", name, err)
			continue
		}
		log.Printf("discovery: source %s — %d leads fetched", name, len(leads))
		for _, l := range leads {
			allLeads = append(allLeads, taggedLead{raw: l, sourceName: name})
		}
	}

	if len(allLeads) == 0 {
		return 0, nil
	}

	// 5. One round-trip to find which hashes already exist
	hashes := make([]string, len(allLeads))
	for i, tl := range allLeads {
		hashes[i] = DedupHash(tl.raw.Company, tl.raw.Title)
	}
	existing, err := q.GetExistingDedupHashes(ctx, hashes)
	if err != nil {
		log.Printf("discovery: batch dedup check failed: %v — falling back to skip-all", err)
		existing = map[string]bool{}
	}
	log.Printf("discovery: %d leads total, %d already in DB, writing new ones…", len(allLeads), len(existing))

	// 6. Write only the new leads
	totalNew := 0
	for i, tl := range allLeads {
		hash := hashes[i]
		if existing[hash] {
			continue
		}

		raw := tl.raw
		name := tl.sourceName

		domain := raw.CompanyDomain
		if domain == "" {
			domain = deriveCompanyDomain(raw.Company)
		}
		sourceName := name
		companyID, err := q.UpsertCompany(ctx, store.UpsertCompanyParams{
			Name:   cleanCompanyName(raw.Company),
			Domain: domain,
			Source: &sourceName,
		})
		if err != nil {
			log.Printf("discovery: upsert company %q: %v", raw.Company, err)
			continue
		}

		url := ptrString(raw.URL)
		jdText := ptrString(raw.JDText)
		leadSource := ptrString(raw.Source)
		leadID, err := q.InsertLead(ctx, store.InsertLeadParams{
			CompanyID: &companyID,
			Title:     raw.Title,
			URL:       url,
			JDText:    jdText,
			Source:    leadSource,
			DedupHash: hash,
		})
		if err != nil {
			log.Printf("discovery: insert lead %q @ %q: %v", raw.Title, raw.Company, err)
			continue
		}

		payload, _ := json.Marshal(map[string]string{
			"source": raw.Source,
			"url":    raw.URL,
		})
		if err := q.InsertEvent(ctx, store.InsertEventParams{
			LeadID:      &leadID,
			Type:        "sourced",
			PayloadJSON: json.RawMessage(payload),
		}); err != nil {
			log.Printf("discovery: insert event for lead %d: %v", leadID, err)
		}

		totalNew++
	}

	return totalNew, nil
}

// buildProfile fetches skills/keywords from the stored profile for filtering.
func buildProfile(ctx context.Context, q *store.Queries) Profile {
	p, err := q.GetProfile(ctx)
	if err != nil {
		log.Printf("discovery: could not load profile for keyword building: %v", err)
		return Profile{}
	}

	// Parse skills from resume_json
	var resume struct {
		Skills     []string `json:"skills"`
		Experience []struct {
			Title   string   `json:"title"`
			Bullets []string `json:"bullets"`
		} `json:"experience"`
	}
	if err := json.Unmarshal(p.ResumeJSON, &resume); err != nil {
		log.Printf("discovery: parse resume JSON: %v", err)
		return Profile{}
	}

	keywords := make([]string, 0, len(resume.Skills)+len(resume.Experience))
	keywords = append(keywords, resume.Skills...)
	for _, exp := range resume.Experience {
		keywords = append(keywords, exp.Title)
	}

	return Profile{
		Skills:   resume.Skills,
		Keywords: keywords,
	}
}

// ptrString returns a pointer to s, or nil if s is empty.
func ptrString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
