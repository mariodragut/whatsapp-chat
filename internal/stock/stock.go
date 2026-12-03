// Package stock defines the stock service interface and an HTTP client for it.
package stock

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Service checks and reserves stock.
type Service interface {
	Check(ctx context.Context, item string) (int, error)
	Reserve(ctx context.Context, item string, qty int, requestID int64) error
}

type httpService struct {
	base string
	c    *http.Client
}

// NewHTTP returns a Service that calls {baseURL}/stock and {baseURL}/reserve.
// A nil client uses http.DefaultClient.
func NewHTTP(baseURL string, c *http.Client) Service {
	if c == nil {
		c = http.DefaultClient
	}
	return &httpService{base: strings.TrimRight(baseURL, "/"), c: c}
}

func (h *httpService) Check(ctx context.Context, item string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/stock?item="+url.QueryEscape(item), nil)
	if err != nil {
		return 0, err
	}
	resp, err := h.c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, statusErr(resp)
	}
	var out struct {
		Available int `json:"available"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, fmt.Errorf("stock: decode response: %w", err)
	}
	return out.Available, nil
}

func (h *httpService) Reserve(ctx context.Context, item string, qty int, requestID int64) error {
	body, err := json.Marshal(reserveReq{Item: item, Qty: qty, RequestID: requestID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.base+"/reserve", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return statusErr(resp)
	}
	return nil
}

func statusErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("stock: insufficient stock: %s", strings.TrimSpace(string(b)))
	}
	return fmt.Errorf("stock: unexpected status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}
