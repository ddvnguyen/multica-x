package cloudflareaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	EnvAPIToken    = "MMX_AGENT_CLOUDFLARE_API_TOKEN"
	EnvAccountID   = "MMX_AGENT_CLOUDFLARE_ACCOUNT_ID"
	EnvAPIBase     = "MMX_AGENT_CLOUDFLARE_API_BASE"
	DefaultAPIBase = "https://api.cloudflare.com/client/v4"
)

type Config struct {
	APIToken   string
	AccountID  string
	APIBase    string
	HTTPClient *http.Client
	Now        func() time.Time
}

type ServiceToken struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	ClientID   string    `json:"client_id"`
	Secret     string    `json:"client_secret"`
	ExpiresAt  time.Time `json:"-"`
	ExpiresRaw string    `json:"expires_at"`
}

type Client struct {
	apiToken   string
	accountID  string
	apiBase    string
	httpClient *http.Client
	now        func() time.Time
}

func NewClientFromEnv() (*Client, error) {
	token := strings.TrimSpace(os.Getenv(EnvAPIToken))
	account := strings.TrimSpace(os.Getenv(EnvAccountID))
	if token == "" && account == "" {
		return nil, nil
	}
	if token == "" || account == "" {
		return nil, fmt.Errorf("%s and %s must both be set", EnvAPIToken, EnvAccountID)
	}
	return NewClient(Config{
		APIToken:  token,
		AccountID: account,
		APIBase:   strings.TrimSpace(os.Getenv(EnvAPIBase)),
	})
}

func NewClient(cfg Config) (*Client, error) {
	token := strings.TrimSpace(cfg.APIToken)
	account := strings.TrimSpace(cfg.AccountID)
	if token == "" {
		return nil, fmt.Errorf("%s is required", EnvAPIToken)
	}
	if account == "" {
		return nil, fmt.Errorf("%s is required", EnvAccountID)
	}
	apiBase := strings.TrimSpace(cfg.APIBase)
	if apiBase == "" {
		apiBase = DefaultAPIBase
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Client{apiToken: token, accountID: account, apiBase: strings.TrimRight(apiBase, "/"), httpClient: httpClient, now: now}, nil
}

func (c *Client) Enabled() bool { return c != nil && c.apiToken != "" && c.accountID != "" }

func (c *Client) CreateServiceToken(ctx context.Context, name string, duration string) (ServiceToken, error) {
	if !c.Enabled() {
		return ServiceToken{}, fmt.Errorf("cloudflare access client is not configured")
	}
	if duration == "" {
		duration = "1h"
	}
	body := map[string]any{"name": name, "duration": duration}
	raw, _ := json.Marshal(body)
	endpoint := fmt.Sprintf("%s/accounts/%s/access/service_tokens", c.apiBase, url.PathEscape(c.accountID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return ServiceToken{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ServiceToken{}, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ServiceToken{}, fmt.Errorf("cloudflare create service token: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var payload struct {
		Result struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
			ExpiresAt    string `json:"expires_at"`
		} `json:"result"`
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(respBody, &payload); err != nil {
		return ServiceToken{}, err
	}
	if !payload.Success {
		return ServiceToken{}, fmt.Errorf("cloudflare create service token: success=false: %s", strings.TrimSpace(string(respBody)))
	}
	if strings.TrimSpace(payload.Result.ID) == "" || strings.TrimSpace(payload.Result.ClientID) == "" || strings.TrimSpace(payload.Result.ClientSecret) == "" {
		return ServiceToken{}, fmt.Errorf("cloudflare create service token: missing id/client_id/client_secret in response")
	}
	tok := ServiceToken{ID: payload.Result.ID, Name: payload.Result.Name, ClientID: payload.Result.ClientID, Secret: payload.Result.ClientSecret, ExpiresRaw: payload.Result.ExpiresAt}
	if tok.ExpiresRaw != "" {
		if t, err := time.Parse(time.RFC3339, tok.ExpiresRaw); err == nil {
			tok.ExpiresAt = t
		}
	}
	if tok.ExpiresAt.IsZero() {
		tok.ExpiresAt = c.now().Add(time.Hour)
	}
	return tok, nil
}

func (c *Client) DeleteServiceToken(ctx context.Context, id string) error {
	if !c.Enabled() {
		return fmt.Errorf("cloudflare access client is not configured")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("service token id is required")
	}
	endpoint := fmt.Sprintf("%s/accounts/%s/access/service_tokens/%s", c.apiBase, url.PathEscape(c.accountID), url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare delete service token: status %d", resp.StatusCode)
	}
	return nil
}
