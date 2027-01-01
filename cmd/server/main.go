package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alvor-technologies/iag-platform-go/authclient"
	platformotel "github.com/alvor-technologies/iag-platform-go/otel"

	"iag-mes/backend/internal/approvals"
	"iag-mes/backend/internal/auditlog"
	"iag-mes/backend/internal/clients"
	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/consumer"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/handlers"
	"iag-mes/backend/internal/integrations"
	"iag-mes/backend/internal/jobs"
	"iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/migrate"
	"iag-mes/backend/internal/outbox"
	"iag-mes/backend/internal/store"
)

func main() {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	// OpenTelemetry → otel-collector:4317 (non-blocking dial).
	if tp, err := platformotel.Init(ctx, platformotel.Config{
		ServiceName: cfg.ServiceName,
		Environment: cfg.Environment,
	}); err != nil {
		log.Printf("otel disabled: %v", err)
	} else {
		defer func() {
			sc, c := context.WithTimeout(context.Background(), 5*time.Second)
			defer c()
			_ = tp.Shutdown(sc)
		}()
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()

	if cfg.AutoMigrate {
		if err := migrate.Up(ctx, pool); err != nil {
			log.Fatalf("migrate: %v", err)
		}
	} else {
		// Production sets ENVIRONMENT=production, which forbids AUTO_MIGRATE, so
		// this is the path every production boot takes. It used to do nothing at
		// all: the binary served against whatever schema happened to be there.
		//
		// On 2026-10-05 that meant serving with 013 and 014 unapplied — every
		// read of downtime events or plants answered 500 with `column "state"
		// does not exist`, and three older migrations had been missing silently
		// for weeks before anyone noticed. A deploy that needs a migration should
		// fail as a deploy, not as a 500 per request.
		//
		// Refusing is safe to be strict about because the fix is one command and
		// the message names it. A database the service cannot reach at all is a
		// different failure and is left to the pool, which has already failed by
		// here.
		pending, err := migrate.Pending(ctx, pool)
		if err != nil {
			log.Fatalf("schema check: %v", err)
		}
		if len(pending) > 0 {
			log.Fatalf("refusing to serve: %d migration(s) not applied: %s\n"+
				"the container entrypoint runs /app/migrate before this binary;\n"+
				"if you still see this, migrate failed — check boot logs, or run:\n"+
				"  DATABASE_URL=... go run ./cmd/migrate",
				len(pending), strings.Join(pending, ", "))
		}
		slog.Info("schema is current", "auto_migrate", false)
	}

	st := store.New(pool)
	auditStore := auditlog.NewStore(pool)
	outboxStore := outbox.NewStore(pool)

	bus := events.New(events.Config{
		Brokers:         cfg.KafkaBrokers,
		Enabled:         cfg.EventBusEnabled && len(cfg.KafkaBrokers) > 0,
		ProductionTopic: cfg.KafkaProductionTopic,
		OperationsTopic: cfg.KafkaOperationsTopic,
	})
	bus.SetOutbox(outboxStore)
	st.SetEventBus(bus)
	st.SetDefaultInstallDepartments(cfg.MachinesFromStoresDepartments)

	// The consumer existed but was never started: nothing built it here, so
	// MES has never consumed a Kafka event — not the batch registrations it
	// handled since the split, and not production's KPI rollups (010). The
	// server also produces events, so a plain production consumer that is
	// down is a KPI screen that is empty, which is why the loop restarts.
	// Technicians come from HR (D5): catch up from HR's roster hourly; the
	// consumer applies HR's employee events in between.
	var hrDirectory handlers.HRDirectory
	if hr := clients.NewERP(cfg.UpstreamERP, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret); hr.Enabled() {
		hrDirectory = hr
		go runHRTechnicianSyncLoop(ctx, st, hr, cfg.TechnicianDepartments, time.Hour)
	} else {
		log.Printf("mes: UPSTREAM_ERP unset — technicians follow HR events only, no roster catch-up")
	}

	// Machines are registered from Finance's fixed assets.
	var financeAssets handlers.FinanceAssets
	if fin := clients.NewFinance(cfg.UpstreamFinance, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret); fin.Enabled() {
		financeAssets = fin
	}

	// Units come from Finance's catalogue when UPSTREAM_FINANCE is set.
	go clients.StartUnitRefresh(ctx, cfg.UpstreamFinance, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret, cfg.UnitsRefreshInterval, slog.Default())

	if len(cfg.KafkaBrokers) > 0 {
		kc := consumer.New(consumer.Config{
			Brokers:          cfg.KafkaBrokers,
			GroupID:          cfg.KafkaConsumerGroup,
			SupplyChainTopic: cfg.KafkaSupplyChainTopic,
			QualityTopic:     cfg.KafkaQualityTopic,
			OperationsTopic:  cfg.KafkaOperationsTopic,

			TechnicianDepartments: cfg.TechnicianDepartments,
		}, st)
		go func() {
			for {
				if err := kc.Run(ctx); err != nil {
					log.Printf("kafka consumer stopped: %v", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
				}
			}
		}()
	}
	defer bus.Close()

	if bus.Enabled() {
		pub := outbox.NewPublisher(outboxStore, bus)
		go pub.Run(ctx)
		go func() {
			if err := st.PublishLineMachines(ctx); err != nil {
				log.Printf("mes: machines on lines not announced: %v", err)
			}
		}()
	}

	// Preventive maintenance has to run somewhere. It lived only in the
	// mes-jobs daemon, which ships in this image but is not its entrypoint, so
	// a deployment of the server alone never marked a schedule overdue or
	// raised its work order. The job takes an advisory lock, so this loop, a
	// separate mes-jobs and the admin route can all run without doubling up.
	if cfg.PMSyncInterval > 0 {
		go runPMSyncLoop(ctx, st, cfg.PMSyncInterval)
	} else {
		log.Printf("mes: MES_PM_SYNC_INTERVAL=0 — preventive maintenance sync disabled in the server")
	}

	var verifier *authclient.Verifier
	if cfg.AuthMode == "jwt" {
		verifier = authclient.NewVerifier(authclient.Options{
			JWKSURL:  cfg.JWKSURL,
			Issuer:   cfg.JWTIssuer,
			Audience: cfg.Audience,
		})
		// Tolerate transient JWKS failure on boot. A hard exit here turns an
		// auth service redeploy into a crash loop for this service, and the
		// container never gets far enough to serve /health — which reads as
		// "mes is down" rather than "auth was briefly unavailable".
		bootstrapJWKS(verifier)
		go jwksRefreshLoop(ctx, verifier)
	}

	platformAuth := middleware.NewPlatformAuth(middleware.PlatformAuthOptions{
		Mode:     cfg.AuthMode,
		Verifier: verifier,
	})

	if cfg.AuthMode == "jwt" && cfg.ServiceClientSecret != "" {
		go registerPermissionsLoop(ctx, cfg)
	} else if cfg.AuthMode == "jwt" {
		log.Printf("mes: SERVICE_CLIENT_SECRET unset — skipping permissions registration")
	}

	var bridge *integrations.Bridge
	if cfg.IntegrationsEnabled {
		bridge = &integrations.Bridge{
			Warehouse: clients.NewWarehouse(cfg.UpstreamWarehouse, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret),
			QC:        clients.NewQualityControl(cfg.UpstreamQC, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret),
			SCM:       clients.NewSCM(cfg.UpstreamSCM, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret),
			Store:     st,
			Cfg: integrations.Config{
				AutoWarehouseOnComplete: cfg.AutoWarehouseOnRunComplete,
				AutoQCOnComplete:        cfg.AutoQCOnRunComplete,
				AutoValidateBatch:       cfg.AutoValidateBatchWithSCM,
			},
		}
	}

	var approvalGates *approvals.Gates
	if cfg.ApprovalChainsFromDB {
		// A chainstore that cannot start would leave the approvals on rules
		// nobody is editing any more; refuse to start instead of guessing.
		seedCtx, seedCancel := context.WithTimeout(context.Background(), 30*time.Second)
		var gerr error
		approvalGates, gerr = approvals.New(seedCtx, pool)
		seedCancel()
		if gerr != nil {
			slog.Error("approval chains: cannot start", "err", gerr)
			os.Exit(1)
		}
		slog.Info("approval chains: stored chains on (APPROVAL_CHAINS_FROM_DB)")
	}

	api := &handlers.API{Chains: approvalGates, Cfg: cfg, Store: st, Audit: auditStore, Bus: bus, Pool: pool, Bridge: bridge, HR: hrDirectory, Finance: financeAssets}
	if wh := clients.NewWarehouse(cfg.UpstreamWarehouse, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret); wh.Enabled() {
		api.StoresDepartments = wh
	}
	router := handlers.NewRouter(handlers.RouterDeps{
		API:          api,
		Audit:        auditStore,
		PlatformAuth: platformAuth,
		CORSOrigins:  cfg.CORSOrigins,
		StrictRBAC:   cfg.StrictRBAC(),
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("mes listening on :%s (aud=%s integrations=%v)", cfg.Port, cfg.Audience, cfg.IntegrationsEnabled)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	// After the server drains (no more requests to audit), before the
	// deferred pool.Close.
	_ = auditStore.Close(shutdownCtx)
}

// bootstrapJWKS performs the initial JWKS fetch with exponential backoff so a
// transient failure (auth cold start, redeploy, network blip) does not kill the
// container. Budget ~2 minutes; returns once keys are loaded or the budget is
// spent, and the caller starts the refresh loop either way.
func bootstrapJWKS(v *authclient.Verifier) {
	backoff := time.Second
	const (
		maxBackoff   = 15 * time.Second
		totalBudget  = 2 * time.Minute
		perAttemptTO = 10 * time.Second
	)
	deadline := time.Now().Add(totalBudget)
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(context.Background(), perAttemptTO)
		err := v.Refresh(attemptCtx)
		cancel()
		if err == nil {
			log.Printf("jwks bootstrap ok (attempt %d)", attempt)
			return
		}
		if time.Now().After(deadline) {
			log.Printf("jwks bootstrap budget exhausted after %d attempts; continuing with empty key set: %v", attempt, err)
			return
		}
		log.Printf("jwks bootstrap failed (attempt %d), retrying in %s: %v", attempt, backoff, err)
		time.Sleep(backoff)
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

// jwksRefreshLoop keeps the key set current at two speeds: the steady rotation
// interval once keys are loaded, and a much shorter one while the set is empty.
// Empty is not a mild degradation — every authenticated request fails closed —
// so recovery has to be seconds, not a quarter of an hour.
func jwksRefreshLoop(ctx context.Context, v *authclient.Verifier) {
	const (
		steadyInterval   = 15 * time.Minute
		degradedInterval = 15 * time.Second
	)
	for {
		wait := steadyInterval
		if !v.HasKeys() {
			wait = degradedInterval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		hadKeys := v.HasKeys()
		refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := v.Refresh(refreshCtx)
		cancel()
		switch {
		case err != nil && hadKeys:
			// Previous key set is still in memory; tokens keep verifying.
			log.Printf("jwks refresh failed; serving with the previous key set: %v", err)
		case err != nil:
			log.Printf("jwks still unavailable; all authenticated requests are being rejected: %v", err)
		case !hadKeys:
			log.Printf("jwks recovered; token verification restored")
		}
	}
}

// runPMSyncLoop runs the preventive-maintenance sync once shortly after boot,
// then every interval until ctx ends. The first run waits a minute so a crash
// loop does not hammer the database with syncs.
func runPMSyncLoop(ctx context.Context, st *store.Store, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		created, overdue, err := jobs.SyncPreventiveMaintenance(ctx, st)
		if err != nil {
			log.Printf("mes: preventive maintenance sync: %v", err)
		} else if created > 0 || overdue > 0 {
			log.Printf("mes: preventive maintenance sync: %d work orders raised, %d schedules overdue", created, overdue)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runHRTechnicianSyncLoop pulls HR's maintenance roster a minute after boot,
// then every interval until ctx ends.
func runHRTechnicianSyncLoop(ctx context.Context, st *store.Store, hr jobs.RosterSource, departments []string, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		written, deactivated, err := jobs.SyncTechniciansFromHR(ctx, st, hr, departments)
		if err != nil {
			log.Printf("mes: technicians from HR: %v", err)
		} else if deactivated > 0 {
			log.Printf("mes: technicians from HR: %d applied, %d no longer in %v", written, deactivated, departments)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
