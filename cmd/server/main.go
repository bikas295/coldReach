package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/bboro/sidedoor/internal/config"
	"github.com/bboro/sidedoor/internal/discovery"
	"github.com/bboro/sidedoor/internal/gmail"
	"github.com/bboro/sidedoor/internal/llm"
	"github.com/bboro/sidedoor/internal/scoring"
	"github.com/bboro/sidedoor/internal/store"
)

func main() {
	cfg := config.Load()
	log.Println("server: ok")

	// Open DB pool (best-effort; server still starts if DB is unreachable at boot)
	pool, err := store.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Printf("server: db connection failed: %v (continuing without DB)", err)
	} else {
		defer pool.Close()
		log.Println("server: db connected")
	}

	if cfg.TelegramBotToken == "" {
		log.Fatal("server: TELEGRAM_BOT_TOKEN is required")
	}

	bot, err := tgbotapi.NewBotAPI(cfg.TelegramBotToken)
	if err != nil {
		log.Fatalf("server: telegram init failed: %v", err)
	}
	bot.Debug = false
	log.Printf("server: telegram bot authorised as @%s", bot.Self.UserName)

	allowedChatID, _ := strconv.ParseInt(cfg.TelegramChatID, 10, 64)

	u := tgbotapi.NewUpdate(0)
	u.Timeout = 60
	updates := bot.GetUpdatesChan(u)

	queries := store.New(pool)

	for update := range updates {
		ctx := context.Background()

		// Handle inline keyboard button presses
		if update.CallbackQuery != nil {
			cb := update.CallbackQuery
			if cb.Message.Chat.ID != allowedChatID {
				continue
			}
			handleCallback(ctx, bot, cb, cfg, queries)
			continue
		}

		if update.Message == nil {
			continue
		}
		msg := update.Message

		// Guard: only respond to the configured chat
		if msg.Chat.ID != allowedChatID {
			log.Printf("server: ignoring message from chat %d", msg.Chat.ID)
			continue
		}

		switch {
		case msg.Text == "/start":
			handleStart(ctx, bot, msg, queries)

		case msg.Text == "/priorities":
			handlePriorities(ctx, bot, msg, queries)

		case msg.Text == "/queue":
			handleQueue(ctx, bot, msg, queries)

		case strings.HasPrefix(msg.Text, "/add "):
			handleAdd(ctx, bot, msg, cfg, queries)

		case msg.Text == "/settings":
			handleSettings(ctx, bot, msg, cfg, queries)

		case strings.HasPrefix(msg.Text, "/settings "):
			handleSettingsUpdate(ctx, bot, msg, cfg, queries)

		default:
			handleChat(ctx, bot, msg, cfg, queries)
		}
	}
}

func handleStart(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, q *store.Queries) {
	p, err := q.GetProfile(ctx)
	if err != nil {
		reply(bot, msg.Chat.ID, "No profile found. Run `pipeline ingest-resume <path>` first.")
		return
	}

	text := fmt.Sprintf("*Profile loaded*\n\nNarrative:\n%s\n\nPriorities: %s",
		escapeMarkdown(p.Narrative.String),
		escapeMarkdown(fmt.Sprintf("%v", p.PrioritiesRanked)),
	)
	reply(bot, msg.Chat.ID, text)
}

func handlePriorities(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, q *store.Queries) {
	text := "Rank these priorities by replying with comma-separated numbers (e.g. `1,3,2,5,4,6`):\n\n" +
		"1. Compensation\n2. Equity\n3. Learning\n4. Mission\n5. Team\n6. Brand"
	reply(bot, msg.Chat.ID, text)
}

func handleChat(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, cfg *config.Config, q *store.Queries) {
	// Check if this is a priority ranking reply (digits and commas only)
	if isPriorityRanking(msg.Text) {
		storePriorities(ctx, bot, msg, q)
		return
	}

	// Chat refinement via Gemini
	p, err := q.GetProfile(ctx)
	if err != nil {
		reply(bot, msg.Chat.ID, "No profile found yet — ingest a resume first.")
		return
	}

	systemPrompt := fmt.Sprintf(`You are a career coach assistant. Current profile:
Narrative: %s
Priorities: %v

The user said: %s

Update the profile narrative and priorities based on this message.
Return strict JSON with fields: {"narrative": string, "priorities_ranked": [string,...], "changes_summary": string}`,
		p.Narrative.String,
		p.PrioritiesRanked,
		msg.Text,
	)

	result, err := llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, systemPrompt, nil)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("LLM error: %v", err))
		return
	}

	// Upsert refined profile
	if err := q.UpsertProfileNarrative(ctx, store.UpsertProfileNarrativeParams{
		Narrative:        store.TextFromString(string(result)),
		PrioritiesRanked: result,
	}); err != nil {
		log.Printf("server: upsert profile failed: %v", err)
	}

	reply(bot, msg.Chat.ID, fmt.Sprintf("Profile updated:\n```\n%s\n```", string(result)))
}

