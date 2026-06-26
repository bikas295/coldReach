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

const (
	// search_by_date returns newest first — so hits[0] is always the most recent hiring thread
	hnWhoIsHiringSearch = "https://hn.algolia.com/api/v1/search_by_date?tags=story,author_whoishiring&hitsPerPage=1"
	hnCommentsByStory   = "https://hn.algolia.com/api/v1/search_by_date?tags=comment,story_%s&hitsPerPage=100&page=%d"
	hnMaxPages          = 5
	hnMinCommentLen     = 100
)

type hnSource struct {
	client *http.Client
}

// NewHNSource returns a Source that fetches from HN "Who is Hiring" threads.
func NewHNSource() Source {
	return &hnSource{
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (h *hnSource) Name() string { return "hn_hiring" }

type hnSearchResponse struct {
	Hits []struct {
		ObjectID string `json:"objectID"`
		Title    string `json:"title"`
	} `json:"hits"`
}

type hnCommentsResponse struct {
	Hits []struct {
		ObjectID    string `json:"objectID"`
		CommentText string `json:"comment_text"`
		CreatedAt   string `json:"created_at"`
	} `json:"hits"`
	NbPages int `json:"nbPages"`
}

func (h *hnSource) Fetch(ctx context.Context, profile Profile) ([]RawLead, error) {
	// Step 1: Find the most recent "Who is Hiring" story
	storyID, err := h.findHiringStory(ctx)
	if err != nil {
		return nil, fmt.Errorf("hn: find hiring story: %w", err)
	}
	log.Printf("hn: found hiring story ID: %s", storyID)

	// Step 2: Fetch comments from that story
	var leads []RawLead
	for page := 0; page < hnMaxPages; page++ {
		url := fmt.Sprintf(hnCommentsByStory, storyID, page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			log.Printf("hn: build request page %d: %v", page, err)
			break
		}

		resp, err := h.client.Do(req)
		if err != nil {
			log.Printf("hn: http error page %d: %v", page, err)
			break
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			log.Printf("hn: read body page %d: %v", page, err)
			break
		}

		var commentsResp hnCommentsResponse
		if err := json.Unmarshal(body, &commentsResp); err != nil {
			log.Printf("hn: unmarshal page %d: %v", page, err)
			break
		}

		if len(commentsResp.Hits) == 0 {
			break
		}

		for _, hit := range commentsResp.Hits {
			if len(hit.CommentText) < hnMinCommentLen {
				continue
			}

			company := parseHNCompany(hit.CommentText)
			title := parseHNTitle(hit.CommentText)

			var postedAt *time.Time
			if hit.CreatedAt != "" {
				if t, err := time.Parse(time.RFC3339, hit.CreatedAt); err == nil {
					postedAt = &t
				}
			}

			leads = append(leads, RawLead{
				Title:         title,
				URL:           fmt.Sprintf("https://news.ycombinator.com/item?id=%s", hit.ObjectID),
				JDText:        hit.CommentText,
				Company:       company,
				CompanyDomain: "", // best-effort; contact resolution will fix later
				Source:        "hn_hiring",
				PostedAt:      postedAt,
			})
		}

		// Stop if we've gone through all pages
		if page+1 >= commentsResp.NbPages {
			break
		}
	}

	log.Printf("hn: fetched %d job comments from story %s", len(leads), storyID)
	return leads, nil
}

func (h *hnSource) findHiringStory(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hnWhoIsHiringSearch, nil)
	if err != nil {
		return "", err
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	var searchResp hnSearchResponse
	if err := json.Unmarshal(body, &searchResp); err != nil {
		return "", err
	}

	if len(searchResp.Hits) == 0 {
		return "", fmt.Errorf("no hiring stories found")
	}

	return searchResp.Hits[0].ObjectID, nil
}

// parseHNCompany extracts company name from a HN job comment.
// HN jobs traditionally use "Company | Role | Location | ..." format.
func parseHNCompany(commentText string) string {
	// Strip HTML tags for parsing
	text := stripHTMLTags(commentText)
	text = strings.TrimSpace(text)

	// Split by pipe character
	parts := strings.Split(text, "|")
	if len(parts) >= 1 {
		company := strings.TrimSpace(parts[0])
		// Truncate if too long (some posts don't use pipe format)
		if len(company) > 60 {
			words := strings.Fields(company)
			if len(words) > 0 {
				return words[0]
			}
		}
		if company != "" {
			return company
		}
	}

	// Fallback: first word
	words := strings.Fields(text)
	if len(words) > 0 {
		return words[0]
	}
	return "Unknown"
}

// parseHNTitle extracts a job title from a HN job comment.
func parseHNTitle(commentText string) string {
	text := stripHTMLTags(commentText)
	text = strings.TrimSpace(text)

	parts := strings.Split(text, "|")
	if len(parts) >= 2 {
		title := strings.TrimSpace(parts[1])
		if title != "" && len(title) < 120 {
			return title
		}
	}

	// Fallback: first line, truncated
	lines := strings.Split(text, "\n")
	if len(lines) > 0 {
		first := strings.TrimSpace(lines[0])
		if len(first) > 100 {
			first = first[:100]
		}
		return first
	}
	return "Position"
}

// stripHTMLTags removes HTML tags from a string.
func stripHTMLTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	// Decode common HTML entities
	result := b.String()
	result = strings.ReplaceAll(result, "&amp;", "&")
	result = strings.ReplaceAll(result, "&lt;", "<")
	result = strings.ReplaceAll(result, "&gt;", ">")
	result = strings.ReplaceAll(result, "&quot;", "\"")
	result = strings.ReplaceAll(result, "&#x27;", "'")
	result = strings.ReplaceAll(result, "&nbsp;", " ")
	return result
}
