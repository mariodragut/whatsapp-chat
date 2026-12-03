// Package outbox routes outbound messages by channel and enforces the 24h window.
package outbox

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/meta"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

type MsgKind string

const (
	KindChat     MsgKind = "chat"
	KindApproval MsgKind = "approval"
	KindUpdate   MsgKind = "update"
)

type Delivery string

const (
	Sent      Delivery = "sent"
	Templated Delivery = "template"
	Queued    Delivery = "queued"
)

const pingEvery = time.Hour

type Config struct {
	Window                                   time.Duration
	TplPing, TplApproval, TplUpdate, TplLang string
}

type Outbox struct {
	st      *store.Store
	dir     *users.Directory
	senders map[domain.Channel]transport.Sender
	cfg     Config
	now     func() time.Time

	mu    sync.Mutex
	pings map[string]time.Time
}

func New(st *store.Store, dir *users.Directory, senders map[domain.Channel]transport.Sender, cfg Config, now func() time.Time) *Outbox {
	if now == nil {
		now = time.Now
	}
	if cfg.Window <= 0 {
		cfg.Window = 24 * time.Hour
	}
	return &Outbox{st: st, dir: dir, senders: senders, cfg: cfg, now: now, pings: map[string]time.Time{}}
}

// WindowOpen reports whether the phone's 24h window is currently open.
func (o *Outbox) WindowOpen(ctx context.Context, phone string) bool {
	phone = users.Normalize(phone)
	last, ok, err := o.st.LastInbound(ctx, phone)
	if err != nil {
		_ = o.st.LogEvent(ctx, "window_error", fmt.Sprintf("%s: %v", phone, err))
		return false
	}
	if !ok {
		return false
	}
	return o.now().Sub(last) < o.cfg.Window
}

func (o *Outbox) event(ctx context.Context, kind, phone string, k MsgKind) {
	_ = o.st.LogEvent(ctx, kind, fmt.Sprintf("%s %s", phone, k))
}

func (o *Outbox) template(kind MsgKind) string {
	switch kind {
	case KindApproval:
		return o.cfg.TplApproval
	case KindUpdate:
		return o.cfg.TplUpdate
	}
	return ""
}

// Send delivers m, using a template or the queue when the window is closed.
func (o *Outbox) Send(ctx context.Context, m domain.Outbound, kind MsgKind, tplParams []string, tplPayloads []string) (Delivery, error) {
	m.To = users.Normalize(m.To)
	u, ok := o.dir.Get(m.To)
	if !ok {
		return "", fmt.Errorf("outbox: unknown user %q", m.To)
	}
	snd, ok := o.senders[u.Channel]
	if !ok || snd == nil {
		return "", fmt.Errorf("outbox: no sender for channel %q", u.Channel)
	}
	if o.WindowOpen(ctx, m.To) {
		err := snd.Send(ctx, m)
		if err == nil {
			o.event(ctx, "sent", m.To, kind)
			return Sent, nil
		}
		if !meta.IsWindowClosed(err) {
			return "", fmt.Errorf("outbox: send to %s: %w", m.To, err)
		}
	}
	if name := o.template(kind); name != "" {
		tm := domain.Outbound{To: m.To, Kind: domain.OutTemplate, Template: &domain.Template{
			Name: name, Lang: o.cfg.TplLang, Params: tplParams, ButtonPayloads: tplPayloads,
		}}
		if err := snd.Send(ctx, tm); err != nil {
			// Never lose the message: log and fall through to the queue.
			_ = o.st.LogEvent(ctx, "template_failed", fmt.Sprintf("%s %s: %v", m.To, kind, err))
		} else {
			o.event(ctx, "template", m.To, kind)
			return Templated, nil
		}
	}
	if err := o.st.Enqueue(ctx, m); err != nil {
		return "", fmt.Errorf("outbox: enqueue for %s: %w", m.To, err)
	}
	o.event(ctx, "queued", m.To, kind)
	o.ping(ctx, snd, m.To, kind)
	return Queued, nil
}

func (o *Outbox) ping(ctx context.Context, snd transport.Sender, phone string, kind MsgKind) {
	if o.cfg.TplPing == "" {
		return
	}
	o.mu.Lock()
	now := o.now()
	if t, ok := o.pings[phone]; ok && now.Sub(t) < pingEvery {
		o.mu.Unlock()
		return
	}
	o.pings[phone] = now
	o.mu.Unlock()
	err := snd.Send(ctx, domain.Outbound{To: phone, Kind: domain.OutTemplate, Template: &domain.Template{Name: o.cfg.TplPing, Lang: "en_US"}})
	if err != nil {
		o.mu.Lock()
		delete(o.pings, phone)
		o.mu.Unlock()
		_ = o.st.LogEvent(ctx, "ping", fmt.Sprintf("%s failed: %v", phone, err))
		return
	}
	o.event(ctx, "ping", phone, kind)
}

// OnInbound records an inbound message and flushes the phone's queue.
func (o *Outbox) OnInbound(ctx context.Context, phone string, at time.Time) error {
	phone = users.Normalize(phone)
	if err := o.st.SetLastInbound(ctx, phone, at); err != nil {
		return fmt.Errorf("outbox: set last inbound: %w", err)
	}
	msgs, err := o.st.TakeQueue(ctx, phone)
	if err != nil {
		return fmt.Errorf("outbox: take queue: %w", err)
	}
	var first error
	for _, m := range msgs {
		d, err := o.Send(ctx, m, KindChat, nil, nil)
		switch {
		case err != nil:
			// TakeQueue already deleted the row: put the message back.
			if qerr := o.st.Enqueue(context.WithoutCancel(ctx), m); qerr != nil {
				_ = o.st.LogEvent(context.WithoutCancel(ctx), "flush", fmt.Sprintf("%s lost message: %v", phone, qerr))
			}
			_ = o.st.LogEvent(context.WithoutCancel(ctx), "requeued", fmt.Sprintf("%s failed: %v", phone, err))
			if first == nil {
				first = err
			}
		case d == Sent || d == Templated:
			o.event(ctx, "flush", phone, KindChat)
		default:
			o.event(ctx, "requeued", phone, KindChat)
		}
	}
	return first
}
