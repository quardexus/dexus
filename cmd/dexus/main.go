// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Command dexus is the standalone Dexus API gateway with an optional
// interactive TUI (it falls back to headless mode when no TTY is present).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/quardexus/dexus/consoleui"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/consoleout"
	"github.com/quardexus/dexus/internal/version"
	dexussrv "github.com/quardexus/dexus/server"
)

type dynamicDateWriter struct {
	w io.Writer
}

func (d *dynamicDateWriter) Write(p []byte) (int, error) {
	timestamp := time.Now().Format("[2006-01-02 15:04:05]")
	return d.w.Write([]byte(fmt.Sprintf("%s %s", timestamp, p)))
}

func main() {
	configFile := flag.String("config", config.DefaultConfigFile, "Path to configuration file")
	versionFlag := flag.Bool("version", false, "Print version and exit")
	noTUI := flag.Bool("no-tui", false, "Disable interactive TUI (plain log output)")
	flag.Parse()

	if flag.Arg(0) == "plexus" {
		if err := plexusCommand(*configFile, flag.Args()[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() > 0 { // a mistyped command must not start a gateway
		fmt.Fprintf(os.Stderr, "Error: unknown command %q\n", flag.Arg(0))
		flag.Usage()
		os.Exit(2)
	}

	if *versionFlag {
		fmt.Println(version.FullInfo())
		os.Exit(0)
	}

	fmt.Println("")
	fmt.Println(version.Info())
	fmt.Println("---------------------")

	stdout := new(consoleout.Output).To(os.Stdout)
	log.SetFlags(0)
	log.SetOutput(&dynamicDateWriter{w: stdout})

	cfg, err := config.LoadFromFile(*configFile)
	if err != nil {
		log.Fatalf("Configuration loading error: %v", err)
	}
	if err := cfg.Server.ValidateExposure(); err != nil {
		log.Fatalf("Unsafe server configuration: %v", err)
	}

	log.Printf("[INFO] Configuration loaded from %s. Found %d module(s).", *configFile, len(cfg.Modules))
	for _, module := range cfg.Modules {
		autostartStatus := "manual"
		if module.Autostart {
			autostartStatus = "autostart"
		}
		log.Printf("[INFO]   › %s (%s)", module.Name, autostartStatus)
	}

	// Detect whether to use interactive TUI: enabled when input and output are a
	// terminal and --no-tui is not set.
	useTUI := !*noTUI && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	if useTUI {
		consoleui.EnableModuleEnvironment()
	}

	engine := dexussrv.New(cfg)
	httpServer := &http.Server{
		Addr:    cfg.Server.ListenAddress(),
		Handler: engine,
		// A client that never ends its request must not hold a connection for ever.
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	// Opened before the TUI owns the terminal and before any module starts.
	listener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		log.SetOutput(os.Stderr)
		log.Fatalf("Server startup error: %v", err)
	}

	engineLog := new(consoleui.Log)
	if useTUI {
		// Nothing but the TUI writes on its screen; it shows this log on request.
		engine.SetConsoleMode(true)
		log.SetOutput(&dynamicDateWriter{w: engineLog})
	}

	if cfg.Server.PlexusListen != "" {
		if err := openPlexus(engine, cfg); err != nil {
			log.Printf("[ERROR] Plexus is off: %v", err)
		}
	}

	// Start autostart modules after TUI mode is configured.
	engine.StartAutoStart()

	tuiCtx, endTUI := context.WithCancel(context.Background())
	defer endTUI()
	failed := serve(httpServer, listener, endTUI)
	var serverErr error

	// A closed terminal must not leave the modules running. Under nohup it is not
	// the end.
	quit := make(chan os.Signal, 1)
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(quit, syscall.SIGHUP)
	}
	if useTUI {
		go func() { <-quit; endTUI() }()
		err := consoleui.Run(engine, consoleui.Options{Title: "Dexus", Version: version.GetVersion(), AltScreen: true, Context: tuiCtx, Log: engineLog})
		select {
		case serverErr = <-failed:
		default:
			if err != nil {
				fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
			}
		}
		// TUI exited — restore logging and shut down.
		log.SetOutput(stdout)
		doShutdown(engine, httpServer)
	} else {
		// Headless mode: wait for OS signal.
		log.Printf("[INFO] Dexus API Gateway listening on %s", cfg.Server.ListenAddress())
		log.Printf("[INFO] Tip: run without --no-tui in an interactive terminal for the TUI.")
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		select {
		case <-quit:
		case serverErr = <-failed:
		}
		doShutdown(engine, httpServer)
	}
	if serverErr != nil {
		log.SetOutput(os.Stderr)
		log.Fatalf("Server error: %v", serverErr)
	}
}

// serve reports a failure and ends the TUI, which then restores the terminal.
func serve(httpServer *http.Server, listener net.Listener, endTUI func()) <-chan error {
	failed := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			failed <- err
			endTUI()
		}
	}()
	return failed
}

func doShutdown(engine *dexussrv.Server, httpServer *http.Server) {
	log.Println("[INFO] Shutting down Dexus...")
	engine.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("[ERROR] Forced shutdown: %v", err)
	}
	log.Println("[INFO] Goodbye.")
}
