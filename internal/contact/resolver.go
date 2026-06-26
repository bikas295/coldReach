// Package contact resolves email addresses for leads via a waterfall:
//   1. Check existing contacts in DB (skip company if already populated)
//   2. Hunter.io domain-search (up to 10 results, filtered to eng roles)
//   3. Apollo.io people-search (if APOLLO_API_KEY is set)
//   4. Pattern-guess + MX-verify (last resort, returns best-guess emails)
package contact

import (
	"context"
	"fmt"
	"log"
	"sort"

	"github.com/bboro/sidedoor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ResolvedContact is a contact found by any step in the waterfall.
type ResolvedContact struct {
	Name     string
	Role     string
	Email    string
	FoundVia string // "hunter", "apollo", "pattern"
}

// CompanyResult holds the contacts resolved for a single company.
type CompanyResult struct {
	CompanyID   int
	CompanyName string
	Domain      string
	Contacts    []ResolvedContact
	Skipped     bool   // true if contacts already existed in DB
	SkipReason  string // e.g. "existing", "no_mx", "all_failed"
}

// Config holds API keys needed for the resolution waterfall.
type Config struct {
	HunterAPIKey string // optional; skips Hunter step if empty
	ApolloAPIKey string // optional; skips Apollo step if empty
	GitHubToken  string // optional; raises GitHub rate limit 60→5000/hr
}

// RunContactResolution resolves contacts for the top `limit` scored leads
// (one resolution attempt per unique company). Returns a slice of results.
func RunContactResolution(ctx context.Context, cfg Config, pool *pgxpool.Pool, limit int) ([]CompanyResult, error) {
	q := store.New(pool)

	// 1. Fetch companies that need contacts
	companies, err := q.ListCompaniesNeedingContacts(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("contact: list companies: %w", err)
	}

	var results []CompanyResult

	for _, co := range companies {
		result := CompanyResult{
			CompanyID:   co.CompanyID,
			CompanyName: co.CompanyName,
			Domain:      co.Domain,
		}

		if co.Domain == "" {
			result.Skipped = true
			result.SkipReason = "no_domain"
			results = append(results, result)
			continue
		}

		// 2. MX check — skip if domain doesn't accept email at all
		if !DomainHasMX(co.Domain) {
			log.Printf("contact: %s — no MX records, skipping", co.Domain)
			result.Skipped = true
			result.SkipReason = "no_mx"
			results = append(results, result)
			continue
		}

		// 3. Hunter.io
		hunterContacts, err := hunterDomainSearch(ctx, cfg.HunterAPIKey, co.Domain)
		if err != nil {
			log.Printf("contact: hunter %s: %v", co.Domain, err)
		}
		result.Contacts = append(result.Contacts, hunterContacts...)

		// 4. Apollo.io (if configured and Hunter found nothing)
		if len(result.Contacts) == 0 {
			apolloContacts, err := apolloPeopleSearch(ctx, cfg.ApolloAPIKey, co.Domain)
			if err != nil {
				log.Printf("contact: apollo %s: %v", co.Domain, err)
			}
			result.Contacts = append(result.Contacts, apolloContacts...)
		}

		// 5. GitHub commit emails (free fallback — domain-matched emails only)
		if len(result.Contacts) == 0 {
			ghContacts, err := githubOrgContacts(ctx, cfg.GitHubToken, co.CompanyName, co.Domain)
			if err != nil {
				log.Printf("contact: github %s: %v", co.Domain, err)
			}
			result.Contacts = append(result.Contacts, ghContacts...)
		}

		// 5. Rank and deduplicate contacts
		result.Contacts = rankAndDedup(result.Contacts)

		// 6. Store in DB (up to 3 best contacts per company)
		stored := 0
		for _, c := range result.Contacts {
			if stored >= 3 {
				break
			}
			_, err := q.InsertContact(ctx, store.InsertContactParams{
				CompanyID:    &co.CompanyID,
				Name:         c.Name,
				Role:         c.Role,
				Email:        c.Email,
				VerifyStatus: "unverified",
				FoundVia:     c.FoundVia,
			})
			if err != nil {
				log.Printf("contact: InsertContact %s (%s): %v", c.Email, co.Domain, err)
				continue
			}
			stored++
		}

		if len(result.Contacts) == 0 {
			result.Skipped = true
			if cfg.HunterAPIKey == "" && cfg.ApolloAPIKey == "" {
				result.SkipReason = "no_api_key"
			} else {
				result.SkipReason = "not_found"
			}
		}

		results = append(results, result)
	}

	return results, nil
}

// rankAndDedup deduplicates by email, sorts by role quality (eng leaders first),
// and returns the ranked slice. Engineering managers beat generic engineers.
func rankAndDedup(contacts []ResolvedContact) []ResolvedContact {
	seen := make(map[string]bool)
	var deduped []ResolvedContact
	for _, c := range contacts {
		if c.Email == "" || seen[c.Email] {
			continue
		}
		seen[c.Email] = true
		deduped = append(deduped, c)
	}

	sort.Slice(deduped, func(i, j int) bool {
		si := roleScore(deduped[i].Role)
		sj := roleScore(deduped[j].Role)
		return si > sj
	})
	return deduped
}
