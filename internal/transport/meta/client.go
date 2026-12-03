// Package meta implements the Meta WhatsApp Cloud API transport.
package meta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

const (
	codeOutsideWindow = 131047
	maxButtons        = 3
	maxButtonTitle    = 20
)

// APIError is an error response from the Graph API.
type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("meta api error %d: %s", e.Code, e.Message)
}

// IsWindowClosed reports whether err means the 24h customer-service window is closed.
func IsWindowClosed(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == codeOutsideWindow
}

// Client sends messages through the Cloud API.
type Client struct {
	baseURL, apiVersion, phoneNumberID, token string
	hc                                        *http.Client
}

// NewClient builds a Client. An empty baseURL defaults to https://graph.facebook.com.
func NewClient(baseURL, apiVersion, phoneNumberID, token string, hc *http.Client) *Client {
	if baseURL == "" {
		baseURL = "https://graph.facebook.com"
	}
	if apiVersion == "" {
		apiVersion = "v23.0"
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{strings.TrimRight(baseURL, "/"), apiVersion, phoneNumberID, token, hc}
}

type obj = map[string]any

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func buildPayload(m domain.Outbound) (obj, error) {
	p := obj{"messaging_product": "whatsapp", "to": m.To}
	switch m.Kind {
	case domain.OutText:
		p["type"] = "text"
		p["text"] = obj{"body": m.Text}
	case domain.OutButtons:
		if len(m.Buttons) == 0 || len(m.Buttons) > maxButtons {
			return nil, fmt.Errorf("meta: interactive message needs 1-%d buttons, got %d", maxButtons, len(m.Buttons))
		}
		bs := make([]obj, 0, len(m.Buttons))
		for _, b := range m.Buttons {
			bs = append(bs, obj{"type": "reply", "reply": obj{"id": b.ID, "title": truncRunes(b.Title, maxButtonTitle)}})
		}
		p["type"] = "interactive"
		p["interactive"] = obj{
			"type":   "button",
			"body":   obj{"text": m.Text},
			"action": obj{"buttons": bs},
		}
	case domain.OutTemplate:
		t := m.Template
		if t == nil {
			return nil, errors.New("meta: template message without template")
		}
		var comps []obj
		if len(t.Params) > 0 {
			ps := make([]obj, 0, len(t.Params))
			for _, s := range t.Params {
				ps = append(ps, obj{"type": "text", "text": s})
			}
			comps = append(comps, obj{"type": "body", "parameters": ps})
		}
		for i, pl := range t.ButtonPayloads {
			comps = append(comps, obj{
				"type": "button", "sub_type": "quick_reply", "index": strconv.Itoa(i),
				"parameters": []obj{{"type": "payload", "payload": pl}},
			})
		}
		tpl := obj{"name": t.Name, "language": obj{"code": t.Lang}}
		if comps != nil {
			tpl["components"] = comps
		}
		p["type"] = "template"
		p["template"] = tpl
	default:
		return nil, fmt.Errorf("meta: unknown outbound kind %q", m.Kind)
	}
	return p, nil
}

// Send delivers m. Non-2xx responses are returned as *APIError.
func (c *Client) Send(ctx context.Context, m domain.Outbound) error {
	payload, err := buildPayload(m)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/%s/%s/messages", c.baseURL, c.apiVersion, c.phoneNumberID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && (e.Error.Code != 0 || e.Error.Message != "") {
		return &APIError{Code: e.Error.Code, Message: e.Error.Message}
	}
	return &APIError{Code: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
}
