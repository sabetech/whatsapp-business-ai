// Package paystack creates Paystack payment links and checks payments.
package paystack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBaseURL is Paystack's API.
const DefaultBaseURL = "https://api.paystack.co"

// Client calls the Paystack API with one secret key.
type Client struct {
	baseURL string
	secret  string
	http    *http.Client
}

// NewClient creates a client. baseURL may be empty for Paystack's API.
func NewClient(secretKey, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		secret:  secretKey,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

// Secret is the key webhooks from this account are signed with.
func (c *Client) Secret() string { return c.secret }

// Checkout is a payment to start.
type Checkout struct {
	Email     string
	Amount    int64 // in the currency's smallest unit (pesewas)
	Currency  string
	Reference string
	Metadata  map[string]string
}

// Transaction is a payment as Paystack reports it.
type Transaction struct {
	Reference string `json:"reference"`
	Status    string `json:"status"` // "success" once paid
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
}

// Paid reports whether the transaction succeeded.
func (t Transaction) Paid() bool { return t.Status == "success" }

// Initialize starts a payment and returns the page the customer pays on.
func (c *Client) Initialize(ctx context.Context, co Checkout) (string, error) {
	body := map[string]any{
		"email":     co.Email,
		"amount":    co.Amount,
		"currency":  co.Currency,
		"reference": co.Reference,
		"channels":  []string{"mobile_money", "card"},
	}
	if len(co.Metadata) > 0 {
		body["metadata"] = co.Metadata
	}
	var out struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	if err := c.call(ctx, http.MethodPost, "/transaction/initialize", body, &out); err != nil {
		return "", err
	}
	if out.AuthorizationURL == "" {
		return "", fmt.Errorf("paystack: no payment page returned")
	}
	return out.AuthorizationURL, nil
}

// Verify fetches a transaction by reference.
func (c *Client) Verify(ctx context.Context, reference string) (Transaction, error) {
	var t Transaction
	err := c.call(ctx, http.MethodGet, "/transaction/verify/"+url.PathEscape(reference), nil, &t)
	return t, err
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("paystack: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("paystack: read response: %w", err)
	}

	var env struct {
		Status  bool            `json:"status"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("paystack: HTTP %d: unreadable response", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || !env.Status {
		return fmt.Errorf("paystack: HTTP %d: %s", resp.StatusCode, env.Message)
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("paystack: parse data: %w", err)
	}
	return nil
}

// ValidSignature checks a webhook's x-paystack-signature header: the
// HMAC-SHA512 of the body with the account's secret key.
func ValidSignature(body []byte, signature, secret string) bool {
	if signature == "" || secret == "" {
		return false
	}
	want, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// Event is a webhook notification.
type Event struct {
	Event string      `json:"event"`
	Data  Transaction `json:"data"`
}
