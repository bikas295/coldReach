package contact

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const apolloBase = "https://api.apollo.io/api/v1"

// apolloPeopleSearch calls Apollo.io's people search for engineering leaders
// at the given domain. Returns nil, nil when apiKey is empty.
// NOTE: Apollo's free plan (100 enrichment credits) does NOT include domain
// search — only paid plans can search by org domain. This step is a no-op on
// free plans; upgrade to "Basic" ($49/mo) to enable it.
func apolloPeopleSearch(ctx context.Context, apiKey, domain string) ([]ResolvedContact, error) {
	if apiKey == "" {
		return nil, nil
	}

	reqBody, _ := json.Marshal(map[string]interface{}{
		"q_organization_domains":  domain,
		"person_titles":           []string{"cto", "vp engineering", "engineering manager", "tech lead", "director of engineering", "head of engineering"},
		"page":                    1,
		"per_page":                5,
		"contact_email_status_v2": []string{"verified", "likely_to_engage"},
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		apolloBase+"/people/search",
		bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("apollo: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("X-Api-Key", apiKey) // Apollo requires key in X-Api-Key header

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("apollo: http do: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("apollo: read body: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("apollo: invalid API key")
	}
	if resp.StatusCode == http.StatusForbidden {
		// 403 = endpoint not available on free plan; silently skip rather than error-spamming
		return nil, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("apollo: rate limit exhausted")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("apollo: status %d: %.200s", resp.StatusCode, string(body))
	}

	var payload struct {
		People []struct {
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
			Title     string `json:"title"`
			Email     string `json:"email"`
		} `json:"people"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("apollo: parse response: %w", err)
	}

	var contacts []ResolvedContact
	for _, p := range payload.People {
		if p.Email == "" {
			continue // Apollo often omits emails on free tier
		}
		name := p.FirstName
		if p.LastName != "" {
			if name != "" {
				name += " "
			}
			name += p.LastName
		}
		contacts = append(contacts, ResolvedContact{
			Name:     name,
			Role:     p.Title,
			Email:    p.Email,
			FoundVia: "apollo",
		})
	}
	return contacts, nil
}
