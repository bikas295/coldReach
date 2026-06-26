package contact

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const githubBase = "https://api.github.com"

// githubOrgContacts finds engineering contacts via public GitHub commit history.
// It searches for the company's GitHub org, picks recently-pushed repos,
// and extracts commit author emails. No token = 60 req/hr; with GITHUB_TOKEN = 5000/hr.
func githubOrgContacts(ctx context.Context, token, companyName, domain string) ([]ResolvedContact, error) {
	client := &githubClient{token: token}

	// 1. Find the GitHub org for this company
	orgLogin, err := client.findOrg(ctx, companyName, domain)
	if err != nil || orgLogin == "" {
		return nil, err // not found — silently skip
	}

	// 2. Get the 3 most recently pushed public repos
	repos, err := client.listRepos(ctx, orgLogin)
	if err != nil || len(repos) == 0 {
		return nil, err
	}

	// 3. Collect unique author emails from commits
	seen := make(map[string]bool)
	var contacts []ResolvedContact

	for _, repo := range repos {
		if len(contacts) >= 5 {
			break
		}
		commits, err := client.listCommits(ctx, orgLogin, repo)
		if err != nil {
			continue
		}
		for _, c := range commits {
			email := c.Email
			name := c.Name
			if email == "" || seen[email] {
				continue
			}
			// Skip noreply and bot addresses
			if strings.Contains(email, "noreply") || strings.Contains(email, "+") {
				continue
			}
			// Only keep emails that match the company domain
			if !strings.HasSuffix(email, "@"+domain) {
				continue
			}
			seen[email] = true
			contacts = append(contacts, ResolvedContact{
				Name:     name,
				Role:     "", // not available from commits
				Email:    email,
				FoundVia: "github",
			})
		}
	}

	return contacts, nil
}

// ── internal HTTP client ─────────────────────────────────────────────────────

type githubClient struct {
	token string
}

func (g *githubClient) do(ctx context.Context, urlStr string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: http do: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("github: rate limited")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github: status %d", resp.StatusCode)
	}
	return body, nil
}

// findOrg searches GitHub for an org matching the company name, then verifies
// the org's blog/website domain matches. Returns "" if not found.
func (g *githubClient) findOrg(ctx context.Context, companyName, domain string) (string, error) {
	q := url.QueryEscape(companyName + " type:org")
	body, err := g.do(ctx, githubBase+"/search/users?q="+q+"&per_page=5")
	if err != nil {
		return "", err
	}

	var result struct {
		Items []struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", nil
	}

	for _, item := range result.Items {
		if item.Type != "Organization" {
			continue
		}
		// Verify the org belongs to this company by checking its profile domain
		if ok, _ := g.orgMatchesDomain(ctx, item.Login, domain); ok {
			return item.Login, nil
		}
	}
	return "", nil
}

// orgMatchesDomain checks that the GitHub org's blog/company field matches our domain.
func (g *githubClient) orgMatchesDomain(ctx context.Context, login, domain string) (bool, error) {
	body, err := g.do(ctx, githubBase+"/orgs/"+login)
	if err != nil {
		return false, err
	}
	var org struct {
		Blog    string `json:"blog"`
		Company string `json:"company"`
		Name    string `json:"name"`
	}
	if err := json.Unmarshal(body, &org); err != nil {
		return false, nil
	}
	combined := strings.ToLower(org.Blog + " " + org.Company + " " + org.Name)
	return strings.Contains(combined, strings.TrimSuffix(domain, ".com")), nil
}

// listRepos returns the login names of the 3 most recently pushed repos.
func (g *githubClient) listRepos(ctx context.Context, org string) ([]string, error) {
	body, err := g.do(ctx, fmt.Sprintf("%s/orgs/%s/repos?sort=pushed&per_page=3", githubBase, org))
	if err != nil {
		return nil, err
	}
	var repos []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &repos); err != nil {
		return nil, nil
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.Name)
	}
	return names, nil
}

type commitAuthor struct {
	Name  string
	Email string
}

// listCommits returns the last 10 commit authors for a repo.
func (g *githubClient) listCommits(ctx context.Context, org, repo string) ([]commitAuthor, error) {
	body, err := g.do(ctx, fmt.Sprintf("%s/repos/%s/%s/commits?per_page=10", githubBase, org, repo))
	if err != nil {
		return nil, err
	}
	var commits []struct {
		Commit struct {
			Author struct {
				Name  string `json:"name"`
				Email string `json:"email"`
			} `json:"author"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &commits); err != nil {
		return nil, nil
	}
	authors := make([]commitAuthor, 0, len(commits))
	for _, c := range commits {
		authors = append(authors, commitAuthor{
			Name:  c.Commit.Author.Name,
			Email: c.Commit.Author.Email,
		})
	}
	return authors, nil
}
