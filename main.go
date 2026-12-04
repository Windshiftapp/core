package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	_ "time/tzdata"

	"windshift/internal/auth"
	"windshift/internal/config"
	"windshift/internal/database"
	"windshift/internal/health"
	"windshift/internal/internalhttp"
	"windshift/internal/logger"
	"windshift/internal/middleware"
	"windshift/internal/server"
	"windshift/internal/tui"
	"windshift/internal/utils"

	"charm.land/wish/v2"
	"charm.land/wish/v2/activeterm"
	wishbubbletea "charm.land/wish/v2/bubbletea"
	"charm.land/wish/v2/logging"
	"github.com/charmbracelet/ssh"
)

//go:embed all:frontend/dist
var frontendFiles embed.FS

//go:embed assets/banner.txt
var bannerArt string

const colorTeal = "\033[38;5;37m"
const colorReset = "\033[0m"

func printBanner() {
	fmt.Print(colorTeal)
	fmt.Print(bannerArt)
	fmt.Print(colorReset)
	fmt.Println()
	fmt.Println(colorTeal + "                                      W I N D S H I F T" + colorReset)
	fmt.Println("                                   Work Management Platform")
	fmt.Println()
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		tlsCert := os.Getenv("TLS_CERT")
		directTLS := tlsCert != "" && os.Getenv("TLS_KEY") != ""

		explicitTarget := len(os.Args) > 2
		target := internalhttp.BaseURL(os.Getenv("HOST"), os.Getenv("PORT"), os.Getenv("WINDSHIFT_CONTEXT_PATH"), directTLS) + "/readyz"
		if explicitTarget {
			target = os.Args[2]
		}

		// An inferred listener probe dials directly; an explicit remote URL keeps
		// the default proxy-aware client unless a direct-TLS certificate is
		// pinned.
		certPath := ""
		if directTLS {
			certPath = tlsCert
		}
		client, clientErr := internalhttp.ProbeClient(explicitTarget, certPath, 5*time.Second)
		if clientErr != nil {
			fmt.Fprintln(os.Stderr, clientErr)
			os.Exit(1)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := health.Probe(ctx, client, target)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	shutdownChan := make(chan os.Signal, 1)
	signal.Notify(shutdownChan, os.Interrupt, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	cfg := config.Load(frontendFiles, shutdownChan)

	logger.Init(cfg.Logging.Level, cfg.Logging.Format)
	memoryBudget, err := config.ResolveMemoryBudget(cfg.Memory.LimitMB)
	if err != nil {
		slog.Error("invalid memory configuration", "error", err)
		os.Exit(1)
	}
	debug.SetMemoryLimit(memoryBudget.GoLimitBytes)
	slog.Info("memory budget configured",
		"process_limit_mb", memoryBudget.ProcessLimitMB,
		"go_limit_bytes", memoryBudget.GoLimitBytes,
		"cache_limit_mb", memoryBudget.CacheLimitMB)

	utils.SetAllowLocalConnections(cfg.AllowLocalConnections)
	if !cfg.AllowLocalConnections {
		slog.Info("local connections disabled: server-side HTTP clients will block loopback/private addresses")
	}

	printBanner()

	resolved, err := server.ResolveSecurityConfig(cfg)
	if err != nil {
		slog.Error("security configuration error", "error", err)
		os.Exit(1)
	}
	resolved.LogDiagnostics()

	cfg.UseProxy = resolved.UseProxy
	cfg.ProxyTrustMode = resolved.ProxyTrustMode
	cfg.AllowedHosts = resolved.AllowedHosts
	cfg.AllowedPort = resolved.AllowedPort

	srv, err := server.New(cfg)
	if err != nil {
		slog.Error("failed to create server", "error", err)
		os.Exit(1)
	}

	if err = srv.Start(); err != nil {
		slog.Error("failed to start server", "error", err)
		os.Exit(1)
	}

	var sshServer *ssh.Server
	var sshDB database.Database
	if cfg.SSH.Enabled {
		directTLS := cfg.TLSCertPath != "" && cfg.TLSKeyPath != ""
		apiURL := internalhttp.BaseURL(srv.BoundHost(), strconv.Itoa(srv.Port()), cfg.ContextPath, directTLS)
		// The TUI always uses the internal client so its bearer-authenticated
		// requests go straight to the configured listener rather than through
		// an outbound proxy.
		certPath := ""
		if directTLS {
			certPath = cfg.TLSCertPath
		}
		tuiClient, clientErr := internalhttp.Client(certPath, 10*time.Second)
		switch {
		case clientErr != nil:
			// Never fall back to the default transport: it would drop the leaf
			// pin and route authenticated TUI requests through an outbound
			// proxy. Skip the SSH server instead.
			slog.Error("SSH TUI disabled: failed to build internal client", "error", clientErr)
		case cfg.DB.PostgresConn != "":
			sshDB, err = database.NewDatabase("postgres", cfg.DB.PostgresConn, config.SSHDatabaseMaxConnections, cfg.DB.MaxWriteConns)
		default:
			sshDB, err = database.NewDatabase("sqlite3", cfg.DB.SQLitePath, config.SSHDatabaseMaxConnections, cfg.DB.MaxWriteConns)
		}
		if err != nil {
			slog.Error("failed to create SSH database connection", "error", err)
		} else if clientErr == nil {
			if registerErr := srv.RegisterDatabasePool("ssh", sshDB); registerErr != nil {
				slog.Warn("failed to register SSH database pool for diagnostics", "error", registerErr)
			}
			_, sshTokenCacheMB := config.SplitSSHCacheBudget(memoryBudget.APITokenCacheMB, true)
			tokenManager := auth.NewTokenManagerWithCacheBudget(sshDB, nil, "ssh_api_tokens", sshTokenCacheMB)

			serverOptions := make([]ssh.Option, 0, 4)
			serverOptions = append(serverOptions,
				wish.WithAddress(net.JoinHostPort(cfg.SSH.Host, cfg.SSH.Port)),
				wish.WithHostKeyPath(cfg.SSH.KeyPath),
			)

			slog.Info("SSH server starting with public key authentication enabled")
			sshAuthMiddleware := middleware.NewSSHAuthMiddleware(sshDB)
			serverOptions = append(serverOptions,
				wish.WithPublicKeyAuth(sshAuthMiddleware.PublicKeyHandler()),
				wish.WithIdleTimeout(30*time.Minute),
				wish.WithMaxTimeout(24*time.Hour),
				wish.WithMiddleware(
					wishbubbletea.Middleware(tui.NewTUIHandler(apiURL, tuiClient, tokenManager)),
					activeterm.Middleware(),
					logging.Middleware(),
				),
			)

			s, err := wish.NewServer(serverOptions...)
			if err != nil {
				slog.Error("failed to create SSH server", "error", err)
			} else {
				sshServer = s
				slog.Info("SSH TUI server starting", "host", cfg.SSH.Host, "port", cfg.SSH.Port)
				go func() {
					if err := sshServer.ListenAndServe(); err != nil && !errors.Is(err, ssh.ErrServerClosed) {
						slog.Error("SSH server error", "error", err)
					}
				}()
			}
		}
	}

	if sshServer != nil {
		slog.Info("SSH TUI available", "command", "ssh "+cfg.SSH.Host+" -p "+cfg.SSH.Port)
	}

	<-shutdownChan
	slog.Info("shutdown signal received, starting graceful shutdown")

	if sshServer != nil {
		slog.Info("shutting down SSH server")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := sshServer.Shutdown(ctx); err != nil && !errors.Is(err, ssh.ErrServerClosed) {
			slog.Error("SSH server shutdown error", "error", err)
		} else {
			slog.Info("SSH server shutdown complete")
		}
		cancel()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("server shutdown error", "error", err)
		cancel()
		if sshDB != nil {
			_ = sshDB.Close()
		}
		os.Exit(1)
	}
	cancel()

	if sshDB != nil {
		_ = sshDB.Close()
	}

	slog.Info("all servers stopped successfully")
}
