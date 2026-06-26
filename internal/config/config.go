package config

import (
	"log"
	"os"
	"strconv"

	"github.com/joho/godotenv"
)

// Config holds all application configuration loaded from environment variables.
type Config struct {
	DatabaseURL       string
	TelegramBotToken  string
	TelegramChatID    string
	GeminiAPIKey      string
	GroqAPIKey        string // optional
	HunterAPIKey      string // optional — Hunter.io for contact resolution
	ApolloAPIKey      string // optional — Apollo.io for contact resolution
	GitHubToken       string // optional — raises GitHub API limit 60→5000 req/hr
	GmailAddress      string // Gmail address to send from
	GmailAppPassword  string // 16-char App Password (not your Google password)
	DailyCap          int
}

// Load reads .env (if present) then os.Getenv for each field.
func Load() *Config {
	if err := godotenv.Load(); err != nil {
		// .env is optional — silence the error in production
		log.Println("config: no .env file found, reading from environment")
	}

	dailyCap := 10
	if v := os.Getenv("DAILY_CAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			dailyCap = n
		}
	}

	return &Config{
		DatabaseURL:      mustEnv("DATABASE_URL"),
		TelegramBotToken: mustEnv("TELEGRAM_BOT_TOKEN"),
		TelegramChatID:   mustEnv("TELEGRAM_CHAT_ID"),
		GeminiAPIKey:     mustEnv("GEMINI_API_KEY"),
		GroqAPIKey:       os.Getenv("GROQ_API_KEY"),    // optional
		HunterAPIKey:     os.Getenv("HUNTER_API_KEY"),  // optional
		ApolloAPIKey:     os.Getenv("APOLLO_API_KEY"),  // optional
		GitHubToken:      os.Getenv("GITHUB_TOKEN"),      // optional
		GmailAddress:     os.Getenv("GMAIL_ADDRESS"),    // optional
		GmailAppPassword: os.Getenv("GMAIL_APP_PASSWORD"), // optional
		DailyCap:         dailyCap,
	}
}

// mustEnv returns the value of an env var and logs a warning if it's missing.
// It does NOT fatal so the binary can still boot for migration-only runs.
func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Printf("config: warning: %s is not set", key)
	}
	return v
}
