package main

import (
	"context"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/logging"
	"github.com/maoyanluo/game-tunnel/internal/server"
)

func main() {
	configPath := flag.String("config", "config.json", "path to the server JSON configuration")
	flag.Parse()

	logFile, logPath, err := logging.OpenBesideExecutable("game-tunnel-server.log")
	if err != nil {
		fallback := log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds)
		fallback.Printf("FATAL: %v", err)
		os.Exit(1)
	}
	defer logFile.Close()

	logger := log.New(io.MultiWriter(os.Stdout, logFile), "", log.LstdFlags|log.Lmicroseconds)
	logger.Printf("game-tunnel-server version %s", buildinfo.Version)
	logger.Printf("log file: %s", logPath)
	logger.Printf("config file: %s", *configPath)

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Printf("FATAL: %v", err)
		os.Exit(1)
	}
	srv, err := server.New(cfg, logger)
	if err != nil {
		logger.Printf("FATAL: %v", err)
		os.Exit(1)
	}
	for _, forward := range cfg.Forwards {
		logger.Printf("forward %q: tcp=%v udp=%v overrideType=%q", forward.Name, forward.TCPPorts, forward.UDPPorts, forward.OverrideType)
		for _, port := range forward.TCPPorts {
			logger.Printf("  TCP %d -> %s", port, cfg.TCPTarget(uint16(port)))
		}
		for _, port := range forward.UDPPorts {
			logger.Printf("  UDP %d -> %s", port, cfg.UDPTarget(uint16(port)))
		}
	}
	if cfg.WebListen != "" {
		logger.Printf("web listen: %s", cfg.WebListen)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Run(ctx); err != nil {
		logger.Printf("server stopped with error: %v", err)
		os.Exit(1)
	}
	logger.Printf("server stopped")
}
