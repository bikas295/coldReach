package contact

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

const hunterBase = "https://api.hunter.io/v2"

// hunterDomainSearch calls Hunter.io's domain-search endpoint and returns
// up to 5 contacts. Returns nil, nil when apiKey is empty (opted out).
func hunterDomainSearch(ctx context.Context, apiKey, domain string) ([]ResolvedContact, error) {
	if apiKey == "" {
		return nil, nil
	}

	params := url.Values{
		"domain":  {domain},
		"api_key": {apiKey},
		"limit":   {"10"},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		hunterBase+"/domain-search?"+params.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("hunter: build request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hunter: http do: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("hunter: read body: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("hunter: invalid API key")
	case http.StatusTooManyRequests:
		return nil, fmt.Errorf("hunter: quota exhausted")
	case http.StatusPaymentRequired:
		return nil, fmt.Errorf("hunter: quota exhausted (402)")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hunter: status %d: %s", resp.StatusCode, string(body))
	}

	var payload struct {
		Data struct {
			Emails []struct {
				Value     string `json:"value"`
				FirstName string `json:"first_name"`
				LastName  string `json:"last_name"`
				Position  string `json:"position"`
				Seniority string `json:"seniority"`
				Type      string `json:"type"`
			} `json:"emails"`
		} `json:"data"`
		Errors []struct {
			Details string `json:"details"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("hunter: parse response: %w", err)
	}
	if len(payload.Errors) > 0 {
		return nil, fmt.Errorf("hunter: API error: %s", payload.Errors[0].Details)
	}

	var contacts []ResolvedContact
	for _, e := range payload.Data.Emails {
		name := e.FirstName
		if e.LastName != "" {
			if name != "" {
				name += " "
			}
			name += e.LastName
		}
		contacts = append(contacts, ResolvedContact{
			Name:     name,
			Role:     e.Position,
			Email:    e.Value,
			FoundVia: "hunter",
		})
	}
	return contacts, nil
}
