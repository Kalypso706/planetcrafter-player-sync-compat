package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func loopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func newServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 25 * time.Second, IdleTimeout: 45 * time.Second,
		WriteTimeout:   35 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
}

func main() {
	dir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	address := flag.String("listen", "127.0.0.1:48121", "HTTP(S) bind address")
	adminAddress := flag.String("admin-listen", "127.0.0.1:48122", "loopback-only maintainer HTTP listener in public mode")
	state := flag.String("state", filepath.Join(dir, "PlanetCrafterPlayerSync", "service"), "private service state directory")
	public := flag.Bool("public", false, "publish the catalogue and report intake")
	proxy := flag.Bool("behind-proxy", false, "serve HTTP behind an HTTPS reverse proxy on a private interface")
	publicHost := flag.String("public-host", "", "public hostname for Origin checks when the HTTPS proxy rewrites Host")
	cert := flag.String("tls-cert", "", "TLS certificate file")
	key := flag.String("tls-key", "", "TLS key file")
	interval := flag.Duration("github-interval", 2*time.Minute, "GitHub pull request polling interval")
	mirror := flag.Bool("registry", true, "mirror the signed add-on registry from GitHub")
	registryInterval := flag.Duration("registry-interval", 2*time.Minute, "add-on registry polling interval")
	ttl := flag.Duration("report-ttl", 14*24*time.Hour, "retention for private reports")
	flag.Parse()
	if !*public && !loopback(*address) {
		log.Fatal("a non-loopback address requires -public")
	}
	if *public && !loopback(*adminAddress) {
		log.Fatal("maintainer listener must use a loopback IP")
	}
	tls := *cert != "" && *key != ""
	if (*cert == "") != (*key == "") || (*proxy && (tls || !*public)) || (*public && !*proxy && !tls) {
		log.Fatal("public mode requires one of -behind-proxy or -tls-cert with -tls-key")
	}
	if *publicHost != "" {
		origin, err := url.Parse("https://" + *publicHost)
		if !*proxy || err != nil || origin.Host != *publicHost || origin.Hostname() == "" {
			log.Fatal("-public-host requires -behind-proxy and a hostname without any scheme or path")
		}
	}
	if *ttl < time.Minute || *interval < time.Second || *registryInterval < time.Second {
		log.Fatal("invalid report retention or GitHub polling interval")
	}
	adminToken := os.Getenv("PLAYER_SYNC_ADMIN_TOKEN")
	adminSHA := os.Getenv("PLAYER_SYNC_ADMIN_SHA256")
	githubToken := os.Getenv("PLAYER_SYNC_GITHUB_TOKEN")
	pin := os.Getenv("PLAYER_SYNC_PUBLIC_KEY")
	var digest []byte
	if adminSHA != "" {
		digest, err = hex.DecodeString(adminSHA)
		if err != nil || len(digest) != sha256.Size {
			log.Fatal("PLAYER_SYNC_ADMIN_SHA256 must contain exactly 64 hexadecimal digits")
		}
	}
	var publicKey ed25519.PublicKey
	if pin != "" {
		publicKey, err = base64.StdEncoding.DecodeString(pin)
		if err != nil || len(publicKey) != ed25519.PublicKeySize {
			log.Fatal("PLAYER_SYNC_PUBLIC_KEY must contain a base64 Ed25519 public key")
		}
	}
	if *public && (len(digest) == 0 && adminToken == "") {
		log.Fatal("public mode requires a maintainer credential")
	}
	var profileVaultKey []byte
	if value := os.Getenv("PLAYER_SYNC_PROFILE_VAULT_KEY"); value != "" {
		_ = os.Unsetenv("PLAYER_SYNC_PROFILE_VAULT_KEY")
		profileVaultKey, err = base64.StdEncoding.Strict().DecodeString(value)
		if err != nil || len(profileVaultKey) != 32 || base64.StdEncoding.EncodeToString(profileVaultKey) != value {
			clear(profileVaultKey)
			log.Fatal("PLAYER_SYNC_PROFILE_VAULT_KEY must contain a base64 32-byte key")
		}
	}
	s, err := service.New(service.Options{StateDir: *state, AdminToken: adminToken, AdminSHA256: digest,
		PublicKey: publicKey, GitHubToken: githubToken, BehindProxy: *proxy, PublicHost: *publicHost, ReportTTL: *ttl,
		ProfileVaultKey: profileVaultKey,
		Assistant: service.AssistantOptions{
			BaseURL: os.Getenv("PLAYER_SYNC_ASSISTANT_BASE_URL"),
			APIKey:  os.Getenv("PLAYER_SYNC_ASSISTANT_API_KEY"),
			Model:   os.Getenv("PLAYER_SYNC_ASSISTANT_MODEL"),
		},
	})
	clear(profileVaultKey)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.Monitor(ctx, *interval)
	if *mirror && len(publicKey) != 0 {
		go s.MonitorRegistry(ctx, *registryInterval)
	}
	handler := s.Handler()
	if *public {
		handler = s.PublicHandler()
	}
	server := newServer(*address, handler)
	servers := []*http.Server{server}
	if *public {
		servers = append(servers, newServer(*adminAddress, s.Handler()))
	}
	finished := make(chan error, len(servers))
	for _, item := range servers {
		go func(srv *http.Server) {
			log.Printf("event=listen address=%s", srv.Addr)
			if tls && srv == server {
				finished <- srv.ListenAndServeTLS(*cert, *key)
				return
			}
			finished <- srv.ListenAndServe()
		}(item)
	}
	exit := 0
	select {
	case <-ctx.Done():
	case err := <-finished:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Printf("event=listen_failure error=%v", err)
			exit = 1
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	for _, srv := range servers {
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
		}
	}
	cancel()
	os.Exit(exit)
}
