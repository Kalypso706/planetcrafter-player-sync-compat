package desktop

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"planetcrafter-player-sync/internal/service"
)

const profileVaultFixtureJSON = `{"schema":1,"supportAccess":true,"profiles":[]}`

func testVaultOwner(t *testing.T, fill byte) *profileVaultTransport {
	t.Helper()
	vault, err := newProfileVaultTransport(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vault.Close)
	return vault
}

func testVaultTLS(vault *profileVaultTransport, server *httptest.Server) {
	vault.endpoint = server.URL + profileVaultRemotePath
	vault.client.Transport = server.Client().Transport
}

func TestProfileVaultTransportServiceLifecycle(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	key := bytes.Repeat([]byte{7}, 32)
	open := func(encryptionKey []byte) *httptest.Server {
		server, err := service.New(service.Options{StateDir: state, ProfileVaultKey: encryptionKey})
		if err != nil {
			t.Fatal(err)
		}
		return httptest.NewTLSServer(server.PublicHandler())
	}
	firstServer := open(key)
	defer firstServer.Close()
	owner := testVaultOwner(t, 5)
	foreign := testVaultOwner(t, 6)
	testVaultTLS(owner, firstServer)
	testVaultTLS(foreign, firstServer)

	if _, _, err := owner.Get(ctx); !errors.Is(err, errProfileVaultAbsent) {
		t.Fatalf("new owner should have no record: %v", err)
	}
	raw := []byte(profileVaultFixtureJSON)
	tag, err := owner.Put(ctx, raw, "")
	if err != nil || tag != profileVaultETag(raw) {
		t.Fatalf("vault create failed: %v", err)
	}
	if _, err := owner.Put(ctx, raw, ""); !errors.Is(err, errProfileVaultConflict) {
		t.Fatalf("second create must conflict: %v", err)
	}
	if _, _, err := foreign.Get(ctx); !errors.Is(err, errProfileVaultAbsent) {
		t.Fatalf("other owner should not read the record: %v", err)
	}
	if err := foreign.Delete(ctx, tag); !errors.Is(err, errProfileVaultAbsent) &&
		!errors.Is(err, errProfileVaultConflict) {
		t.Fatalf("other owner should not delete the record: %v", err)
	}
	firstServer.Close()

	storedFiles := 0
	err = filepath.WalkDir(state, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		storedFiles++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(`"supportAccess"`)) || bytes.Contains(data, owner.capability[:]) {
			return errors.New("found plaintext profile data or capability at rest")
		}
		return nil
	})
	if err != nil || storedFiles == 0 {
		t.Fatalf("state files did not verify: %v", err)
	}
	wrongKeyServer := open(bytes.Repeat([]byte{9}, 32))
	defer wrongKeyServer.Close()
	testVaultTLS(owner, wrongKeyServer)
	if _, _, err := owner.Get(ctx); !errors.Is(err, errProfileVaultUnavailable) {
		t.Fatalf("profile decrypted using a different server key: %v", err)
	}
	wrongKeyServer.Close()

	sealedPath := filepath.Join(state, "profile-vault", owner.Reference()+".sealed")
	sealed, err := os.ReadFile(sealedPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	if err := os.WriteFile(sealedPath, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	tamperedServer := open(key)
	defer tamperedServer.Close()
	testVaultTLS(owner, tamperedServer)
	if _, _, err := owner.Get(ctx); !errors.Is(err, errProfileVaultUnavailable) {
		t.Fatalf("profile accepted tampered ciphertext: %v", err)
	}
	tamperedServer.Close()
	if err := os.WriteFile(sealedPath, sealed, 0600); err != nil {
		t.Fatal(err)
	}

	restarted := open(key)
	defer restarted.Close()
	testVaultTLS(owner, restarted)
	got, existingTag, err := owner.Get(ctx)
	if err != nil || !bytes.Equal(raw, got) || existingTag != tag {
		t.Fatalf("vault did not survive restart: %v", err)
	}

	updated := append([]byte(" "), raw...)
	newTag, err := owner.Put(ctx, updated, tag)
	if err != nil || newTag == tag || newTag != profileVaultETag(updated) {
		t.Fatalf("vault update failed: %v", err)
	}
	if _, err := owner.Put(ctx, raw, tag); !errors.Is(err, errProfileVaultConflict) {
		t.Fatalf("stale update must conflict: %v", err)
	}
	if err := owner.Delete(ctx, tag); !errors.Is(err, errProfileVaultConflict) {
		t.Fatalf("stale delete must conflict: %v", err)
	}
	if err := owner.Delete(ctx, newTag); err != nil {
		t.Fatalf("vault deletion failed: %v", err)
	}
	if _, _, err := owner.Get(ctx); !errors.Is(err, errProfileVaultAbsent) {
		t.Fatalf("deleted vault still available: %v", err)
	}
}

func TestProfileVaultTransportRefusesRedirect(t *testing.T) {
	var followed atomic.Int32
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
	}))
	defer destination.Close()
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	vault := testVaultOwner(t, 15)
	if vault.endpoint != "https://playersync.active-iq.com/api/profile-vault" {
		t.Fatal("production transport is not bound to the official HTTPS origin")
	}
	testVaultTLS(vault, redirect)
	if _, err := vault.Put(t.Context(), []byte(profileVaultFixtureJSON), ""); !errors.Is(err, errProfileVaultUnavailable) {
		t.Fatalf("redirect should be refused: %v", err)
	}
	if followed.Load() != 0 {
		t.Fatal("vault transport followed a redirect")
	}
}

