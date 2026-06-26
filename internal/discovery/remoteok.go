package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const remoteOKAPI = "https://remoteok.com/api"

type remoteOKSource struct {
	client *http.Client
}

// NewRemoteOKSource returns a Source that fetches from RemoteOK.
func NewRemoteOKSource() Source {
	return &remoteOKSource{
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (r *remoteOKSource) Name() string { return "remoteok" }

type remoteOKJob struct {
	ID          string   `json:"id"`
	Company     string   `json:"company"`
	Position    string   `json:"position"`
	URL         string   `json:"url"`
	Description string   `json:"description"`
	Location    string   `json:"location"`
	Tags        []string `json:"tags"`
	Date        string   `json:"date"`
}

func (r *remoteOKSource) Fetch(ctx context.Context, profile Profile) ([]RawLead, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteOKAPI, nil)
	if err != nil {
		return nil, fmt.Errorf("remoteok: build request: %w", err)
	}
	req.Header.Set("User-Agent", "sidedoor/1.0")

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("remoteok: http error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remoteok: unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("remoteok: read body: %w", err)
	}

	// Response is a JSON array; index 0 is a legal notice object — skip it.
	// Use json.RawMessage to handle mixed types safely.
	var rawItems []json.RawMessage
	if err := json.Unmarshal(body, &rawItems); err != nil {
		return nil, fmt.Errorf("remoteok: unmarshal array: %w", err)
	}

	var leads []RawLead
	for i, raw := range rawItems {
		if i == 0 {
			// Skip the legal notice at index 0
			continue
		}

		var job remoteOKJob
		if err := json.Unmarshal(raw, &job); err != nil {
			log.Printf("remoteok: skip item %d: %v", i, err)
			continue
		}

		if !isRemoteOKLocationOK(job.Location) {
			continue
		}

		lead := RawLead{
			Title:         job.Position,
			URL:           job.URL,
			JDText:        job.Description,
			Company:       job.Company,
			CompanyDomain: deriveCompanyDomain(job.Company),
			Source:        "remoteok",
		}
		if job.Date != "" {
			if t, err := time.Parse(time.RFC3339, job.Date); err == nil {
				lead.PostedAt = &t
			}
		}
		leads = append(leads, lead)
	}

	log.Printf("remoteok: fetched %d jobs (after location filter)", len(leads))
	return leads, nil
}

// isRemoteOKLocationOK returns true if the job location is remote-friendly or India-based.
func isRemoteOKLocationOK(location string) bool {
	lower := strings.ToLower(location)
	switch {
	case lower == "worldwide", lower == "remote", lower == "anywhere":
		return true
	case strings.Contains(lower, "india"):
		return true
	case strings.Contains(lower, "worldwide"):
		return true
	case strings.Contains(lower, "remote"):
		return true
	case strings.Contains(lower, "anywhere"):
		return true
	}
	return false
}

// parenTagRe strips parenthetical suffixes like "(YC X25)" or "(YC W24)" from company names.
var parenTagRe = regexp.MustCompile(`\s*\(.*?\)\s*$`)

// cleanCompanyName strips YC batch tags and separator chars from company names.
// e.g. "Carma (YC W24)" → "Carma", "Catalyst·Wayfare AI" → "Catalyst"
func cleanCompanyName(name string) string {
	clean := parenTagRe.ReplaceAllString(name, "")
	// Strip middle-dot separated suffixes (HN uses · as a field separator)
	clean = strings.Split(clean, "·")[0]
	return strings.TrimSpace(clean)
}

// deriveCompanyDomain makes a best-effort domain from a company name.
// e.g. "Stripe" → "stripe.com", "Carma (YC W24)" → "carma.com".
// Contact resolution can override the guess with a real domain later.
func deriveCompanyDomain(company string) string {
	if company == "" {
		return ""
	}
	// Strip trailing parenthetical tags: "(YC W24)", "(YC X25)", "(acquired)", etc.
	clean := parenTagRe.ReplaceAllString(company, "")
	// Also handle middle dots / bullet chars used as separators in HN posts
	clean = strings.Split(clean, "·")[0]
	clean = strings.TrimSpace(clean)

	slug := strings.ToLower(clean)
	slug = strings.ReplaceAll(slug, " ", "")
	slug = strings.ReplaceAll(slug, ".", "")
	slug = strings.ReplaceAll(slug, ",", "")
	slug = strings.ReplaceAll(slug, "'", "")
	slug = strings.ReplaceAll(slug, "&", "")
	slug = strings.ReplaceAll(slug, "-", "")
	if slug == "" {
		return ""
	}
	return slug + ".com"
}
