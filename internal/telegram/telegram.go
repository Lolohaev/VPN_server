package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"time"
)

type Config struct {
	BotToken        string
	ChatID          string
	AdminChatIDs    []string
	Enabled         bool
	PollIntervalSec int
}

type Client struct {
	cfg        Config
	httpClient *http.Client
}

type UpdateResponse struct {
	OK     bool     `json:"ok"`
	Result []Update `json:"result"`
}

type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

type Message struct {
	MessageID int64  `json:"message_id"`
	Text      string `json:"text"`
	Chat      Chat   `json:"chat"`
	From      *User  `json:"from,omitempty"`
}

type Chat struct {
	ID int64 `json:"id"`
}

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

func New(cfg Config) *Client {
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

func (c *Client) Enabled() bool {
	return c.cfg.Enabled && c.cfg.BotToken != "" && (c.cfg.ChatID != "" || len(c.cfg.AdminChatIDs) > 0)
}

func (c *Client) AdminChatIDs() []string {
	return append([]string(nil), c.cfg.AdminChatIDs...)
}

func (c *Client) PollInterval() time.Duration {
	return time.Duration(c.cfg.PollIntervalSec) * time.Second
}

func (c *Client) SendMessage(ctx context.Context, text string) error {
	if !c.Enabled() {
		return nil
	}
	targetChatID := c.cfg.ChatID
	if targetChatID == "" && len(c.cfg.AdminChatIDs) > 0 {
		targetChatID = c.cfg.AdminChatIDs[0]
	}
	return c.SendMessageToChat(ctx, targetChatID, text)
}

func (c *Client) SendMessageToChat(ctx context.Context, chatID string, text string) error {
	if !c.Enabled() || chatID == "" {
		return nil
	}
	return c.postJSON(ctx, "sendMessage", map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
}

func (c *Client) SendPhoto(ctx context.Context, filename string, data []byte, caption string) error {
	if !c.Enabled() {
		return nil
	}
	targetChatID := c.cfg.ChatID
	if targetChatID == "" && len(c.cfg.AdminChatIDs) > 0 {
		targetChatID = c.cfg.AdminChatIDs[0]
	}
	return c.SendPhotoToChat(ctx, targetChatID, filename, data, caption)
}

func (c *Client) SendPhotoToChat(ctx context.Context, chatID string, filename string, data []byte, caption string) error {
	if !c.Enabled() || chatID == "" {
		return nil
	}
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	if err := writer.WriteField("chat_id", chatID); err != nil {
		return err
	}
	if caption != "" {
		if err := writer.WriteField("caption", caption); err != nil {
			return err
		}
	}
	part, err := writer.CreateFormFile("photo", filename)
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL("sendPhoto"), body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send telegram photo: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("telegram sendPhoto returned %s: %s", resp.Status, string(respBody))
	}
	return nil
}

func (c *Client) GetUpdates(ctx context.Context, offset int64) ([]Update, error) {
	if !c.Enabled() {
		return nil, nil
	}

	payload := map[string]any{
		"offset":          offset,
		"timeout":         25,
		"allowed_updates": []string{"message"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL("getUpdates"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get telegram updates: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("telegram getUpdates returned %s: %s", resp.Status, string(respBody))
	}

	var decoded UpdateResponse
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		return nil, fmt.Errorf("decode telegram updates: %w", err)
	}
	return decoded.Result, nil
}

func (c *Client) postJSON(ctx context.Context, method string, payload map[string]any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal telegram payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create telegram request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send telegram request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("telegram returned status %s: %s", resp.Status, string(respBody))
	}
	return nil
}

func (c *Client) methodURL(method string) string {
	return fmt.Sprintf("https://api.telegram.org/bot%s/%s", c.cfg.BotToken, method)
}

func ChatIDString(id int64) string {
	return strconv.FormatInt(id, 10)
}