func TestProfileVaultTransportRejectsTamperedResponses(t *testing.T) {
	for _, mismatch := range []string{"etag", "body", "reference", "proxy-not-found", "content-type"} {
		t.Run(mismatch, func(t *testing.T) {
			vault := testVaultOwner(t, 24)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mismatch == "proxy-not-found" {
					http.NotFound(w, r)
					return
				}
				payload := profileVaultFixtureJSON
				tag := profileVaultETag([]byte(payload))
				contentType := "application/json"
				reference := vault.Reference()
				switch mismatch {
				case "etag":
					tag = profileVaultETag(nil)
				case "body":
					payload = strings.Replace(payload, "supportAccess", "unexpected", 1)
					tag = profileVaultETag([]byte(payload))
				case "reference":
					reference = strings.Repeat("e", 64)
				case "content-type":
					contentType = "text/plain"
				}
				w.Header().Set(profileVaultReference, reference)
				w.Header().Set("ETag", tag)
				w.Header().Set("Content-Type", contentType)
				_, _ = w.Write([]byte(payload))
			}))
			defer server.Close()
			testVaultTLS(vault, server)
			want := errProfileVaultInvalid
			if mismatch == "reference" || mismatch == "proxy-not-found" {
				want = errProfileVaultUnavailable
			}
			if _, _, err := vault.Get(t.Context()); !errors.Is(err, want) {
				t.Fatalf("expected invalid server response: %v", err)
			}
		})
	}
}

func TestProfileVaultTransportValidatesBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	vault := testVaultOwner(t, 12)
	testVaultTLS(vault, server)
	ctx := t.Context()
	if _, err := vault.Put(ctx, []byte(`{"schema":1,"supportAccess":false,"profiles":[]}`), ""); !errors.Is(err, errProfileVaultInvalid) {
		t.Fatalf("unexpected invalid profile error: %v", err)
	}
	if _, err := vault.Put(ctx, []byte(profileVaultFixtureJSON), "*"); !errors.Is(err, errProfileVaultInvalid) {
		t.Fatalf("unexpected invalid ETag error: %v", err)
	}
	if err := vault.Delete(ctx, ""); !errors.Is(err, errProfileVaultInvalid) {
		t.Fatalf("delete must use a verified ETag: %v", err)
	}
	vault.Close()
	if _, _, err := vault.Get(ctx); !errors.Is(err, errProfileVaultInvalid) {
		t.Fatalf("closed transport must refuse requests: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("invalid requests reached the server")
	}
}
