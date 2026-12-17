// Command submanager runs the Sub-Manager server: fetch airport subscriptions,
// synthesize composed profiles via subconverter, and serve them publicly.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
	"github.com/akatsukisky/sub-manager-go/internal/scheduler"
	"github.com/akatsukisky/sub-manager-go/internal/service"
	"github.com/akatsukisky/sub-manager-go/internal/web"
)

func main() {
	dbPath := getenv("SUBMANAGER_DB_PATH", "data/submanager.db")
	port := getenvInt("PORT", 8080)
	demoEnabled := getenvBool("SUBMANAGER_DEMO_ENABLED", true)

	if dir := filepath.Dir(dbPath); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			slog.Error("failed to create data directory", "dir", dir, "err", err)
			os.Exit(1)
		}
	}

	db, err := domain.Open(dbPath)
	if err != nil {
		slog.Error("failed to open database", "path", dbPath, "err", err)
		os.Exit(1)
	}
	defer db.Close()

	airportRepo := domain.NewAirportRepo(db)
	profileRepo := domain.NewProfileRepo(db)
	settingsRepo := domain.NewSettingsRepo(db)
	auditRepo := domain.NewAuditRepo(db)

	settingsService := service.NewSettingsService(settingsRepo)
	fetcher := service.NewAirportFetcher(airportRepo, settingsService)
	subconverterClient := service.NewSubconverterClient(settingsService)
	synthesizer := service.NewProfileSynthesizer(profileRepo, airportRepo, settingsService, subconverterClient)
	orchestrator := service.NewRefreshOrchestrator(airportRepo, profileRepo, fetcher, synthesizer)
	geoLookup := service.NewGeoLookupService(auditRepo)
	ddnsResolver := service.NewDDNSResolver(auditRepo)
	auditService := service.NewAuditService(auditRepo, geoLookup)

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	sched := scheduler.New(orchestrator, settingsService)
	sched.Start()
	geoLookup.Start(rootCtx)
	ddnsResolver.Start(rootCtx)

	deps := &web.Deps{
		Airports:     airportRepo,
		Profiles:     profileRepo,
		AuditRepo:    auditRepo,
		Settings:     settingsService,
		Fetcher:      fetcher,
		Synthesizer:  synthesizer,
		Orchestrator: orchestrator,
		Audit:        auditService,
		GeoLookup:    geoLookup,
		DDNS:         ddnsResolver,
		ServerPort:   port,
		DemoEnabled:  demoEnabled,
	}
	handler := web.NewRouter(deps)

	addr := fmt.Sprintf(":%d", port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("starting sub-manager-go", "addr", addr, "dbPath", dbPath, "demoEnabled", demoEnabled)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			slog.Error("server exited", "err", err)
			os.Exit(1)
		}
	case <-rootCtx.Done():
		slog.Info("shutdown signal received, draining server...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("http server shutdown error", "err", err)
		}
		sched.Stop()
		ddnsResolver.Stop()
		geoLookup.Stop()
		slog.Info("sub-manager-go stopped cleanly")
	}
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getenvBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}
