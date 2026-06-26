package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// Generate is the single entry point for all LLM calls in Sidedoor.
//
// Decision order:
//  1. If geminiKey is empty OR Gemini is hard-blocked (limit:0), skip straight to Groq.
//  2. Otherwise try Gemini; on transient 429 wait + retry once; on hard block skip immediately.
//  3. Fall through to Groq with PDF→text extraction if needed.
func Generate(ctx context.Context, geminiKey, groqKey, prompt string, pdfBytes []byte) (json.RawMessage, error) {
	if geminiKey != "" {
		result, err := GenerateJSON(ctx, geminiKey, prompt, pdfBytes)
		if err == nil {
			return result, nil
		}
		// Hard geo-block (limit:0) — don't waste time, go straight to Groq
		if !isHardBlocked(err) {
			log.Printf("llm: Gemini transient error: %v", err)
		}
		log.Printf("llm: Gemini unavailable — falling back to Groq")
	}

	if groqKey == "" {
		return nil, fmt.Errorf("llm: no working LLM configured (Gemini blocked, no Groq key)")
	}

	fullPrompt := prompt
	if pdfBytes != nil {
		text, pdfErr := ExtractPDFText(pdfBytes)
		if pdfErr != nil {
			return nil, fmt.Errorf("llm: pdf text extraction failed: %v", pdfErr)
		}
		fullPrompt = prompt + "\n\nDOCUMENT TEXT (extracted from PDF):\n" + text
	}

	return CallGroq(ctx, groqKey, fullPrompt)
}

// modelsToTry are attempted in order on 429/404. Free tier limits differ per model.
// gemini-2.0-flash-lite has the highest free RPD (1500/day vs 200 for flash).
var modelsToTry = []string{
	"gemini-2.0-flash",
	"gemini-2.0-flash-lite",
	"gemini-1.5-flash-8b",
}

func endpointFor(model string) string {
	return "https://generativelanguage.googleapis.com/v1beta/models/" + model + ":generateContent"
}

// geminiRequest is the JSON body sent to the Gemini REST API.
type geminiRequest struct {
	Contents         []geminiContent         `json:"contents"`
	GenerationConfig *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text       string            `json:"text,omitempty"`
	InlineData *geminiInlineData `json:"inline_data,omitempty"`
}

type geminiInlineData struct {
	MimeType string `json:"mime_type"`
	Data     string `json:"data"` // base64-encoded
}

type geminiGenerationConfig struct {
	ResponseMIMEType string `json:"responseMimeType,omitempty"`
}

// geminiResponse is the JSON body returned by the Gemini REST API.
type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	Error *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error,omitempty"`
}

// GenerateJSON sends a prompt (and optionally a PDF attachment) to Gemini
// and returns the model's response parsed as json.RawMessage.
// It tries each model in modelsToTry, respects Retry-After on 429, and
// retries once on bad JSON.
//
// Parameters:
//   - apiKey:   GEMINI_API_KEY
//   - prompt:   instruction text
//   - pdfBytes: raw PDF bytes; pass nil for text-only prompts
func GenerateJSON(ctx context.Context, apiKey string, prompt string, pdfBytes []byte) (json.RawMessage, error) {
	var lastErr error

	for _, model := range modelsToTry {
		raw, err := callGemini(ctx, apiKey, model, prompt, pdfBytes)
		if err != nil {
			if isHardBlocked(err) {
				// limit:0 = geo-blocked / account has no quota — skip all models immediately
				log.Printf("gemini: hard quota block detected (limit:0) — skipping Gemini entirely")
				return nil, fmt.Errorf("gemini: hard blocked: %w", err)
			} else if isRateLimit(err) {
				// Transient 429: wait the suggested delay then retry once
				delay := parseRetryDelay(err)
				log.Printf("gemini: 429 on %s — sleeping %v then retrying", model, delay)
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				raw, err = callGemini(ctx, apiKey, model, prompt, pdfBytes)
				if err != nil {
					log.Printf("gemini: %s retry also failed: %v — trying next model", model, err)
					lastErr = err
					continue
				}
			} else if isNotFound(err) {
				log.Printf("gemini: model %s not found — trying next", model)
				lastErr = err
				continue
			} else {
				lastErr = err
				continue
			}
		}

		// Got a raw text response — try to extract JSON
		result, jsonErr := extractJSON(raw)
		if jsonErr != nil {
			// Retry once with explicit JSON instruction
			raw2, err2 := callGemini(ctx, apiKey, model, prompt+" Return only valid JSON, no markdown.", pdfBytes)
			if err2 != nil {
				lastErr = err2
				continue
			}
			result, jsonErr = extractJSON(raw2)
			if jsonErr != nil {
				lastErr = fmt.Errorf("gemini: JSON parse failed on %s: %w", model, jsonErr)
				continue
			}
		}

		return result, nil
	}

	return nil, fmt.Errorf("gemini: all models failed. last error: %w", lastErr)
}

