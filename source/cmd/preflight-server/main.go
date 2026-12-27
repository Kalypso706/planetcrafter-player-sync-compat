package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"planetcrafter-player-sync/internal/service"
)

const defaultAddress = "127.0.0.1:18495"

func validListenAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return false
	}
	for _, digit := range port {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number != 0
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Minute,
		WriteTimeout:      11 * time.Minute,
		IdleTimeout:       45 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func serve(ctx context.Context, address, stateDir string, behindProxy bool) error {
	if !validListenAddress(address) {
		return errors.New("the preparation listener must use a literal loopback address and a valid port")
	}
	if !filepath.IsAbs(stateDir) {
		return errors.New("use -state with an absolute path to a private directory dedicated to preparation")
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	newHandler := service.NewPreflightHandler
	if behindProxy {
		newHandler = service.NewPreflightProxyHandler
	}
	handler, err := newHandler(stateDir)
	if err != nil {
		return err
	}
	server := newServer(service.NewPresenceHandler(handler, behindProxy))
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	log.Printf("event=listen address=%s", address)
	select {
	case err := <-result:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Print("event=shutdown_deadline")
			_ = server.Close()
			return err
		}
		return nil
	}
}

func main() {
	address := flag.String("listen", defaultAddress, "loopback HTTP address behind the HTTPS reverse proxy")
	stateDir := flag.String("state", "", "absolute path to the private, disposable session directory")
	behindProxy := flag.Bool("behind-proxy", false, "trust the locally configured reverse proxy for client rate limiting")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, *address, *stateDir, *behindProxy); err != nil {
		log.Fatalf("event=service_error error=%v", err)
	}
}
