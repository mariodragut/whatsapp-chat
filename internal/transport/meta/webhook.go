package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
)

const maxBody = 1 << 20

// VerifySignature checks an X-Hub-Signature-256 header ("sha256=<hex>") against body.
func VerifySignature(body []byte, header, appSecret string) bool {
	hexSum, ok := strings.CutPrefix(header, "sha256=")
	if !ok || appSecret == "" {
		return false
	}
	got, err := hex.DecodeString(hexSum)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(appSecret))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

type webhook struct {
	secret, verifyToken string
	h                   transport.InboundHandler
	logf                func(string, ...any)
	wg                  sync.WaitGroup // tracks dispatch goroutines; used by tests
}

// NewWebhook returns the handler for GET (subscription verify) and POST (signed events).
func NewWebhook(appSecret, verifyToken string, h transport.InboundHandler, logf func(string, ...any)) http.Handler {
	return newWebhook(appSecret, verifyToken, h, logf)
}

func newWebhook(appSecret, verifyToken string, h transport.InboundHandler, logf func(string, ...any)) *webhook {
	if h == nil {
		panic("meta: NewWebhook requires a non-nil handler")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &webhook{secret: appSecret, verifyToken: verifyToken, h: h, logf: logf}
}

func (w *webhook) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		if w.verifyToken != "" && q.Get("hub.mode") == "subscribe" && q.Get("hub.verify_token") == w.verifyToken {
			rw.Header().Set("Content-Type", "text/plain")
			io.WriteString(rw, q.Get("hub.challenge"))
			return
		}
		http.Error(rw, "forbidden", http.StatusForbidden)
	case http.MethodPost:
		body, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, maxBody))
		if err != nil {
			http.Error(rw, "bad request", http.StatusBadRequest)
			return
		}
		// Signature first: nothing from an unauthenticated body is parsed.
		if !VerifySignature(body, r.Header.Get("X-Hub-Signature-256"), w.secret) {
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		var p payload
		if err := json.Unmarshal(body, &p); err != nil {
			w.logf("webhook: bad json: %v", err)
			rw.WriteHeader(http.StatusOK)
			return
		}
		msgs := w.extract(p)
		rw.WriteHeader(http.StatusOK)
		if len(msgs) == 0 {
			return
		}
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			defer func() {
				if r := recover(); r != nil {
					w.logf("webhook: handler panic: %v", r)
				}
			}()
			for _, in := range msgs {
				w.h(context.Background(), in)
			}
		}()
	default:
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
	}
}

type payload struct {
	Entry []struct {
		Changes []struct {
			Value struct {
				Messages []message `json:"messages"`
				Statuses []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
					Errors []struct {
						Code  int    `json:"code"`
						Title string `json:"title"`
					} `json:"errors"`
				} `json:"statuses"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

type message struct {
	From      string `json:"from"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Text      struct {
		Body string `json:"body"`
	} `json:"text"`
	Interactive struct {
		Type        string `json:"type"`
		ButtonReply struct {
			ID string `json:"id"`
		} `json:"button_reply"`
	} `json:"interactive"`
	Button struct {
		Payload string `json:"payload"`
	} `json:"button"`
}

func (w *webhook) extract(p payload) []domain.Inbound {
	var out []domain.Inbound
	for _, e := range p.Entry {
		for _, c := range e.Changes {
			for _, s := range c.Value.Statuses {
				var errs []string
				for _, e := range s.Errors {
					errs = append(errs, strconv.Itoa(e.Code)+" "+e.Title)
				}
				w.logf("webhook: status %s %s errors=[%s]", s.ID, s.Status, strings.Join(errs, "; "))
			}
			for _, m := range c.Value.Messages {
				in := domain.Inbound{ID: m.ID, From: m.From, Channel: domain.ChannelWhatsApp, At: time.Now()}
				if sec, err := strconv.ParseInt(m.Timestamp, 10, 64); err == nil {
					in.At = time.Unix(sec, 0)
				}
				switch {
				case m.Type == "text":
					in.Kind, in.Text = domain.InText, m.Text.Body
				case m.Type == "interactive" && m.Interactive.Type == "button_reply" && m.Interactive.ButtonReply.ID != "":
					in.Kind, in.ButtonID = domain.InButton, m.Interactive.ButtonReply.ID
				case m.Type == "button" && m.Button.Payload != "":
					in.Kind, in.ButtonID = domain.InButton, m.Button.Payload
				default:
					w.logf("webhook: ignoring message %s of type %q", m.ID, m.Type)
					continue
				}
				out = append(out, in)
			}
		}
	}
	return out
}
