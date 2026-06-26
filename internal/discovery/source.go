package discovery

import (
	"context"
	"time"
)

// RawLead holds scraped job posting data before dedup/storage.
type RawLead struct {
	Title         string
	URL           string
	JDText        string
	Company       string
	CompanyDomain string  // e.g. "stripe.com"
	Source        string  // "greenhouse", "lever", "ashby", "hn_hiring", "remoteok", "manual"
	PostedAt      *time.Time
}

// Source is the interface every job-board scraper implements.
type Source interface {
	Name() string
	Fetch(ctx context.Context, profile Profile) ([]RawLead, error)
}

// Profile contains candidate attributes used for optional lead filtering.
type Profile struct {
	Skills   []string
	Keywords []string // derived from profile for basic text filtering
}