func isPriorityRanking(text string) bool {
	text = strings.TrimSpace(text)
	for _, c := range text {
		if c != ',' && (c < '0' || c > '9') {
			return false
		}
	}
	return strings.Contains(text, ",")
}

func storePriorities(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, q *store.Queries) {
	labels := []string{"comp", "equity", "learning", "mission", "team", "brand"}
	parts := strings.Split(msg.Text, ",")
	ranked := make([]string, 0, len(parts))
	for _, p := range parts {
		idx, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || idx < 1 || idx > len(labels) {
			reply(bot, msg.Chat.ID, "Invalid ranking. Use numbers 1-6 separated by commas.")
			return
		}
		ranked = append(ranked, labels[idx-1])
	}

	prioritiesJSON := []byte(fmt.Sprintf(`["%s"]`, strings.Join(ranked, `","`)))
	if err := q.UpsertProfilePriorities(ctx, prioritiesJSON); err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to save priorities: %v", err))
		return
	}
	reply(bot, msg.Chat.ID, fmt.Sprintf("Priorities saved: %s", strings.Join(ranked, " > ")))
}

func reply(bot *tgbotapi.BotAPI, chatID int64, text string) {
	m := tgbotapi.NewMessage(chatID, text)
	m.ParseMode = tgbotapi.ModeMarkdown
	if _, err := bot.Send(m); err != nil {
		log.Printf("server: telegram send failed: %v", err)
	}
}

func escapeMarkdown(s string) string {
	replacer := strings.NewReplacer(
		"_", "\\_",
		"*", "\\*",
		"[", "\\[",
		"`", "\\`",
	)
	return replacer.Replace(s)
}

// handleSettings shows current settings.
func handleSettings(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, cfg *config.Config, q *store.Queries) {
	ranked := scoring.LoadPriorityOrder(ctx, q)

	var sb strings.Builder
	sb.WriteString("⚙️ *Settings*\n\n")
	sb.WriteString(fmt.Sprintf("*Daily send cap:* %d\n", cfg.DailyCap))
	sb.WriteString("*Priority ranking:*\n")
	for i, p := range ranked {
		sb.WriteString(fmt.Sprintf("  %d\\. %s\n", i+1, escapeMarkdown(p)))
	}
	sb.WriteString("\nCommands:\n")
	sb.WriteString("  `/queue`                  — review pending drafts\n")
	sb.WriteString("  `/settings cap <N>`       — set daily send cap\n")
	sb.WriteString("  `/settings priorities 3,1,2,6,4,5`  — reorder \\(use /priorities for guided flow\\)")

	reply(bot, msg.Chat.ID, sb.String())
}

// handleSettingsUpdate parses /settings cap N or /settings priorities X,Y,Z.
func handleSettingsUpdate(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, cfg *config.Config, q *store.Queries) {
	args := strings.TrimPrefix(msg.Text, "/settings ")
	args = strings.TrimSpace(args)

	switch {
	case strings.HasPrefix(args, "cap "):
		capStr := strings.TrimSpace(strings.TrimPrefix(args, "cap "))
		n, err := strconv.Atoi(capStr)
		if err != nil || n <= 0 {
			reply(bot, msg.Chat.ID, "Usage: /settings cap <positive number>")
			return
		}
		if err := q.SetSetting(ctx, "DAILY_CAP", capStr); err != nil {
			reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to save cap: %v", err))
			return
		}
		reply(bot, msg.Chat.ID, fmt.Sprintf("Daily send cap set to *%d*", n))

	case strings.HasPrefix(args, "priorities "):
		rankStr := strings.TrimSpace(strings.TrimPrefix(args, "priorities "))
		labels := []string{"comp", "equity", "learning", "mission", "team", "brand"}
		parts := strings.Split(rankStr, ",")
		if len(parts) != len(labels) {
			reply(bot, msg.Chat.ID, fmt.Sprintf("Need exactly %d numbers. Example: /settings priorities 3,1,2,6,4,5", len(labels)))
			return
		}
		ranked := make([]string, 0, len(parts))
		for _, p := range parts {
			idx, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil || idx < 1 || idx > len(labels) {
				reply(bot, msg.Chat.ID, fmt.Sprintf("Invalid index %q. Use numbers 1-%d.", p, len(labels)))
				return
			}
			ranked = append(ranked, labels[idx-1])
		}
		if err := scoring.SavePriorityOrder(ctx, q, ranked); err != nil {
			reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to save priorities: %v", err))
			return
		}
		reply(bot, msg.Chat.ID, fmt.Sprintf("Priorities saved: %s", strings.Join(ranked, " > ")))

	default:
		reply(bot, msg.Chat.ID, "Unknown setting. Use `/settings cap <N>` or `/settings priorities <order>`.")
	}
}

