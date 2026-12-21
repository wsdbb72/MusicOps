// Command apple-music-wrapper runs the optional Apple Music decryption
// wrapper. Configuration is environment-only so credentials never appear in
// process arguments: MUSICOPS_WRAPPER_LISTEN, MUSICOPS_WRAPPER_ACCOUNT_URL,
// MUSICOPS_WRAPPER_ACCOUNT_TOKEN and MUSICOPS_WRAPPER_DECRYPT_URL.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
)

func main() {
	cfg, err := applemusicwrapper.ConfigFromEnv(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "apple-music-wrapper: invalid configuration:", err)
		os.Exit(2)
	}
	listen := flag.String("listen", cfg.Listen, "listen address (loopback, private or container wildcard)")
	healthcheck := flag.Bool("healthcheck", false, "probe the local /healthz endpoint and exit")
	flag.Parse()

	cfg.Listen = *listen
	if err := applemusicwrapper.ValidateListen(cfg.Listen); err != nil {
		fmt.Fprintln(os.Stderr, "apple-music-wrapper: invalid listen address:", err)
		os.Exit(2)
	}
	if *healthcheck {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := applemusicwrapper.Healthcheck(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "apple-music-wrapper: unhealthy:", err)
			os.Exit(1)
		}
		return
	}

	logger := log.New(os.Stderr, "apple-music-wrapper ", log.LstdFlags)
	// Log only capability booleans, never URLs, tokens or cookies.
	logger.Printf("listening=%s account_configured=%t decrypt_configured=%t",
		cfg.Listen, cfg.AccountURL != "", cfg.DecryptURL != "")
	server := applemusicwrapper.New(cfg, nil, logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := server.Serve(ctx); err != nil {
		logger.Println("server stopped:", err)
		os.Exit(1)
	}
}
