package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func newPackExchangeTestApp(t *testing.T, root string) *App {
	t.Helper()
	app, err := New(Options{Dir: t.TempDir(), Root: root, Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	if root != "" {
		app.config.Managers[app.config.Root] = "manual"
		if err := app.save(app.config); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func TestPackExchangeRejectsUnverifiedPayloads(t *testing.T) {
	keys, err := packInviteKeys(newPackInvite())
	if err != nil {
		t.Fatal(err)
	}
	invalid := keys.aead.Seal(nil, nil, []byte("not a ModPack"), keys.associatedData())
	changed := slices.Clone(invalid)
	changed[len(changed)-1] ^= 1
	for _, test := range []struct {
		name string
		body []byte
	}{
		{"unauthenticated", changed},
		{"malformed decrypted code", invalid},
		{"oversized", make([]byte, modpackMaxCode+packExchangeOverhead+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(test.body)
			}))
			defer server.Close()
			h := packExchangeHTTP{base: server.URL, client: server.Client()}
			code, err := h.claim(context.Background(), keys)
			if err != errPackExchangeData || code != "" {
				t.Fatal("returned an unverified ModPack")
			}
		})
	}
}

func TestPackExchangeOfficialEndpoint(t *testing.T) {
	h := officialPackExchange()
	if h.base != defaultService || h.client.Timeout != 8*time.Second ||
		h.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("pairing must use the official service with a deadline and redirects disabled")
	}
}