// handleQueue shows the next pending draft with Approve / Skip inline buttons.
func handleQueue(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, q *store.Queries) {
	drafts, err := q.ListPendingDrafts(ctx)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("DB error: %v", err))
		return
	}
	if len(drafts) == 0 {
		reply(bot, msg.Chat.ID, "No pending drafts. Run `pipeline draft` first.")
		return
	}

	reply(bot, msg.Chat.ID, fmt.Sprintf("*%d draft(s) pending.* Showing first:", len(drafts)))
	sendDraftForReview(bot, msg.Chat.ID, drafts[0])
}

// sendDraftForReview sends a single draft with Approve/Skip inline buttons.
func sendDraftForReview(bot *tgbotapi.BotAPI, chatID int64, d store.PendingDraft) {
	text := fmt.Sprintf(
		"*%.1f* · %s @ %s\nTo: %s \\<%s\\>\n\n*Subject:* %s\n\n%s",
		d.FitScore,
		escapeMarkdown(d.Title),
		escapeMarkdown(d.Company),
		escapeMarkdown(d.ContactName),
		escapeMarkdown(d.ContactEmail),
		escapeMarkdown(d.Subject),
		escapeMarkdown(d.Body),
	)

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("✅ Send", fmt.Sprintf("approve:%d", d.EmailID)),
			tgbotapi.NewInlineKeyboardButtonData("❌ Skip", fmt.Sprintf("skip:%d", d.EmailID)),
		),
	)

	m := tgbotapi.NewMessage(chatID, text)
	m.ParseMode = tgbotapi.ModeMarkdown
	m.ReplyMarkup = keyboard
	if _, err := bot.Send(m); err != nil {
		log.Printf("server: sendDraftForReview: %v", err)
	}
}

// handleCallback handles Approve/Skip button presses.
func handleCallback(ctx context.Context, bot *tgbotapi.BotAPI, cb *tgbotapi.CallbackQuery, cfg *config.Config, q *store.Queries) {
	// Ack the callback immediately so Telegram stops the spinner
	ack := tgbotapi.NewCallback(cb.ID, "")
	bot.Request(ack) //nolint

	data := cb.Data
	chatID := cb.Message.Chat.ID

	var action, idStr string
	if parts := strings.SplitN(data, ":", 2); len(parts) == 2 {
		action, idStr = parts[0], parts[1]
	}

	emailID, err := strconv.Atoi(idStr)
	if err != nil {
		reply(bot, chatID, "Invalid callback data.")
		return
	}

	switch action {
	case "approve":
		draft, err := q.GetPendingDraftByID(ctx, emailID)
		if err != nil {
			reply(bot, chatID, fmt.Sprintf("Error fetching draft: %v", err))
			return
		}

		// If Gmail is configured, send immediately; otherwise just mark approved.
		if cfg.GmailAddress != "" && cfg.GmailAppPassword != "" {
			if err := gmail.SendEmail(cfg.GmailAddress, cfg.GmailAppPassword,
				draft.ContactEmail, draft.Subject, draft.Body); err != nil {
				reply(bot, chatID, fmt.Sprintf("Send failed: %v\n\nDraft marked approved — run `pipeline send` when fixed.", err))
				q.SetEmailStatus(ctx, emailID, "approved")
				return
			}
			q.MarkEmailSent(ctx, emailID, "", "")
			q.UpdateLeadStatus(ctx, draft.LeadID, "sent")
			lid := draft.LeadID
			payload, _ := json.Marshal(map[string]string{"to": draft.ContactEmail})
			q.InsertEvent(ctx, store.InsertEventParams{
				LeadID:      &lid,
				Type:        "sent",
				PayloadJSON: json.RawMessage(payload),
			})
			reply(bot, chatID, fmt.Sprintf("Sent to *%s* \\<%s\\>", escapeMarkdown(draft.ContactName), escapeMarkdown(draft.ContactEmail)))
		} else {
			q.SetEmailStatus(ctx, emailID, "approved")
			reply(bot, chatID, "Approved. Run `pipeline send` to deliver.")
		}

		// Show the next draft automatically
		showNextDraft(ctx, bot, chatID, q)

	case "skip":
		q.SetEmailStatus(ctx, emailID, "skipped")
		reply(bot, chatID, "Skipped.")
		showNextDraft(ctx, bot, chatID, q)

	default:
		reply(bot, chatID, "Unknown action.")
	}
}

