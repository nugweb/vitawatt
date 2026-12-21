package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Client is a thin Bot API client. The token lives only in the request URL and
// is redacted from every error returned to callers.
type Client struct {
	Token       string
	BaseURL     string
	HTTP        *http.Client
	MinInterval time.Duration

	sendMu   sync.Mutex
	lastSend time.Time
}

// NewClient returns a client for token using the public Bot API.
func NewClient(token string) *Client {
	return &Client{
		Token:       token,
		BaseURL:     "https://api.telegram.org",
		HTTP:        &http.Client{Timeout: 40 * time.Second},
		MinInterval: 50 * time.Millisecond,
	}
}

// Update is one Bot API update.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

// Message is the subset of a Telegram message the bot uses.
type Message struct {
	MessageID int64   `json:"message_id"`
	Chat      ChatRef `json:"chat"`
	From      *User   `json:"from,omitempty"`
	Text      string  `json:"text"`
}

// ChatRef identifies a chat.
type ChatRef struct {
	ID int64 `json:"id"`
}

// User is the sender of a message.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters,omitempty"`
}

func (c *Client) redact(s string) string {
	if c.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.Token, "[redacted]")
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) do(ctx context.Context, method string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("telegram: encode %s request: %w", method, err)
	}
	base := strings.TrimRight(c.BaseURL, "/")
	endpoint := base + "/bot" + c.Token + "/" + method
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	for attempt := 0; attempt <= 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("telegram: build %s request: %s", method, c.redact(err.Error()))
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("telegram: %s request failed: %s", method, c.redact(err.Error()))
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("telegram: read %s response: %s", method, c.redact(readErr.Error()))
		}
		var env apiResponse
		parseErr := json.Unmarshal(raw, &env)
		if resp.StatusCode == http.StatusTooManyRequests || (parseErr == nil && env.ErrorCode == http.StatusTooManyRequests) {
			wait := time.Second
			if parseErr == nil && env.Parameters != nil && env.Parameters.RetryAfter > 0 {
				wait = time.Duration(env.Parameters.RetryAfter) * time.Second
			}
			if attempt < 2 {
				if err := sleepContext(ctx, wait); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("telegram: %s rate limited", method)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			desc := ""
			if parseErr == nil {
				desc = env.Description
			}
			return fmt.Errorf("telegram: %s failed with HTTP %d: %s", method, resp.StatusCode, c.redact(desc))
		}
		if parseErr != nil {
			return fmt.Errorf("telegram: decode %s response: %s", method, c.redact(parseErr.Error()))
		}
		if !env.OK {
			return fmt.Errorf("telegram: %s failed: %s", method, c.redact(env.Description))
		}
		if out != nil && len(env.Result) > 0 {
			if err := json.Unmarshal(env.Result, out); err != nil {
				return fmt.Errorf("telegram: decode %s result: %s", method, c.redact(err.Error()))
			}
		}
		return nil
	}
	return fmt.Errorf("telegram: %s failed", method)
}

// SendMessage sends plain text to one chat with outbound rate limiting.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string) error {
	if c.Token == "" {
		return fmt.Errorf("telegram: bot token is not configured")
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.MinInterval > 0 && !c.lastSend.IsZero() {
		if wait := c.MinInterval - time.Since(c.lastSend); wait > 0 {
			if err := sleepContext(ctx, wait); err != nil {
				return err
			}
		}
	}
	c.lastSend = time.Now()
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	return c.do(ctx, "sendMessage", payload, nil)
}

// GetUpdates performs one long-poll request (timeoutSec is the server hold).
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	if c.Token == "" {
		return nil, fmt.Errorf("telegram: bot token is not configured")
	}
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message"},
	}
	var updates []Update
	if err := c.do(ctx, "getUpdates", payload, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}
