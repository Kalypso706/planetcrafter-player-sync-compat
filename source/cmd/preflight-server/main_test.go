package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestListenAddressIsLoopback(t *testing.T) {
	for _, address := range []string{defaultAddress, "127.0.0.2:65535", "[::1]:18495"} {
		if !validListenAddress(address) {
			t.Errorf("loopback address rejected: %q", address)
		}
	}
	for _, address := range []string{
		"0.0.0.0:18495", "[::]:18495", "192.0.2.1:18495", "localhost:18495",
		":18495", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:abc", "127.0.0.1:+20", "127.0.0.1:",
	} {
		if validListenAddress(address) {
			t.Errorf("invalid address accepted: %q", address)
		}
	}
}

func TestServeRequiresPrivateAbsoluteStatePath(t *testing.T) {
	for _, path := range []string{"", "relative/state"} {
		err := serve(context.Background(), defaultAddress, path, false)
		if err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Errorf("state path %q returned %v", path, err)
		}
	}
}

func TestServerBoundsConnectionTime(t *testing.T) {
	server := newServer(http.NotFoundHandler())
	if server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 10*time.Minute ||
		server.WriteTimeout != 11*time.Minute || server.IdleTimeout != 45*time.Second ||
		server.MaxHeaderBytes != 16<<10 {
		t.Fatal("unexpected preparation server limits")
	}
}
