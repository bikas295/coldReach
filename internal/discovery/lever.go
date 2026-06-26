package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

const leverAPIBase = "https://api.lever.co/v0/postings/%s?mode=json"

type leverSource struct {
	watchlist []WatchlistEntry
	client    *http.Client
}

// NewLeverSource returns a Source that scrapes Lever job boards.
func NewLeverSource(entries []WatchlistEntry) Source {
	return &leverSource{
		watchlist: entries,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (l *leverSource) Name() string { return "lever" }

type leverPosting struct {
	ID              string `json:"id"`
	Text            string `json:"text"`
	HostedURL       string `json:"hostedUrl"`
	DescriptionPlain string `json:"descriptionPlain"`
	CreatedAt       int64  `json:"createdAt"` // milliseconds Unix timestamp
}

func (l *leverSource) Fetch(ctx context.Context, profile Profile) ([]RawLead, error) {
	var leads []RawLead

	for i, entry := range l.watchlist {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}

		url := fmt.Sprintf(leverAPIBase, entry.Slug)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			log.Printf("lever: %s: build request: %v", entry.Name, err)
			continue
		}

		resp, err := l.client.Do(req)
		if err != nil {
			log.Printf("lever: %s: http error: %v", entry.Name, err)
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			log.Printf("lever: %s: 429 rate limited, stopping", entry.Name)
			resp.Body.Close()
			break
		}
		if resp.StatusCode == http.StatusNotFound {
			log.Printf("lever: %s: 404 (slug may be wrong), skipping", entry.Name)
			resp.Body.Close()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			log.Printf("lever: %s: unexpected status %d", entry.Name, resp.StatusCode)
			resp.Body.Close()
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			log.Printf("lever: %s: read body: %v", entry.Name, err)
			continue
		}

		var postings []leverPosting
		if err := json.Unmarshal(body, &postings); err != nil {
			log.Printf("lever: %s: unmarshal: %v", entry.Name, err)
			continue
		}

		for _, p := range postings {
			lead := RawLead{
				Title:         p.Text,
				URL:           p.HostedURL,
				JDText:        p.DescriptionPlain,
				Company:       entry.Name,
				CompanyDomain: entry.Domain,
				Source:        "lever",
			}
			if p.CreatedAt > 0 {
				// CreatedAt is milliseconds Unix timestamp
				t := time.UnixMilli(p.CreatedAt)
				lead.PostedAt = &t
			}
			leads = append(leads, lead)
		}

		log.Printf("lever: %s: fetched %d jobs", entry.Name, len(postings))
	}

	return leads, nil
}
