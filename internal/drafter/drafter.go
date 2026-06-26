// Package drafter generates cold email drafts for scored leads.
//
// Philosophy: the job posting is a company-discovery signal, not a role match.
// Every email is about the company — why it caught attention, what makes it
// interesting — not just whether the open role is a fit.
package drafter

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/bboro/sidedoor/internal/config"
	"github.com/bboro/sidedoor/internal/llm"
	"github.com/bboro/sidedoor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Draft is a generated email ready for review.
type Draft struct {
	LeadID      int
	ContactID   int
	ContactEmail string
	Subject     string
	Body        string
}

// resumeProfile mirrors the subset used in scoring.
type resumeProfile struct {
	Name                  string   `json:"name"`
	Skills                []string `json:"skills"`
	ProofOfWorkHighlights []string `json:"proof_of_work_highlights"`
	Experience            []struct {
		Company string `json:"company"`
		Title   string `json:"title"`
		Dates   string `json:"dates"`
	} `json:"experience"`
}

// RunDrafter generates cold email drafts for the top N scored leads that have
// contacts but no draft yet. Drafts are stored in the emails table.
// Returns (drafted count, error).
func RunDrafter(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, limit int) (int, error) {
	q := store.New(pool)

	// Load profile
	profile, err := q.GetProfile(ctx)
	if err != nil {
		return 0, fmt.Errorf("drafter: no profile — run ingest-resume first")
	}
	var resume resumeProfile
	if err := json.Unmarshal(profile.ResumeJSON, &resume); err != nil {
		return 0, fmt.Errorf("drafter: parse resume: %w", err)
	}

	// Load leads ready for drafting
	leads, err := q.ListLeadsForDrafting(ctx, limit)
	if err != nil {
		return 0, fmt.Errorf("drafter: list leads: %w", err)
	}

	if len(leads) == 0 {
		log.Println("drafter: no leads ready for drafting (need scored leads with contacts and score ≥ 7.0)")
		return 0, nil
	}

	drafted := 0
	for _, l := range leads {
		draft, err := generateDraft(ctx, cfg, resume, l)
		if err != nil {
			log.Printf("drafter: lead %d (%s @ %s): %v", l.LeadID, l.Title, l.Company, err)
			continue
		}

		emailID, err := q.InsertDraftEmail(ctx, store.InsertDraftEmailParams{
			LeadID:    l.LeadID,
			ContactID: l.ContactID,
			Subject:   draft.Subject,
			Body:      draft.Body,
		})
		if err != nil {
			log.Printf("drafter: store draft lead %d: %v", l.LeadID, err)
			continue
		}

		log.Printf("drafter: drafted email %d — %s @ %s → %s", emailID, l.Title, l.Company, l.ContactEmail)
		drafted++
	}

	return drafted, nil
}

// generateDraft calls the LLM to produce a draft and runs one critique pass.
func generateDraft(ctx context.Context, cfg *config.Config, resume resumeProfile, l store.LeadForDrafting) (*Draft, error) {
	// Trim JD to avoid burning too many tokens
	jd := l.JDText
	if len(jd) > 600 {
		jd = jd[:600]
	}

	// Parse score reasons from JSON
	reasonsSummary := parseReasons(l.ReasonsJSON)

	// Recent experience (last 2 roles)
	expParts := make([]string, 0, 2)
	for i, e := range resume.Experience {
		if i >= 2 {
			break
		}
		expParts = append(expParts, fmt.Sprintf("%s at %s", e.Title, e.Company))
	}
	expSummary := strings.Join(expParts, "; ")

	// Highlights (first 2)
	highlights := resume.ProofOfWorkHighlights
	if len(highlights) > 2 {
		highlights = highlights[:2]
	}

	prompt := fmt.Sprintf(`Write a short cold email from %s to %s (%s) at %s.

COLD EMAIL PHILOSOPHY:
- The job posting for "%s" is a company-discovery signal, not just a role match
- Email because %s is an interesting company, not just because of this specific role
- Be specific about ONE thing that stands out about this company (from JD context below)
- DO NOT say "I saw your job posting" as the opener — lead with the company angle

CANDIDATE PROFILE:
Name: %s
Skills: %s
Recent experience: %s
Proof-of-work: %s

COMPANY CONTEXT:
Company: %s
Role they're hiring for: %s
Why they scored well: %s
JD excerpt: %s

RULES:
- Subject: under 45 chars, personal, not salesy (no "opportunity", "exciting", "synergy")
- Body: under 130 words, plain text, no bullet points
- NO openers like "I hope this finds you well" or "My name is"
- End with ONE low-friction ask: "15-minute chat?" not "Would you review my resume?"
- Sign off with just the first name

Return ONLY valid JSON: {"subject": "<string>", "body": "<string>"}`,
		resume.Name, l.ContactName, l.ContactRole, l.Company,
		l.Title,
		l.Company,
		resume.Name,
		strings.Join(resume.Skills, ", "),
		expSummary,
		strings.Join(highlights, " | "),
		l.Company, l.Title, reasonsSummary, jd,
	)

	raw, err := llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, prompt, nil)
	if err != nil {
		return nil, fmt.Errorf("LLM draft: %w", err)
	}

	var draft struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal(raw, &draft); err != nil {
		return nil, fmt.Errorf("parse draft JSON: %w (raw: %.200s)", err, string(raw))
	}
	if draft.Subject == "" || draft.Body == "" {
		return nil, fmt.Errorf("LLM returned empty subject or body")
	}

	// Critique pass — one round of self-improvement
	critiquePrompt := fmt.Sprintf(`Review this cold email and return a tighter version.

Make it:
1. More specific — replace any generic phrases with concrete details about %s
2. Shorter — target under 110 words
3. More human — remove any business-speak or clichés

Current email:
Subject: %s
---
%s
---

Return ONLY valid JSON: {"subject": "<string>", "body": "<string>"}`,
		l.Company, draft.Subject, draft.Body)

	raw2, err := llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, critiquePrompt, nil)
	if err != nil {
		log.Printf("drafter: critique pass failed for lead %d: %v — using original", l.LeadID, err)
		// Use original draft if critique fails
	} else {
		var improved struct {
			Subject string `json:"subject"`
			Body    string `json:"body"`
		}
		if err := json.Unmarshal(raw2, &improved); err == nil && improved.Subject != "" && improved.Body != "" {
			draft.Subject = improved.Subject
			draft.Body = improved.Body
		}
	}

	return &Draft{
		LeadID:       l.LeadID,
		ContactID:    l.ContactID,
		ContactEmail: l.ContactEmail,
		Subject:      draft.Subject,
		Body:         draft.Body,
	}, nil
}

// parseReasons extracts the positive reasons from a reasons_json blob.
// reasons_json is {"reasons": [...], "red_flags": [...]}.
func parseReasons(raw json.RawMessage) string {
	var r struct {
		Reasons []string `json:"reasons"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Reasons) == 0 {
		return "strong technical match"
	}
	if len(r.Reasons) > 2 {
		r.Reasons = r.Reasons[:2]
	}
	return strings.Join(r.Reasons, "; ")
}
