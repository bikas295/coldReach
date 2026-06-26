package scoring

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/bboro/sidedoor/internal/config"
	"github.com/bboro/sidedoor/internal/llm"
	"github.com/bboro/sidedoor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

const batchSize = 15
const batchSleepSeconds = 22 // ~4200 tokens/batch at 12k TPM → need ≥21s between batches
const retrySleetSeconds = 30

// scoreResult is the per-lead object returned by Gemini.
type scoreResult struct {
	LeadID    int                `json:"lead_id"`
	FitScore  float64            `json:"fit_score"`
	SubScores map[string]float64 `json:"subscores"`
	Reasons   []string           `json:"reasons"`
	RedFlags  []string           `json:"red_flags"`
}

// resumeProfile is the subset of resume_json we need for the prompt.
type resumeProfile struct {
	Name                 string   `json:"name"`
	Skills               []string `json:"skills"`
	ProofOfWorkHighlights []string `json:"proof_of_work_highlights"`
	Experience           []struct {
		Company string `json:"company"`
		Title   string `json:"title"`
		Dates   string `json:"dates"`
	} `json:"experience"`
}

// parseInt parses a trimmed integer from a settings string value.
func parseInt(s string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(s))
}

// RunScoring hard-filters all unscored leads, then Gemini-scores survivors in
// batches of 15. Stores results in `scores` table, updates lead status.
// Returns (scored count, skipped by filter count, error).
func RunScoring(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (int, int, error) {
	q := store.New(pool)

	// 1. Load profile
	profile, err := q.GetProfile(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("no profile found — run ingest-resume first")
	}

	var resume resumeProfile
	if err := json.Unmarshal(profile.ResumeJSON, &resume); err != nil {
		return 0, 0, fmt.Errorf("scoring: parse resume JSON: %w", err)
	}

	// 2. Load priority order, weights, and experience preference
	ranked := LoadPriorityOrder(ctx, q)
	weights := WeightsFromRanking(ranked)

	maxExpYears := 0
	if v, err := q.GetSetting(ctx, "max_exp_years"); err == nil {
		if n, err2 := parseInt(v); err2 == nil {
			maxExpYears = n
		}
	}

	leadTTLDays := 30
	if v, err := q.GetSetting(ctx, "lead_ttl_days"); err == nil {
		if n, err2 := parseInt(v); err2 == nil && n > 0 {
			leadTTLDays = n
		}
	}

	// 2b. Archive stale uncontacted leads before scoring
	archived, err := q.ArchiveStaleLeads(ctx, leadTTLDays)
	if err != nil {
		log.Printf("scoring: ArchiveStaleLeads: %v (continuing)", err)
	} else if archived > 0 {
		log.Printf("scoring: archived %d stale leads (>%d days old, never contacted)", archived, leadTTLDays)
	}

	// 3. List unscored leads (status='sourced', limit 500)
	leads, err := q.ListUnscoredLeads(ctx, 500)
	if err != nil {
		return 0, 0, fmt.Errorf("scoring: ListUnscoredLeads: %w", err)
	}

	// 4. Hard-filter (with experience awareness)
	var passing []store.ScoredLead
	var filtered []store.ScoredLead
	overExpCount := 0
	for _, l := range leads {
		result := HardFilterWithExp(l.Title, l.JDText, l.PostedAt, maxExpYears)
		if !result.Pass {
			filtered = append(filtered, l)
		} else {
			passing = append(passing, l)
			if result.ExperienceFlag == "over_experience" {
				overExpCount++
			}
		}
	}
	if overExpCount > 0 {
		log.Printf("scoring: note: %d leads are over preferred experience (%d yrs) — still scoring as cold-email signals", overExpCount, maxExpYears)
	}

	// 5. Log counts
	log.Printf("scoring: %d leads pass hard filter out of %d (%d skipped)",
		len(passing), len(leads), len(filtered))

	// 8. Mark filtered leads
	for _, l := range filtered {
		if err := q.UpdateLeadStatus(ctx, l.ID, "filtered"); err != nil {
			log.Printf("scoring: UpdateLeadStatus filtered lead %d: %v", l.ID, err)
		}
		lid := l.ID
		payload, _ := json.Marshal(map[string]string{"reason": "hard_filter"})
		_ = q.InsertEvent(ctx, store.InsertEventParams{
			LeadID:      &lid,
			Type:        "filtered",
			PayloadJSON: json.RawMessage(payload),
		})
	}

	// 6. Batch passing leads in groups of 15
	scored := 0
	for start := 0; start < len(passing); start += batchSize {
		end := start + batchSize
		if end > len(passing) {
			end = len(passing)
		}
		batch := passing[start:end]

		// 7a. Build prompt
		prompt := buildPrompt(resume, ranked, weights, batch)

		// 7b. Call Gemini (with retry + Groq fallback)
		raw, err := callWithFallback(ctx, cfg, prompt)
		if err != nil {
			log.Printf("scoring: batch %d-%d: all LLM attempts failed: %v — skipping batch", start, end-1, err)
			continue
		}

		// 7c. Parse JSON array response
		var results []scoreResult
		if err := json.Unmarshal(raw, &results); err != nil {
			log.Printf("scoring: batch %d-%d: JSON parse error: %v — skipping batch", start, end-1, err)
			continue
		}

		// 7d-f. Store results
		for _, r := range results {
			subJSON, _ := json.Marshal(r.SubScores)
			// Combine reasons and red_flags into reasons_json
			type reasonsAndFlags struct {
				Reasons  []string `json:"reasons"`
				RedFlags []string `json:"red_flags"`
			}
			reasonsJSON, _ := json.Marshal(reasonsAndFlags{
				Reasons:  r.Reasons,
				RedFlags: r.RedFlags,
			})

			if err := q.UpsertScore(ctx, store.UpsertScoreParams{
				LeadID:        r.LeadID,
				FitScore:      r.FitScore,
				SubScoresJSON: json.RawMessage(subJSON),
				ReasonsJSON:   json.RawMessage(reasonsJSON),
			}); err != nil {
				log.Printf("scoring: UpsertScore lead %d: %v", r.LeadID, err)
				continue
			}

			if err := q.UpdateLeadStatus(ctx, r.LeadID, "scored"); err != nil {
				log.Printf("scoring: UpdateLeadStatus lead %d: %v", r.LeadID, err)
			}

			lid := r.LeadID
			eventPayload, _ := json.Marshal(map[string]interface{}{
				"fit_score": r.FitScore,
				"source":    "gemini",
			})
			_ = q.InsertEvent(ctx, store.InsertEventParams{
				LeadID:      &lid,
				Type:        "scored",
				PayloadJSON: json.RawMessage(eventPayload),
			})

			scored++
		}

		// 7f. Sleep between batches
		if end < len(passing) {
			time.Sleep(batchSleepSeconds * time.Second)
		}
	}

	return scored, len(filtered), nil
}

// buildPrompt constructs the Gemini scoring prompt for a batch of leads.
func buildPrompt(resume resumeProfile, ranked []string, weights map[string]float64, batch []store.ScoredLead) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("You are scoring job leads for a software engineer named %s.\n\n", resume.Name))

	// Candidate profile
	sb.WriteString("CANDIDATE PROFILE:\n")
	sb.WriteString(fmt.Sprintf("Skills: %s\n", strings.Join(resume.Skills, ", ")))

	// Last 2 experience entries
	expEntries := resume.Experience
	if len(expEntries) > 2 {
		expEntries = expEntries[:2]
	}
	expParts := make([]string, 0, len(expEntries))
	for _, e := range expEntries {
		expParts = append(expParts, fmt.Sprintf("%s at %s (%s)", e.Title, e.Company, e.Dates))
	}
	sb.WriteString(fmt.Sprintf("Recent experience: %s\n", strings.Join(expParts, "; ")))

	// Highlights (max 3)
	highlights := resume.ProofOfWorkHighlights
	if len(highlights) > 3 {
		highlights = highlights[:3]
	}
	sb.WriteString(fmt.Sprintf("Proof-of-work highlights: %s\n\n", strings.Join(highlights, " | ")))

	// Priority weights
	sb.WriteString("PRIORITY WEIGHTS (higher = matters more to this candidate):\n")
	for _, label := range ranked {
		sb.WriteString(fmt.Sprintf("%s: %.3f\n", label, weights[label]))
	}
	sb.WriteString("\n")

	// Leads JSON
	type leadInput struct {
		ID      int    `json:"id"`
		Company string `json:"company"`
		Title   string `json:"title"`
		JD      string `json:"jd"`
	}
	leadsInput := make([]leadInput, 0, len(batch))
	for _, l := range batch {
		jd := l.JDText
		if len(jd) > 400 {
			jd = jd[:400]
		}
		leadsInput = append(leadsInput, leadInput{
			ID:      l.ID,
			Company: l.Company,
			Title:   l.Title,
			JD:      jd,
		})
	}
	leadsJSON, _ := json.Marshal(leadsInput)

	sb.WriteString("LEADS (score each one):\n")
	sb.WriteString(string(leadsJSON))
	sb.WriteString("\n\n")

	// Instructions
	sb.WriteString(`Return a JSON array — one object per lead, in the same order:
[{
  "lead_id": <same id as input>,
  "fit_score": <float 0-10, weighted composite>,
  "subscores": {"comp": <0-10>, "equity": <0-10>, "learning": <0-10>, "mission": <0-10>, "team": <0-10>, "brand": <0-10>},
  "reasons": ["<2-3 specific positive reasons>"],
  "red_flags": ["<0-2 concerns, or empty array>"]
}]

Rules:
- fit_score = weighted average of subscores using the weights above
- Where data is missing (e.g. comp not listed), estimate and flag it
- Be critical: a score of 7+ means genuinely strong fit
- Return ONLY the JSON array, no markdown, no explanation`)

	return sb.String()
}

// callWithFallback delegates to llm.Generate which tries Gemini then Groq.
func callWithFallback(ctx context.Context, cfg *config.Config, prompt string) (json.RawMessage, error) {
	return llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, prompt, nil)
}
