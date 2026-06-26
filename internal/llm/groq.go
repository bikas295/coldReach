package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const groqEndpoint = "https://api.groq.com/openai/v1/chat/completions"

// groqModels are tried in order on 429. llama-3.1-8b has higher free-tier TPM limits.
var groqModels = []string{
	"llama-3.3-70b-versatile",
	"llama-3.1-8b-instant",
	"gemma2-9b-it",
}

// groqRetryDelay extracts the "try again in Xs" seconds from a 429 body.
var groqRetryRe = regexp.MustCompile(`try again in (\d+(?:\.\d+)?)s`)

func parseGroqRetryDelay(body string) time.Duration {
	if m := groqRetryRe.FindStringSubmatch(body); len(m) == 2 {
		if f, err := strconv.ParseFloat(m[1], 64); err == nil {
			return time.Duration(f*float64(time.Second)) + 2*time.Second
		}
	}
	return 20 * time.Second
}

type groqRequest struct {
	Model    string        `json:"model"`
	Messages []groqMessage `json:"messages"`
}

type groqMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type groqResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// CallGroq sends a text-only prompt to Groq and returns the model's response
// parsed as json.RawMessage. It tries each model in groqModels in order,
// retrying once on 429 (with the suggested delay) before moving to the next.
func CallGroq(ctx context.Context, apiKey, prompt string) (json.RawMessage, error) {
	var lastErr error

	for _, model := range groqModels {
		raw, statusCode, err := callGroqModel(ctx, apiKey, model, prompt)
		if err != nil {
			if statusCode == http.StatusTooManyRequests {
				delay := parseGroqRetryDelay(err.Error())
				log.Printf("groq: 429 on %s — sleeping %v then retrying", model, delay)
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				raw, statusCode, err = callGroqModel(ctx, apiKey, model, prompt)
				if err != nil {
					log.Printf("groq: %s retry also failed (%d) — trying next model", model, statusCode)
					lastErr = err
					continue
				}
			} else {
				lastErr = err
				continue
			}
		}

		return extractGroqJSON(raw)
	}

	return nil, fmt.Errorf("groq: all models failed. last error: %w", lastErr)
}

// callGroqModel performs a single HTTP call and returns (rawText, httpStatus, error).
func callGroqModel(ctx context.Context, apiKey, model, prompt string) (string, int, error) {
	reqBody := groqRequest{
		Model: model,
		Messages: []groqMessage{
			{Role: "user", Content: prompt},
		},
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return "", 0, fmt.Errorf("groq: marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, groqEndpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", 0, fmt.Errorf("groq: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("groq: http do: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", resp.StatusCode, fmt.Errorf("groq: read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, fmt.Errorf("groq: status %d: %s", resp.StatusCode, string(respBytes))
	}

	var gr groqResponse
	if err := json.Unmarshal(respBytes, &gr); err != nil {
		return "", resp.StatusCode, fmt.Errorf("groq: unmarshal response: %w", err)
	}
	if gr.Error != nil {
		return "", resp.StatusCode, fmt.Errorf("groq: API error: %s", gr.Error.Message)
	}
	if len(gr.Choices) == 0 {
		return "", resp.StatusCode, fmt.Errorf("groq: empty response")
	}

	return gr.Choices[0].Message.Content, resp.StatusCode, nil
}

// extractGroqJSON strips markdown fences and validates the JSON from Groq's text output.
func extractGroqJSON(text string) (json.RawMessage, error) {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)

	start := strings.IndexAny(text, "{[")
	if start != -1 {
		text = text[start:]
	}

	var raw json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return nil, fmt.Errorf("groq: JSON parse: %w (text: %.200s)", err, text)
	}
	return raw, nil
}
