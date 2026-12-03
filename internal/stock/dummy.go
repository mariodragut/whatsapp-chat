package stock

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"

	"gopkg.in/yaml.v3"
)

type reserveReq struct {
	Item      string `json:"item"`
	Qty       int    `json:"qty"`
	RequestID int64  `json:"request_id"`
}

// Dummy is an in-memory stock server used for the demo.
type Dummy struct {
	mu     sync.Mutex
	levels map[string]int
}

// NewDummy copies levels into a new Dummy.
func NewDummy(levels map[string]int) *Dummy {
	m := make(map[string]int, len(levels))
	for k, v := range levels {
		m[k] = v
	}
	return &Dummy{levels: m}
}

func defaultLevels() map[string]int {
	return map[string]int{"casti": 15, "manusi": 100, "veste": 8, "ciment": 0, "bocanci": 12, "ochelari": 40}
}

// LoadDummy reads a flat YAML map item: qty. A missing file yields defaults.
func LoadDummy(path string) (*Dummy, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NewDummy(defaultLevels()), nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]int
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("stock: parse %s: %w", path, err)
	}
	return NewDummy(m), nil
}

// Levels returns a snapshot of current stock levels.
func (d *Dummy) Levels() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]int, len(d.levels))
	for k, v := range d.levels {
		out[k] = v
	}
	return out
}

// Handler serves GET /stock?item=k and POST /reserve. Paths are matched
// relative to the mount point, so mount it with
// http.StripPrefix("/dummy/stock", d.Handler()) under "/dummy/stock/".
// Non-loopback callers get 403.
func (d *Dummy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stock", d.handleStock)
	mux.HandleFunc("POST /reserve", d.handleReserve)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r.RemoteAddr) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *Dummy) handleStock(w http.ResponseWriter, r *http.Request) {
	item := r.URL.Query().Get("item")
	d.mu.Lock()
	n := d.levels[item]
	d.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"item": item, "available": n})
}

func (d *Dummy) handleReserve(w http.ResponseWriter, r *http.Request) {
	var req reserveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Qty < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.levels[req.Item] < req.Qty {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "insufficient"})
		return
	}
	d.levels[req.Item] -= req.Qty
	writeJSON(w, http.StatusOK, map[string]any{"item": req.Item, "available": d.levels[req.Item]})
}
