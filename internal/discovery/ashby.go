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

const ashbyAPIBase = "https://api.ashbyhq.com/posting-api/job-board/%s"

type ashbySource struct {
	watchlist []WatchlistEntry
	client    *http.Client
}

// NewAshbySource returns a Source that scrapes Ashby job boards.
func NewAshbySource(entries []WatchlistEntry) Source {
	return &ashbySource{
		watchlist: entries,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (a *ashbySource) Name() string { return "ashby" }

type ashbyResponse struct {
	JobPostings []struct {
		ID              string `json:"id"`
		Title           string `json:"title"`
		JobURL          string `json:"jobUrl"`
		DescriptionHTML string `json:"descriptionHtml"`
		PublishedAt     string `json:"publishedAt"`
	} `json:"jobPostings"`
}

func (a *ashbySource) Fetch(ctx context.Context, profile Profile) ([]RawLead, error) {
	var leads []RawLead

	for i, entry := range a.watchlist {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}

		url := fmt.Sprintf(ashbyAPIBase, entry.Slug)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			log.Printf("ashby: %s: build request: %v", entry.Name, err)
			continue
		}

		resp, err := a.client.Do(req)
		if err != nil {
			log.Printf("ashby: %s: http error: %v", entry.Name, err)
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			log.Printf("ashby: %s: 429 rate limited, stopping", entry.Name)
			resp.Body.Close()
			break
		}
		if resp.StatusCode == http.StatusNotFound {
			log.Printf("ashby: %s: 404 (slug may be wrong), skipping", entry.Name)
			resp.Body.Close()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			log.Printf("ashby: %s: unexpected status %d", entry.Name, resp.StatusCode)
			resp.Body.Close()
			continue
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			log.Printf("ashby: %s: read body: %v", entry.Name, err)
			continue
		}

		var ashbyResp ashbyResponse
		if err := json.Unmarshal(body, &ashbyResp); err != nil {
			log.Printf("ashby: %s: unmarshal: %v", entry.Name, err)
			continue
		}

		for _, jp := range ashbyResp.JobPostings {
			lead := RawLead{
				Title:         jp.Title,
				URL:           jp.JobURL,
				JDText:        jp.DescriptionHTML,
				Company:       entry.Name,
				CompanyDomain: entry.Domain,
				Source:        "ashby",
			}
			if jp.PublishedAt != "" {
				if t, err := time.Parse(time.RFC3339, jp.PublishedAt); err == nil {
					lead.PostedAt = &t
				}
			}
			leads = append(leads, lead)
		}

		log.Printf("ashby: %s: fetched %d jobs", entry.Name, len(ashbyResp.JobPostings))
	}

	return leads, nil
}
