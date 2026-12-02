// Command abb-server runs the Agents CTF Blackboard web service.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agents-ctf-blackboard/internal/config"
	"agents-ctf-blackboard/internal/httpapi"
	"agents-ctf-blackboard/internal/hub"
	"agents-ctf-blackboard/internal/service"
	"agents-ctf-blackboard/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "abb:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromFlagsEnv(os.Args[1:])
	if err != nil {
		return err
	}
	if cfg.ShowVersion {
		fmt.Println(config.Version)
		return nil
	}
	if cfg.Healthcheck {
		return healthcheck(cfg.Listen)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	st, err := store.Open(cfg.DBPath, cfg.ArtifactsDir)
	if err != nil {
		return err
	}
	defer st.Close()

	h := hub.New()
	svc, err := service.New(st, h, cfg, logger)
	if err != nil {
		return err
	}
	if err := svc.Bootstrap(context.Background()); err != nil {
		return err
	}
	if err := svc.SweepOrphans(context.Background()); err != nil {
		logger.Warn("artifact sweep failed", "err", err)
	}

	srv := httpapi.New(cfg, svc, logger)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听失败: %w", err)
	}

	fmt.Println()
	fmt.Printf("  Agents CTF Blackboard v%s\n", config.Version)
	fmt.Printf("  监听   %s\n", cfg.Listen)
	fmt.Printf("  数据   %s\n", cfg.DBPath)
	fmt.Printf("  附件   %s\n", cfg.ArtifactsDir)
	if cfg.PublicURL != "" {
		fmt.Printf("  对外   %s\n", cfg.PublicURL)
	}
	fmt.Printf("  Cookie Secure=%v  可信反代=%v\n", cfg.CookieSecure, cfg.TrustedProxies)
	fmt.Println()
	fmt.Println("  Ctrl+C 停止服务。")
	fmt.Println()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			return err
		}
	case <-ctx.Done():
	}

	logger.Info("正在关闭…")
	h.CloseAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("关闭失败: %w", err)
	}
	logger.Info("已停止")
	return nil
}

// healthcheck probes the local /healthz so container orchestrators (Docker
// HEALTHCHECK, compose depends_on) can wait for readiness without curl.
func healthcheck(listen string) error {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", res.Status)
	}
	return nil
}
