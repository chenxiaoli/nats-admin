package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/chenxiaoli/nats-admin/internal/api"
	"github.com/chenxiaoli/nats-admin/internal/api/handler"
	"github.com/chenxiaoli/nats-admin/internal/config"
	"github.com/chenxiaoli/nats-admin/internal/credential"
	"github.com/chenxiaoli/nats-admin/internal/db"
	"github.com/chenxiaoli/nats-admin/internal/jetstream"
	"github.com/chenxiaoli/nats-admin/internal/monitor"
	"github.com/chenxiaoli/nats-admin/internal/operator"
	"github.com/chenxiaoli/nats-admin/internal/tenant"
	"github.com/google/uuid"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/bcrypt"
)

func runServer() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Migrate before serving: a binary that expects columns the database
	// does not have yet would fail every request. golang-migrate takes a
	// postgres advisory lock, so concurrent replicas serialize here.
	if cfg.AutoMigrate {
		log.Printf("applying migrations to %s", redactDSN(cfg.DatabaseURL))
		if err := runMigrate([]string{"up", cfg.DatabaseURL}); err != nil {
			return fmt.Errorf("auto-migrate: %w", err)
		}
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("pgx pool: %w", err)
	}
	defer pool.Close()

	op, err := operator.LoadFromEnv()
	if err != nil {
		return fmt.Errorf("operator: %w", err)
	}

	if cfg.ResolverDir != "" {
		if err := seedSystemAccountJWT(cfg, op); err != nil {
			log.Printf("warn: seed system account jwt: %v", err)
		}
	}

	sysConn, err := connectSystemAccount(cfg)
	if err != nil {
		log.Printf("warn: system account connection failed: %v (supervisor will retry)", err)
		sysConn = nil
	}
	res := tenant.NewResolver(sysConn, op)
	if sysConn != nil {
		if err := pushSystemAccountJWT(ctx, cfg, op, res); err != nil {
			log.Printf("warn: push system account jwt to cluster: %v", err)
		}
	}

	tenantSvc := tenant.NewService(tenant.NewRepository(pool), res, op, cfg.MasterKey)
	credSvc := credential.NewService(credential.NewPgRepository(pool), tenantSvc, op, cfg.MasterKey)

	jsMgr := jetstream.NewManager(cfg.NATSURL)
	defer jsMgr.Close()
	jsAdmin := jetstream.NewAdmin(jsMgr, func(ctx context.Context, tenantID uuid.UUID) (string, string, error) {
		akp, err := tenantSvc.AccountKeyPair(ctx, tenantID)
		if err != nil {
			return "", "", err
		}
		userJWT, userSeed, err := mintBackendUser(akp, "admin")
		if err != nil {
			return "", "", err
		}
		return userJWT, userSeed, nil
	}, func(ctx context.Context, tenantID uuid.UUID) error {
		t, err := tenantSvc.Get(ctx, tenantID)
		if err != nil {
			return err
		}
		return tenantSvc.PushAccountJWT(ctx, tenantID, t.AccountJWT)
	})

	mon := monitor.NewMonitor(sysConn)
	monHub := monitor.NewHub(mon)
	go monHub.Start()
	defer monHub.Stop()
	defer mon.Stop()
	if err := mon.Start(ctx); err != nil {
		log.Printf("warn: monitor start failed: %v", err)
	}

	go superviseSysConn(ctx, cfg, res, mon, sysConn)
	go runReconcile(ctx, tenantSvc, res, cfg.ReconcileInterval)

	adminHash, err := bcrypt.GenerateFromPassword([]byte(cfg.AdminPassword), 12)
	if err != nil {
		return fmt.Errorf("bcrypt admin password: %w", err)
	}

	router := api.NewRouter(api.Deps{
		Pool:       pool,
		JWTSecret:  cfg.JWTSecret,
		APIKeys:    cfg.APIKeys,
		Auth:       handler.NewAuthHandler(cfg.AdminUsername, string(adminHash), cfg.JWTSecret, cfg.JWTExpiry),
		Tenants:    handler.NewTenantsHandler(tenantSvc),
		Creds:      handler.NewCredentialsHandler(credSvc),
		JS:         handler.NewJetStreamHandler(jsAdmin),
		Mon:        handler.NewMonitorHandler(mon, monHub, tenantSvc, res),
		FrontendFS: mustSub(frontendFS, "frontend_dist"),
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		shutdownCtx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("listening on :%s", cfg.Port)
	return srv.ListenAndServe()
}

func connectSystemAccount(cfg *config.Config) (*nats.Conn, error) {
	sakp, err := nkeys.FromSeed([]byte(cfg.SysAccountSeed))
	if err != nil {
		return nil, fmt.Errorf("parse sys account seed: %w", err)
	}
	saPub, _ := sakp.PublicKey()

	ukp, err := nkeys.CreateUser()
	if err != nil {
		return nil, fmt.Errorf("create sys user nkey: %w", err)
	}
	uPub, _ := ukp.PublicKey()
	uSeed, _ := ukp.Seed()

	claims := jwt.NewUserClaims(uPub)
	claims.Name = "sys"
	claims.IssuerAccount = saPub
	claims.Permissions = jwt.Permissions{
		Pub: jwt.Permission{Allow: []string{">"}},
		Sub: jwt.Permission{Allow: []string{">"}},
	}
	sysUserJWT, err := claims.Encode(sakp)
	if err != nil {
		return nil, fmt.Errorf("sign sys user jwt: %w", err)
	}

	return nats.Connect(cfg.NATSURL,
		nats.UserJWTAndSeed(sysUserJWT, string(uSeed)),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.RetryOnFailedConnect(true),
		nats.Timeout(5*time.Second),
	)
}

// superviseSysConn redials the system account connection when it is
// permanently closed (e.g. auth rejected after an operator change) and
// re-attaches the resolver and monitor to the new conn.
func superviseSysConn(ctx context.Context, cfg *config.Config, res *tenant.Resolver, mon *monitor.Monitor, conn *nats.Conn) {
	for {
		select {
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
			return
		case <-time.After(5 * time.Second):
		}
		if conn != nil && !conn.IsClosed() {
			continue
		}
		nc, err := connectSystemAccount(cfg)
		if err != nil {
			res.SetLastError(err.Error())
			continue
		}
		conn = nc
		res.SetConn(nc)
		mon.SetConn(nc)
		if err := mon.Restart(ctx); err != nil {
			log.Printf("warn: monitor restart after redial: %v", err)
		}
		log.Printf("system account connection re-established")
	}
}

// runReconcile pushes all active tenant JWTs immediately, then on every
// tick. Full re-push (not delta) on purpose: the resolver dir is the
// server's truth and can lose files without the DB knowing.
func runReconcile(ctx context.Context, svc *tenant.Service, res *tenant.Resolver, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	run := func() {
		results, err := svc.ReconcileAll(ctx)
		if err != nil {
			log.Printf("warn: reconcile failed: %v", err)
			return
		}
		failed := 0
		for _, r := range results {
			if !r.OK {
				failed++
				log.Printf("reconcile: push %s (%s) failed: %s", r.Name, r.AccountPublicKey, r.Error)
			}
		}
		res.SetLastReconcileAt(time.Now().UTC())
		log.Printf("reconcile: pushed %d tenant jwt(s) (%d failed)", len(results)-failed, failed)
	}
	run()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

func seedSystemAccountJWT(cfg *config.Config, op *operator.Operator) error {
	sakp, err := nkeys.FromSeed([]byte(cfg.SysAccountSeed))
	if err != nil {
		return fmt.Errorf("parse sys account seed: %w", err)
	}
	saPub, _ := sakp.PublicKey()

	claims := jwt.NewAccountClaims(saPub)
	claims.Name = "SYS"
	claims.DefaultPermissions = jwt.Permissions{
		Pub: jwt.Permission{Allow: []string{">"}},
		Sub: jwt.Permission{Allow: []string{">"}},
	}
	sysJWT, err := op.SignAccountClaims(claims)
	if err != nil {
		return fmt.Errorf("sign system account jwt: %w", err)
	}

	if err := os.MkdirAll(cfg.ResolverDir, 0o755); err != nil {
		return fmt.Errorf("mkdir resolver dir: %w", err)
	}
	path := filepath.Join(cfg.ResolverDir, saPub+".jwt")
	existing, readErr := os.ReadFile(path)
	if readErr == nil && string(existing) == sysJWT {
		return nil
	}
	if err := os.WriteFile(path, []byte(sysJWT), 0o644); err != nil {
		return fmt.Errorf("write system jwt: %w", err)
	}
	log.Printf("seeded system account jwt → %s", path)
	return nil
}

func pushSystemAccountJWT(ctx context.Context, cfg *config.Config, op *operator.Operator, res *tenant.Resolver) error {
	sakp, err := nkeys.FromSeed([]byte(cfg.SysAccountSeed))
	if err != nil {
		return fmt.Errorf("parse sys account seed: %w", err)
	}
	saPub, _ := sakp.PublicKey()

	claims := jwt.NewAccountClaims(saPub)
	claims.Name = "SYS"
	claims.DefaultPermissions = jwt.Permissions{
		Pub: jwt.Permission{Allow: []string{">"}},
		Sub: jwt.Permission{Allow: []string{">"}},
	}
	sysJWT, err := op.SignAccountClaims(claims)
	if err != nil {
		return fmt.Errorf("sign system account jwt: %w", err)
	}

	if err := res.Push(ctx, sysJWT); err != nil {
		return fmt.Errorf("push: %w", err)
	}
	log.Printf("pushed system account jwt (%s) to cluster", saPub)
	return nil
}

func mintBackendUser(akp nkeys.KeyPair, name string) (string, string, error) {
	ukp, err := nkeys.CreateUser()
	if err != nil {
		return "", "", fmt.Errorf("create user nkey: %w", err)
	}
	uPub, _ := ukp.PublicKey()
	uSeed, _ := ukp.Seed()

	apub, _ := akp.PublicKey()
	claims := jwt.NewUserClaims(uPub)
	claims.Name = name
	claims.IssuerAccount = apub
	claims.Permissions = jwt.Permissions{
		Pub: jwt.Permission{Allow: []string{">"}},
		Sub: jwt.Permission{Allow: []string{">"}},
	}
	userJWT, err := claims.Encode(akp)
	if err != nil {
		return "", "", fmt.Errorf("sign user jwt: %w", err)
	}
	return userJWT, string(uSeed), nil
}

func mustSub(fsys embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// redactDSN masks the password so a DSN can be logged.
func redactDSN(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
			return u.String()
		}
		return dsn
	}
	return regexp.MustCompile(`password=[^ ]+`).ReplaceAllString(dsn, "password=REDACTED")
}
