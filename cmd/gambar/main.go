// Command gambar is a small image host for agents: upload an image, get a link.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/ocr"
	"github.com/varomnrg/gambar/internal/queue"
	"github.com/varomnrg/gambar/internal/stats"
	"github.com/varomnrg/gambar/internal/store"
	"github.com/varomnrg/gambar/internal/web"
)

var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "gambar:", err)
			os.Exit(1)
		}
	case "version", "--version", "-v":
		fmt.Println("gambar", version)
	default:
		fmt.Fprintln(os.Stderr, "usage: gambar [serve|version]")
		os.Exit(2)
	}
}

func serve() error {
	core.Version = version
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open data: %w", err)
	}
	defer st.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.OperatorToken != "" {
		if err := st.SeedToken(ctx, "operator", cfg.OperatorToken); err != nil {
			return err
		}
	}
	app := &core.App{Cfg: cfg, St: st, Log: log, Stats: stats.New(st, cfg.PrivateBaseURL, cfg.PublicBaseURL)}
	app.Queue = queue.New(st, ocr.Reader{Program: cfg.OCR, Langs: cfg.OCRLangs}, log)
	srv := web.New(app)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); app.Queue.Run(ctx) }()
	go func() { defer wg.Done(); app.Stats.Run(ctx) }()

	servers := []*http.Server{{Addr: cfg.PrivateAddr, Handler: srv.Private(), ReadHeaderTimeout: 10 * time.Second}}
	if cfg.PublicAddr != "" {
		servers = append(servers, &http.Server{Addr: cfg.PublicAddr, Handler: srv.Public(), ReadHeaderTimeout: 10 * time.Second})
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		log.Info("listening", "addr", s.Addr)
		go func(s *http.Server) {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(s)
	}
	select {
	case err = <-errc:
		stop()
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shut)
	}
	wg.Wait()
	return err
}
