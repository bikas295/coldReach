package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/bboro/sidedoor/internal/config"
	"github.com/bboro/sidedoor/internal/contact"
	"github.com/bboro/sidedoor/internal/discovery"
	"github.com/bboro/sidedoor/internal/drafter"
	"github.com/bboro/sidedoor/internal/gmail"
	"github.com/bboro/sidedoor/internal/llm"
	"github.com/bboro/sidedoor/internal/scoring"
	"github.com/bboro/sidedoor/internal/store"
)

func main() {
	cfg := config.Load()
	log.Println("pipeline: ok")

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	switch os.Args[1] {
	case "ingest-resume":
		if len(os.Args) < 3 {
			log.Fatal("usage: pipeline ingest-resume <path.pdf>")
		}
		runIngestResume(cfg, os.Args[2])
	case "discover":
		runDiscover(cfg)
	case "score":
		runScore(cfg)
	case "top":
		n := 20
		if len(os.Args) >= 3 {
			if v, err := strconv.Atoi(os.Args[2]); err == nil && v > 0 {
				n = v
			}
		}
		runTop(cfg, n)
	case "contacts":
		n := 30
		if len(os.Args) >= 3 {
			if v, err := strconv.Atoi(os.Args[2]); err == nil && v > 0 {
				n = v
			}
		}
		runContacts(cfg, n)
	case "draft":
		n := 20
		if len(os.Args) >= 3 {
			if v, err := strconv.Atoi(os.Args[2]); err == nil && v > 0 {
				n = v
			}
		}
		runDraft(cfg, n)
	case "send":
		runSend(cfg)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Usage: pipeline <subcommand> [args]")
	fmt.Println()
	fmt.Println("Subcommands:")
	fmt.Println("  ingest-resume <path.pdf>   Parse PDF resume and upsert into profile table")
	fmt.Println("  discover                   Run all discovery sources and store new leads")
	fmt.Println("  score                      Hard-filter and LLM-score all pending leads")
	fmt.Println("  top [N]                    Print top N scored leads (default: 20)")
	fmt.Println("  contacts [N]               Resolve contacts for top N companies (default: 30)")
	fmt.Println("  draft [N]                  Draft cold emails for top N leads (default: 20)")
	fmt.Println("  send                       Send approved emails via Gmail (up to daily cap)")
}

// runScore opens the DB, runs the scoring engine, and prints a summary.
func runScore(cfg *config.Config) {
	ctx := context.Background()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("score: db connect failed: %v", err)
	}
	defer pool.Close()

	scored, filtered, err := scoring.RunScoring(ctx, cfg, pool)
	if err != nil {
		log.Fatalf("score: %v", err)
	}

	fmt.Printf("\n=== Scoring Complete ===\n")
	fmt.Printf("Scored:   %d leads\n", scored)
	fmt.Printf("Filtered: %d leads (hard filter)\n", filtered)
	fmt.Println("=======================")
}

// runTop prints the top N scored leads ordered by fit_score descending.
func runTop(cfg *config.Config, n int) {
	ctx := context.Background()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("top: db connect failed: %v", err)
	}
	defer pool.Close()

	q := store.New(pool)
	leads, err := q.ListTopScoredLeads(ctx, 0, n)
	if err != nil {
		log.Fatalf("top: %v", err)
	}

	if len(leads) == 0 {
		fmt.Println("No scored leads found. Run `pipeline score` first.")
		return
	}

	for i, l := range leads {
		fmt.Printf("#%-3d %.1f  %-30s @ %-20s %s\n",
			i+1, l.FitScore,
			truncate(l.Title, 30),
			truncate(l.Company, 20),
			l.URL,
		)
	}
}