// showNextDraft fetches and displays the next pending draft, or says the queue is empty.
func showNextDraft(ctx context.Context, bot *tgbotapi.BotAPI, chatID int64, q *store.Queries) {
	drafts, err := q.ListPendingDrafts(ctx)
	if err != nil || len(drafts) == 0 {
		reply(bot, chatID, "Queue empty — all drafts reviewed!")
		return
	}
	reply(bot, chatID, fmt.Sprintf("*%d remaining.* Next:", len(drafts)))
	sendDraftForReview(bot, chatID, drafts[0])
}

// handleAdd handles the /add <url> command by fetching the URL, extracting job details via LLM,
// deduplicating, and storing the lead.
func handleAdd(ctx context.Context, bot *tgbotapi.BotAPI, msg *tgbotapi.Message, cfg *config.Config, q *store.Queries) {
	// Extract URL from message (everything after "/add ")
	rawURL := strings.TrimSpace(strings.TrimPrefix(msg.Text, "/add "))
	if rawURL == "" {
		reply(bot, msg.Chat.ID, "Usage: /add <job-url>")
		return
	}

	// Fetch the URL with a 10-second timeout
	httpClient := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Invalid URL: %v", err))
		return
	}
	req.Header.Set("User-Agent", "sidedoor/1.0")

	resp, err := httpClient.Do(req)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to fetch URL: %v", err))
		return
	}
	defer resp.Body.Close()

	// Read up to 100KB
	limitReader := io.LimitReader(resp.Body, 100*1024)
	pageBody, err := io.ReadAll(limitReader)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to read page: %v", err))
		return
	}

	// Ask Gemini to extract job details
	prompt := fmt.Sprintf(`Extract job posting details from the following page content.
Return ONLY a JSON object with these exact fields:
{"company": string, "domain": string, "title": string, "jd_text": string, "posted_at": string|null}

- domain: the company's primary website domain (e.g. "stripe.com")
- posted_at: ISO 8601 date string if found, null otherwise
- jd_text: the main job description text

Page content:
%s`, string(pageBody))

	rawJSON, err := llm.Generate(ctx, cfg.GeminiAPIKey, cfg.GroqAPIKey, prompt, nil)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("LLM extraction failed: %v", err))
		return
	}

	// Parse the extracted fields
	var extracted struct {
		Company  string  `json:"company"`
		Domain   string  `json:"domain"`
		Title    string  `json:"title"`
		JDText   string  `json:"jd_text"`
		PostedAt *string `json:"posted_at"`
	}
	if err := json.Unmarshal(rawJSON, &extracted); err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to parse LLM response: %v", err))
		return
	}

	if extracted.Title == "" || extracted.Company == "" {
		reply(bot, msg.Chat.ID, "Could not extract job title or company from the page.")
		return
	}

	// Dedup check
	hash := discovery.DedupHash(extracted.Company, extracted.Title)
	exists, err := q.DedupHashExists(ctx, hash)
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("DB error: %v", err))
		return
	}
	if exists {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Already tracked: *%s* @ *%s*",
			escapeMarkdown(extracted.Title), escapeMarkdown(extracted.Company)))
		return
	}

	// Upsert company
	domain := extracted.Domain
	if domain == "" {
		domain = extracted.Company + ".com"
	}
	source := "manual"
	companyID, err := q.UpsertCompany(ctx, store.UpsertCompanyParams{
		Name:   extracted.Company,
		Domain: domain,
		Source: &source,
	})
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to upsert company: %v", err))
		return
	}

	// Insert lead
	url := rawURL
	jdText := extracted.JDText
	leadSource := "manual"
	leadID, err := q.InsertLead(ctx, store.InsertLeadParams{
		CompanyID: &companyID,
		Title:     extracted.Title,
		URL:       &url,
		JDText:    &jdText,
		Source:    &leadSource,
		DedupHash: hash,
	})
	if err != nil {
		reply(bot, msg.Chat.ID, fmt.Sprintf("Failed to store lead: %v", err))
		return
	}

	// Insert sourced event
	payload, _ := json.Marshal(map[string]string{
		"source": "manual",
		"url":    rawURL,
	})
	if err := q.InsertEvent(ctx, store.InsertEventParams{
		LeadID:      &leadID,
		Type:        "sourced",
		PayloadJSON: json.RawMessage(payload),
	}); err != nil {
		log.Printf("server: insert event for manual lead %d: %v", leadID, err)
	}

	reply(bot, msg.Chat.ID, fmt.Sprintf("✅ Added: *%s* @ *%s*",
		escapeMarkdown(extracted.Title), escapeMarkdown(extracted.Company)))
}