// callGemini performs a single HTTP call to the Gemini generateContent endpoint.
func callGemini(ctx context.Context, apiKey, model, prompt string, pdfBytes []byte) (string, error) {
	parts := []geminiPart{}

	if pdfBytes != nil {
		encoded := base64.StdEncoding.EncodeToString(pdfBytes)
		parts = append(parts, geminiPart{
			InlineData: &geminiInlineData{
				MimeType: "application/pdf",
				Data:     encoded,
			},
		})
	}

	parts = append(parts, geminiPart{Text: prompt})

	reqBody := geminiRequest{
		Contents: []geminiContent{
			{Parts: parts},
		},
		GenerationConfig: &geminiGenerationConfig{
			ResponseMIMEType: "application/json",
		},
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("gemini: marshal request: %w", err)
	}

	url := fmt.Sprintf("%s?key=%s", endpointFor(model), apiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("gemini: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("gemini: http do: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("gemini: read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gemini: status %d: %s", resp.StatusCode, string(respBytes))
	}

	var gemResp geminiResponse
	if err := json.Unmarshal(respBytes, &gemResp); err != nil {
		return "", fmt.Errorf("gemini: unmarshal response: %w", err)
	}

	if gemResp.Error != nil {
		return "", fmt.Errorf("gemini: API error %d: %s", gemResp.Error.Code, gemResp.Error.Message)
	}

	if len(gemResp.Candidates) == 0 || len(gemResp.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("gemini: empty response")
	}

	return gemResp.Candidates[0].Content.Parts[0].Text, nil
}

func isRateLimit(err error) bool {
	s := err.Error()
	return strings.Contains(s, "status 429") || strings.Contains(s, "RESOURCE_EXHAUSTED")
}

func isNotFound(err error) bool {
	s := err.Error()
	return strings.Contains(s, "status 404") || strings.Contains(s, "NOT_FOUND")
}

// isHardBlocked detects "limit: 0" in a 429 body — this means the account has
// zero quota for this model (geo-block or unprovisioned project), not a transient
// rate limit. No point retrying or waiting.
func isHardBlocked(err error) bool {
	return isRateLimit(err) && strings.Contains(err.Error(), "limit: 0")
}

// parseRetryDelay extracts the suggested retry delay from a 429 error message.
// Falls back to 15 seconds if not parseable.
func parseRetryDelay(err error) time.Duration {
	s := err.Error()
	// Look for "retryDelay":"Xs" or "retry in Xs"
	for _, prefix := range []string{`"retryDelay":"`, `retry in `} {
		idx := strings.Index(s, prefix)
		if idx == -1 {
			continue
		}
		sub := s[idx+len(prefix):]
		end := strings.IndexAny(sub, `"s `)
		if end > 0 {
			sec := sub[:end]
			if d, err := time.ParseDuration(sec + "s"); err == nil {
				return d + 2*time.Second // small buffer
			}
		}
	}
	return 15 * time.Second
}

// extractJSON finds and validates a JSON object in the model's text output.
func extractJSON(text string) (json.RawMessage, error) {
	text = strings.TrimSpace(text)

	// Strip common markdown code fences
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)

	// Find first '{' or '[' to handle any leading whitespace/text
	start := strings.IndexAny(text, "{[")
	if start != -1 {
		text = text[start:]
	}

	var raw json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return nil, fmt.Errorf("extractJSON: %w (text: %.200s)", err, text)
	}
	return raw, nil
}