// runContacts resolves contacts for the top N companies by fit_score.
func runContacts(cfg *config.Config, n int) {
	ctx := context.Background()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("contacts: db connect failed: %v", err)
	}
	defer pool.Close()

	contactCfg := contact.Config{
		HunterAPIKey: cfg.HunterAPIKey,
		ApolloAPIKey: cfg.ApolloAPIKey,
		GitHubToken:  cfg.GitHubToken,
	}

	if contactCfg.HunterAPIKey == "" && contactCfg.ApolloAPIKey == "" {
		log.Println("contacts: note: no HUNTER_API_KEY or APOLLO_API_KEY set — GitHub commits + MX check only")
	}

	results, err := contact.RunContactResolution(ctx, contactCfg, pool, n)
	if err != nil {
		log.Fatalf("contacts: %v", err)
	}

	fmt.Printf("\n=== Contact Resolution ===\n")
	found, skipped := 0, 0
	for _, r := range results {
		if r.Skipped {
			skipped++
			fmt.Printf("  %-28s — skipped (%s)\n", truncate(r.CompanyName, 28), r.SkipReason)
			continue
		}
		if len(r.Contacts) == 0 {
			skipped++
			fmt.Printf("  %-28s — no contacts found\n", truncate(r.CompanyName, 28))
			continue
		}
		found += len(r.Contacts)
		for i, c := range r.Contacts {
			if i == 0 {
				fmt.Printf("  %-28s — %s <%s> [%s]\n",
					truncate(r.CompanyName, 28), c.Role, c.Email, c.FoundVia)
			} else {
				fmt.Printf("  %-28s   %s <%s> [%s]\n",
					"", c.Role, c.Email, c.FoundVia)
			}
		}
	}
	fmt.Printf("\nContacts stored: %d  |  Companies skipped: %d\n", found, skipped)
	fmt.Println("==========================")
}

// runDraft generates LLM cold-email drafts for the top N leads that have contacts.
func runDraft(cfg *config.Config, n int) {
	ctx := context.Background()
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("draft: db connect: %v", err)
	}
	defer pool.Close()

	drafted, err := drafter.RunDrafter(ctx, cfg, pool, n)
	if err != nil {
		log.Fatalf("draft: %v", err)
	}

	fmt.Printf("\n=== Draft Complete ===\n")
	fmt.Printf("Drafts created: %d\n", drafted)
	fmt.Println("Review them in Telegram with /queue")
	fmt.Println("=====================")
}

// runSend sends all approved emails via Gmail SMTP, up to cfg.DailyCap.
func runSend(cfg *config.Config) {
	if cfg.GmailAddress == "" || cfg.GmailAppPassword == "" {
		log.Fatal("send: set GMAIL_ADDRESS and GMAIL_APP_PASSWORD in .env\n" +
			"  (get App Password at myaccount.google.com/apppasswords)")
	}

	ctx := context.Background()
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("send: db connect: %v", err)
	}
	defer pool.Close()

	q := store.New(pool)
	approved, err := q.ListApprovedEmails(ctx, cfg.DailyCap)
	if err != nil {
		log.Fatalf("send: list approved: %v", err)
	}

	if len(approved) == 0 {
		fmt.Println("No approved emails to send. Approve drafts in Telegram with /queue.")
		return
	}

	sent, failed := 0, 0
	for _, e := range approved {
		log.Printf("send: → %s (%s) subject=%q", e.ContactEmail, e.Company, e.Subject)
		if err := gmail.SendEmail(cfg.GmailAddress, cfg.GmailAppPassword, e.ContactEmail, e.Subject, e.Body); err != nil {
			log.Printf("send: FAILED email %d to %s: %v", e.EmailID, e.ContactEmail, err)
			failed++
			continue
		}
		if err := q.MarkEmailSent(ctx, e.EmailID, "", ""); err != nil {
			log.Printf("send: MarkEmailSent %d: %v", e.EmailID, err)
		}
		if err := q.UpdateLeadStatus(ctx, e.LeadID, "sent"); err != nil {
			log.Printf("send: UpdateLeadStatus %d: %v", e.LeadID, err)
		}
		lid := e.LeadID
		payload, _ := json.Marshal(map[string]string{"to": e.ContactEmail})
		_ = q.InsertEvent(ctx, store.InsertEventParams{
			LeadID:      &lid,
			Type:        "sent",
			PayloadJSON: json.RawMessage(payload),
		})
		sent++
	}

	fmt.Printf("\n=== Send Complete ===\n")
	fmt.Printf("Sent:   %d\n", sent)
	fmt.Printf("Failed: %d\n", failed)
	fmt.Println("====================")
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

