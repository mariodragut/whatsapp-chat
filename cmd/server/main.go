// Command server runs the WhatsApp procurement bot demo: the workflow engine,
// the Meta Cloud API webhook, the web simulator and the dashboard.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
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
	senders := map[domain.Channel]transport.Sender{}
	metaOn := cfg.Mode == "meta" || cfg.Mode == "both"
	switch cfg.Mode {
	case "sim":
		senders[domain.ChannelSim] = hub
		senders[domain.ChannelWhatsApp] = hub
	case "meta", "both":
		senders[domain.ChannelWhatsApp] = meta.NewClient("", cfg.MetaAPIVersion, cfg.MetaPhoneID, cfg.MetaToken, nil)
		if hub != nil {
			senders[domain.ChannelSim] = hub
		}
	}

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
		webhook = meta.NewWebhook(cfg.MetaAppSecret, cfg.MetaVerifyToken, engine.HandleInbound, log.Printf)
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
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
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
	return nil
}
