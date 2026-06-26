package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

const greenhouseAPIBase = "https://boards-api.greenhouse.io/v1/boards/%s/jobs?content=true"

type greenhouseSource struct {
	watchlist []WatchlistEntry
	client    *http.Client
}

// NewGreenhouseSource returns a Source that scrapes Greenhouse job boards.
func NewGreenhouseSource(entries []WatchlistEntry) Source {
	return &greenhouseSource{
		watchlist: entries,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (g *greenhouseSource) Name() string { return "greenhouse" }

type greenhouseResponse struct {
	Jobs []struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		AbsoluteURL string `json:"absolute_url"`
		Content     string `json:"content"`
		UpdatedAt   string `json:"updated_at"`
	} `json:"jobs"`
}

func (g *greenhouseSource) Fetch(ctx context.Context, profile Profile) ([]RawLead, error) {
	var leads []RawLead

	for i, entry := range g.watchlist {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}

		url := fmt.Sprintf(greenhouseAPIBase, entry.Slug)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			log.Printf("greenhouse: %s: build request: %v", entry.Name, err)
			continue
		}

		resp, err := g.client.Do(req)
		if err != nil {
			log.Printf("greenhouse: %s: http error: %v", entry.Name, err)
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			log.Printf("greenhouse: %s: 429 rate limited, stopping", entry.Name)
			resp.Body.Close()
			break
		}
		if resp.StatusCode == http.StatusNotFound {
			log.Printf("greenhouse: %s: 404 (slug may be wrong), skipping", entry.Name)
			resp.Body.Close()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			log.Printf("greenhouse: %s: unexpected status %d", entry.Name, resp.StatusCode)
			resp.Body.Close()
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			log.Printf("greenhouse: %s: read body: %v", entry.Name, err)
			continue
		}

		var ghResp greenhouseResponse
		if err := json.Unmarshal(body, &ghResp); err != nil {
			log.Printf("greenhouse: %s: unmarshal: %v", entry.Name, err)
			continue
		}

		for _, job := range ghResp.Jobs {
			lead := RawLead{
				Title:         job.Title,
				URL:           job.AbsoluteURL,
				JDText:        job.Content,
				Company:       entry.Name,
				CompanyDomain: entry.Domain,
				Source:        "greenhouse",
			}
			if job.UpdatedAt != "" {
				if t, err := time.Parse(time.RFC3339, job.UpdatedAt); err == nil {
					lead.PostedAt = &t
				}
			}
			leads = append(leads, lead)
		}

		log.Printf("greenhouse: %s: fetched %d jobs", entry.Name, len(ghResp.Jobs))
	}

	return leads, nil
}

// containsAny returns true if s contains any of the given substrings (case-insensitive).
func containsAny(s string, subs []string) bool {
	lower := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(lower, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}
