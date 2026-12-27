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
	"path/filepath"
	"syscall"
	"time"

	"planetcrafter-player-sync/internal/desktop"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "operator" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := runOperator(ctx, os.Args[2:], os.Stdout)
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "support" {
		fmt.Fprintln(os.Stderr, "AI Support commands are unavailable.")
		os.Exit(1)
		return
	}
	listen := flag.String("listen", defaultMonitorAddress, "IPv4 loopback listen address")
	dir := flag.String("state-dir", "", "desktop settings directory")
	root := flag.String("root", "", "initial BepInEx or game directory")
	central := flag.String("server", "", "initial Player Sync service origin")
	updateRoot := flag.String("desktop-update-root", "", "private desktop launcher working directory")
	supervised := flag.Bool("desktop-update-supervised", false, "stop the monitor when the launcher closes its lifetime pipe")
	flag.Bool("no-browser", true, "accepted for compatibility, the monitor runs without a browser")
	flag.Parse()
	if *dir == "" {
		conf, err := os.UserConfigDir()
		if err != nil {
			log.Fatal(err)
		}
		*dir = filepath.Join(conf, "PlanetCrafterPlayerSync")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || host != "127.0.0.1" {
		log.Fatal("listener must use 127.0.0.1 with a port")
	}
	listener, err := net.Listen("tcp4", *listen)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !*supervised {
		*updateRoot = ""
	} else {
		go func() {
			// The launcher owns the write side and closes it during shutdown.
			_, _ = os.Stdin.Read(make([]byte, 1))
			stop()
		}()
	}
	app, err := desktop.New(desktop.Options{
		AutoProvision: true,
		Dir:           *dir, Root: *root, Server: *central, Address: address,
		DesktopUpdateRoot: *updateRoot, DesktopUpdateStop: stop,
	})
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	app.Start(ctx)
	fmt.Printf("PlanetCrafter Player Sync monitor is running on %s\n", address)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	// Serve returns as soon as Shutdown closes the listener. Let active requests finish.
	<-done
}
