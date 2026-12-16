package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const defaultBaseURL = "https://api.telegram.org"

// ErrNoChatDiscovered is returned when DiscoverChat times out without receiving a user message.
var ErrNoChatDiscovered = errors.New("no /start message received before timeout")

// Client talks to the Telegram Bot HTTP API using Go's standard library.
type Client struct {
	Token      string
	BaseURL    string
	HTTPClient *http.Client
}

// Voice represents an incoming Telegram voice or audio attachment.
type Voice struct {
	FileID   string `json:"file_id"`
	Duration int    `json:"duration"`
	MimeType string `json:"mime_type"`
}

// User represents a Telegram sender profile.
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// Chat identifies a Telegram chat.
type Chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

// Message represents a Telegram message payload.
type Message struct {
	MessageID int64  `json:"message_id"`
	Date      int64  `json:"date"`
	From      *User  `json:"from,omitempty"`
	Chat      Chat   `json:"chat"`
	Text      string `json:"text,omitempty"`
	Voice     *Voice `json:"voice,omitempty"`
	Audio     *Voice `json:"audio,omitempty"`
}

// Update represents one entry returned by getUpdates.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message,omitempty"`
}

// BotInfo describes the authenticated Telegram bot returned by getMe.
type BotInfo struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

// DiscoveredChat describes a Telegram user detected via DiscoverChat (/start).
type DiscoveredChat struct {
	ChatID   int64  `json:"chat_id"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	Text     string `json:"text,omitempty"`
	UpdateID int64  `json:"update_id"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

type fileInfo struct {
	FileID   string `json:"file_id"`
	FilePath string `json:"file_path"`
}

// NewClient constructs a Telegram Bot API client.
func NewClient(token string) *Client {
	return &Client{
		Token:   token,
		BaseURL: defaultBaseURL,
		HTTPClient: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

// GetMe validates the bot token and returns bot metadata.
func (c *Client) GetMe(ctx context.Context) (BotInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.botURL("getMe"), nil)
	if err != nil {
		return BotInfo{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return BotInfo{}, err
	}
	defer resp.Body.Close()

	var info BotInfo
	if err := decodeAPIEnvelope(resp, &info); err != nil {
		return BotInfo{}, err
	}
	return info, nil
}

// DiscoverChat polls getUpdates for up to timeout waiting for a user to send /start (or any message).
func (c *Client) DiscoverChat(ctx context.Context, offset int64, timeout time.Duration) (DiscoveredChat, int64, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)

	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return DiscoveredChat{}, offset, ErrNoChatDiscovered
		}
		pollSec := int(rem.Seconds())
		if pollSec < 1 {
			pollSec = 1
		}
		if pollSec > 10 {
			pollSec = 10
		}

		updates, err := c.GetUpdates(ctx, offset, pollSec)
		if err != nil {
			return DiscoveredChat{}, offset, err
		}

		var candidate *DiscoveredChat
		nextOffset := offset
		for _, u := range updates {
			if u.UpdateID >= nextOffset {
				nextOffset = u.UpdateID + 1
			}
			if u.Message == nil || u.Message.Chat.ID == 0 {
				continue
			}
			dc := extractDiscoveredChat(u)
			if strings.HasPrefix(strings.TrimSpace(dc.Text), "/start") {
				return dc, nextOffset, nil
			}
			if candidate == nil {
				cp := dc
				candidate = &cp
			}
		}
		offset = nextOffset
		if candidate != nil {
			return *candidate, offset, nil
		}

		if ctx.Err() != nil {
			return DiscoveredChat{}, offset, ctx.Err()
		}
		if time.Now().After(deadline) {
			return DiscoveredChat{}, offset, ErrNoChatDiscovered
		}
		select {
		case <-ctx.Done():
			return DiscoveredChat{}, offset, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func extractDiscoveredChat(u Update) DiscoveredChat {
	m := u.Message
	name := strings.TrimSpace(strings.TrimSpace(m.Chat.FirstName + " " + m.Chat.LastName))
	username := m.Chat.Username
	if m.From != nil {
		if full := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName); full != "" {
			name = full
		}
		if username == "" {
			username = m.From.Username
		}
	}
	if name == "" {
		name = strings.TrimSpace(m.Chat.Title)
	}
	if name == "" && username != "" {
		name = "@" + username
	}
	if name == "" {
		name = fmt.Sprintf("Contact %d", m.Chat.ID)
	}
	return DiscoveredChat{
		ChatID:   m.Chat.ID,
		Name:     name,
		Username: username,
		Text:     m.Text,
		UpdateID: u.UpdateID,
	}
}

// SendVoice uploads a voice note via Telegram's sendVoice endpoint.
func (c *Client) SendVoice(ctx context.Context, chatID int64, filePath string, durationSec int) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open voice file: %w", err)
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	if err := mw.WriteField("chat_id", strconv.FormatInt(chatID, 10)); err != nil {
		return err
	}
	if durationSec > 0 {
		if err := mw.WriteField("duration", strconv.Itoa(durationSec)); err != nil {
			return err
		}
	}
	part, err := mw.CreateFormFile("voice", filepath.Base(filePath))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, f); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.botURL("sendVoice"), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return decodeAPIEnvelope(resp, nil)
}

// GetUpdates long-polls Telegram getUpdates for message updates.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.botURL("getUpdates"), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var updates []Update
	if err := decodeAPIEnvelope(resp, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

// DownloadFile resolves fileID via getFile and saves the file atomically to destPath.
func (c *Client) DownloadFile(ctx context.Context, fileID, destPath string) error {
	payload, _ := json.Marshal(map[string]string{"file_id": fileID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.botURL("getFile"), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var info fileInfo
	if err := decodeAPIEnvelope(resp, &info); err != nil {
		return err
	}
	if info.FilePath == "" {
		return fmt.Errorf("telegram getFile returned empty file_path")
	}

	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.fileURL(info.FilePath), nil)
	if err != nil {
		return err
	}
	dlResp, err := c.httpClient().Do(dlReq)
	if err != nil {
		return err
	}
	defer dlResp.Body.Close()

	if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
		return fmt.Errorf("download file http %d", dlResp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return err
	}
	tmpPath := destPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := out.Chmod(0o600); err != nil {
		out.Close()
		os.Remove(tmpPath)
		return err
	}
	if _, err := io.Copy(out, dlResp.Body); err != nil {
		out.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, destPath)
}

func (c *Client) baseURL() string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	return defaultBaseURL
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) botURL(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", c.baseURL(), c.Token, method)
}

func (c *Client) fileURL(filePath string) string {
	return fmt.Sprintf("%s/file/bot%s/%s", c.baseURL(), c.Token, filePath)
}

func decodeAPIEnvelope(resp *http.Response, target any) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	var env apiResponse
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("http %d invalid json: %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !env.OK {
		if env.Description != "" {
			return fmt.Errorf("telegram api error (http %d): %s", resp.StatusCode, env.Description)
		}
		return fmt.Errorf("telegram api error (http %d)", resp.StatusCode)
	}
	if target != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, target); err != nil {
			return fmt.Errorf("decode result: %w", err)
		}
	}
	return nil
}
