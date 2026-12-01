package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alariczz/bedwyn/internal/gateway"
)

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func run() error {
	addr := flag.String("listen", env("BEDWYN_ADDR", "127.0.0.1:8080"), "HTTP listen address")
	version := flag.Bool("version", false, "print the Bedwyn version")
	flag.Parse()
	if *version {
		fmt.Println("bedwyn", gateway.Version)
		return nil
	}
	cfg := gateway.Config{
		AdminToken:  os.Getenv("BEDWYN_ADMIN_TOKEN"),
		Clients:     map[string]string{},
		UpstreamURL: env("BEDWYN_UPSTREAM_URL", "http://127.0.0.1:18081"),
		CatalogFile: env("BEDWYN_CATALOG_FILE", ".local/openapi/catalog.json"),
	}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if name, ok := strings.CutPrefix(key, "BEDWYN_CLIENTS_"); ok {
			id := strings.ToLower(name)
			if _, dup := cfg.Clients[id]; dup {
				return errors.New("duplicate case-insensitive service identity")
			}
			cfg.Clients[id] = value
		}
	}
	gw, err := gateway.New(cfg)
	if err != nil {
		return err
	}
	defer gw.Close()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Handler:           gw,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       45 * time.Second,
		WriteTimeout:      50 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("Bedwyn %s listening on http://%s", gateway.Version, ln.Addr())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(deadline); err != nil {
			return srv.Close()
		}
		return nil
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