// runDiscover opens the DB, runs all discovery sources, and prints a summary.
func runDiscover(cfg *config.Config) {
	ctx := context.Background()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("discover: db connect failed: %v", err)
	}
	defer pool.Close()

	// Resolve watchlist path relative to CWD or use default
	watchlistPath := "data/watchlist.yaml"
	if len(os.Args) >= 3 {
		watchlistPath = os.Args[2]
	}

	newLeads, err := discovery.RunDiscovery(ctx, cfg, pool, watchlistPath)
	if err != nil {
		log.Fatalf("discover: %v", err)
	}

	fmt.Printf("\n=== Discovery Complete ===\n")
	fmt.Printf("New leads stored: %d\n", newLeads)
	fmt.Println("=========================")
}

// resumeSchema describes the expected JSON structure returned by Gemini.
type resumeSchema struct {
	Name      string   `json:"name"`
	Email     string   `json:"email"`
	Links     []string `json:"links"`
	Education []struct {
		Institution string `json:"institution"`
		Degree      string `json:"degree"`
		Dates       string `json:"dates"`
	} `json:"education"`
	Experience []struct {
		Company string   `json:"company"`
		Title   string   `json:"title"`
		Dates   string   `json:"dates"`
		Bullets []string `json:"bullets"`
	} `json:"experience"`
	Skills               []string `json:"skills"`
	ProofOfWorkHighlights []string `json:"proof_of_work_highlights"`
}

func runIngestResume(cfg *config.Config, pdfPath string) {
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil {
		log.Fatalf("ingest-resume: cannot read file %s: %v", pdfPath, err)
	}
	log.Printf("ingest-resume: read %d bytes from %s", len(pdfBytes), pdfPath)

	_ = base64.StdEncoding.EncodeToString(pdfBytes) // validate encode works

	prompt := `Extract the resume data from the provided PDF and return ONLY a strict JSON object with these exact fields:
{
  "name": string,
  "email": string,
  "links": [string],
  "education": [{"institution": string, "degree": string, "dates": string}],
  "experience": [{"company": string, "title": string, "dates": string, "bullets": [string]}],
  "skills": [string],
  "proof_of_work_highlights": [string]
}
Return no markdown, no explanation — only the JSON object.`

	ctx := context.Background()

	rawJSON, err := llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, prompt, pdfBytes)
	if err != nil {
		log.Fatalf("ingest-resume: gemini call failed: %v", err)
	}

	// Validate parse
	var schema resumeSchema
	if err := json.Unmarshal(rawJSON, &schema); err != nil {
		log.Fatalf("ingest-resume: JSON parse failed: %v\nraw: %s", err, string(rawJSON))
	}

	// Open DB and upsert
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("ingest-resume: db connect failed: %v", err)
	}
	defer pool.Close()

	q := store.New(pool)
	if err := q.UpsertProfileResume(ctx, rawJSON); err != nil {
		log.Fatalf("ingest-resume: db upsert failed: %v", err)
	}

	// Print summary
	fmt.Printf("\n=== Resume Ingested ===\n")
	fmt.Printf("Name:       %s\n", schema.Name)
	fmt.Printf("Email:      %s\n", schema.Email)
	fmt.Printf("Links:      %v\n", schema.Links)
	fmt.Printf("Experience: %d roles\n", len(schema.Experience))
	fmt.Printf("Skills:     %d listed\n", len(schema.Skills))
	fmt.Printf("Highlights: %d\n", len(schema.ProofOfWorkHighlights))
	fmt.Println("=======================")
}
