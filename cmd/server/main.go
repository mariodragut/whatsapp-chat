// Command server runs the WhatsApp procurement bot demo: the workflow engine,
// the Meta Cloud API webhook, the web simulator and the dashboard.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/assistant"
	"github.com/mariodragut/whatsapp-chat/internal/config"
	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/stock"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/meta"
	"github.com/mariodragut/whatsapp-chat/internal/transport/sim"
	"github.com/mariodragut/whatsapp-chat/internal/users"
	"github.com/mariodragut/whatsapp-chat/internal/web"
	"github.com/mariodragut/whatsapp-chat/internal/workflow"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	// The dummy stock service runs in this process, so an unset STOCK_URL
	// must follow PORT (config's default assumes 8080).
	if strings.TrimSpace(os.Getenv("STOCK_URL")) == "" {
		cfg.StockURL = fmt.Sprintf("http://127.0.0.1:%d/dummy/stock", cfg.Port)
	}

	// Users without an explicit channel use the transport of the running mode.
	defaultCh := domain.ChannelWhatsApp
	if cfg.Mode == "sim" {
		defaultCh = domain.ChannelSim
	}
	dir, err := users.Load(cfg.UsersFile, defaultCh)
	if err != nil {
		return err
	}
	dummy, err := stock.LoadDummy(cfg.StockFile)
	if err != nil {
		return err
	}
	if d := filepath.Dir(cfg.DBPath); d != "" && d != "." {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create db dir: %w", err)
		}
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	// Senders per channel. MODE=sim routes every user (whatsapp channel
	// included) through the simulator hub, so the demo needs no Meta config.
	var hub *sim.Hub
	if cfg.Mode == "sim" || cfg.SimEnabled {
		hub = sim.NewHub()
	}
	metaOn := cfg.Mode == "meta" || cfg.Mode == "both"
	var metaClient transport.Sender
	if metaOn {
		metaClient = meta.NewClient("", cfg.MetaAPIVersion, cfg.MetaPhoneID, cfg.MetaToken, nil)
	}
	senders := buildSenders(cfg.Mode, hub, metaClient)

	ob := outbox.New(st, dir, senders, outbox.Config{
		Window:      time.Duration(cfg.WindowHours) * time.Hour,
		TplPing:     cfg.TplPing,
		TplApproval: cfg.TplApproval,
		TplUpdate:   cfg.TplUpdate,
		TplLang:     cfg.TplLang,
	}, time.Now)

	stockSvc := stock.NewHTTP(cfg.StockURL, &http.Client{Timeout: 5 * time.Second})
	catalog := assistant.DefaultCatalog()
	engine := workflow.New(st, dir, assistant.NewRules(catalog), stockSvc, ob,
		workflow.Config{EtaStockDays: cfg.EtaStockDays, EtaPurchaseDays: cfg.EtaPurchaseDays}, catalog)
	engine.RawSend = func(ctx context.Context, ch domain.Channel, m domain.Outbound) error {
		if s, ok := senders[ch]; ok && s != nil {
			return s.Send(ctx, m)
		}
		if hub != nil {
			return hub.Send(ctx, m)
		}
		return fmt.Errorf("no sender for channel %q", ch)
	}

	var webhook http.Handler
	if metaOn {
		webhook = meta.NewWebhook(cfg.MetaAppSecret, cfg.MetaVerifyToken, engine.HandleInbound, func(format string, args ...any) {
			slog.Warn(fmt.Sprintf(format, args...), "component", "webhook")
		}, meta.WithStatusFunc(deliveryFailedLogger(st)))
	}

	if cfg.BasicPass == "" {
		slog.Warn("BASIC_AUTH_PASS is empty: dashboard and simulator will refuse every request")
	}
	handler := web.New(web.Deps{
		Store:       st,
		Dir:         dir,
		Stock:       dummy,
		Outbox:      ob,
		Hub:         hub,
		Webhook:     webhook,
		Engine:      engine,
		SimAllUsers: cfg.Mode == "sim",
		BasicUser:   cfg.BasicUser,
		BasicPass:   cfg.BasicPass,
		Now:         time.Now,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := net.JoinHostPort("", strconv.Itoa(cfg.Port))
	// inflight tracks running handlers so the store is closed only after the
	// last one returns, even when Shutdown times out and Close cuts streams.
	var inflight sync.WaitGroup
	tracked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		defer inflight.Done()
		handler.ServeHTTP(w, r)
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           tracked,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// The SSE route (/sim/api/events) clears its own write deadline.
		WriteTimeout:   60 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	base := "http://127.0.0.1:" + strconv.Itoa(cfg.Port)
	slog.Info("starting", "mode", cfg.Mode, "addr", addr, "users", len(dir.All()),
		"sim", hub != nil, "meta", metaOn, "db", cfg.DBPath, "stock_url", cfg.StockURL)
	slog.Info("dashboard", "url", base+"/")
	if hub != nil {
		slog.Info("simulator", "url", base+"/sim")
	}
	if metaOn {
		slog.Info("meta webhook", "url", base+"/webhook")
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		// Long-lived SSE streams never go idle; cut them off.
		slog.Warn("graceful shutdown timed out, closing", "err", err)
		_ = srv.Close()
	}
	// Close does not wait for handlers; wait (bounded) before the deferred
	// st.Close runs.
	done := make(chan struct{})
	go func() { inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		slog.Warn("handlers still running after shutdown; closing store anyway")
	}
	slog.Info("stopped")
	return nil
}

// eventLogger is the part of the store deliveryFailedLogger needs.
type eventLogger interface {
	LogEvent(ctx context.Context, kind, detail string) error
}

// deliveryFailedLogger turns failed Meta status updates (for example 131047,
// window closed, which Meta reports asynchronously) into "delivery_failed"
// dashboard events: "<recipient> <code> <title>".
func deliveryFailedLogger(st eventLogger) meta.StatusFunc {
	return func(recipient, status string, errs []meta.APIErrorDetail) {
		if status != "failed" {
			return
		}
		if err := st.LogEvent(context.Background(), "delivery_failed", deliveryFailedDetail(recipient, errs)); err != nil {
			slog.Warn("log delivery_failed", "recipient", recipient, "err", err)
		}
	}
}

func deliveryFailedDetail(recipient string, errs []meta.APIErrorDetail) string {
	if len(errs) == 0 {
		return recipient + " unknown error"
	}
	parts := make([]string, len(errs))
	for i, e := range errs {
		parts[i] = fmt.Sprintf("%d %s", e.Code, e.Title)
	}
	return recipient + " " + strings.Join(parts, "; ")
}

// buildSenders maps each channel to its transport. MODE=sim routes every
// user (whatsapp channel included) through the hub, so the demo runs with no
// Meta config. meta/both send whatsapp users through the Cloud API and sim
// users through the hub when the simulator is enabled (hub != nil).
func buildSenders(mode string, hub *sim.Hub, metaClient transport.Sender) map[domain.Channel]transport.Sender {
	senders := map[domain.Channel]transport.Sender{}
	if hub != nil {
		senders[domain.ChannelSim] = hub
	}
	switch mode {
	case "sim":
		if hub != nil {
			senders[domain.ChannelWhatsApp] = hub
		}
	case "meta", "both":
		if metaClient != nil {
			senders[domain.ChannelWhatsApp] = metaClient
		}
	}
	return senders
}
