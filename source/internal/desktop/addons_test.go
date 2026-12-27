package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/registry"
)

func fixtureDigest(contents []byte) string {
	h := sha256.Sum256(contents)
	return hex.EncodeToString(h[:])
}

func TestManagerGateAndStaleSettings(t *testing.T) {
	root := temporaryRoot(t).Name()
	a, err := New(Options{Dir: t.TempDir(), Root: root, Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	if a.snapshot().LegacyWrites || a.legacyAllowed(root) == nil {
		t.Fatal("an unknown installation could write legacy repairs")
	}
	a.config.Managers[root] = "manual"
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	if err := a.legacyAllowed(root); err != nil {
		t.Fatalf("explicit manual installation refused: %v", err)
	}
	path := filepath.Join(filepath.Dir(root), "mods.yml")
	if err := os.WriteFile(path, []byte("[]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if a.legacyAllowed(root) == nil {
		t.Fatal("late manager metadata did not block a write")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	saved := a.config
	saved.Managers = map[string]string{root: "vortex"}
	b, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.dir, "settings.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if a.legacyAllowed(root) == nil {
		t.Fatal("stale manual selection permitted a write")
	}
	if err := a.save(a.config); err == nil {
		t.Fatal("stale desktop state overwrote another settings revision")
	}
}

func TestManagedCompanionLeaseAndRevocation(t *testing.T) {
	root := temporaryRoot(t).Name()
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	target, plugin := []byte("Example author DLL"), []byte("Example companion DLL")
	prefix := "https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.2.0/"
	addon, err := registry.Sign(registry.Addon{
		ID: "example-fix", Version: "1.0.0", Name: "Example fix", Target: "Vanilla.dll",
		TargetGUID: "example.author", Before: fixtureDigest(target),
		Plugin: "Companion.dll", PluginGUID: "example.companion", PluginSHA256: fixtureDigest(plugin),
		Upstream: "example/repo", PR: "https://github.com/example/repo/pull/1",
		VortexURL: prefix + "Example-Vortex.zip", VortexSHA256: strings.Repeat("1", 64),
		ThunderstoreURL: prefix + "Example-Thunderstore.zip", ThunderstoreSHA256: strings.Repeat("2", 64),
	}, sk)
	if err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/addons" {
			http.NotFound(w, r)
			return
		}
		status := "active"
		if revoked.Load() {
			status = "revoked"
		}
		_ = json.NewEncoder(w).Encode([]registry.Listing{{Addon: addon, Status: status}})
	}))
	defer srv.Close()
	targetPath := filepath.Join(root, "plugins", "Vanilla.dll")
	if err := os.WriteFile(targetPath, target, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "patchers"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "patchers", "Companion.dll"), plugin, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{Dir: t.TempDir(), Root: root, Server: srv.URL, Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	root = a.config.Root
	a.config.PublicKey = base64.StdEncoding.EncodeToString(pk)
	lease := filepath.Join(root, leaseFolder, addon.ID+".txt")
	refresh := func(expectLease bool) {
		t.Helper()
		a.refreshAddons(context.Background())
		b, err := os.ReadFile(lease)
		if !expectLease {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected no lease, got %v and %q", err, b)
			}
			return
		}
		fields := strings.Split(strings.TrimSpace(string(b)), "\n")
		if err != nil || len(fields) != 4 || fields[0] != addon.Version || fields[1] != addon.Before || fields[2] != addon.PluginSHA256 {
			t.Fatalf("lease = %q, err = %v", b, err)
		}
		expiry, err := strconv.ParseInt(fields[3], 10, 64)
		until := time.Until(time.Unix(expiry, 0))
		if err != nil || until < 87*time.Second || until > leaseTerm {
			t.Fatalf("lease expiry = %v, err = %v", until, err)
		}
	}
	refresh(false)
	a.config.Managers[root] = "vortex"
	a.config.Mappings[root] = map[string]mapping{"plugins/Vanilla.dll": {Upstream: "other/repo"}}
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	refresh(false)
	a.config.Mappings[root] = map[string]mapping{"plugins/Vanilla.dll": {Upstream: "example/repo"}}
	refresh(true)
	revoked.Store(true)
	refresh(false)
	if b, err := os.ReadFile(targetPath); err != nil || !bytes.Equal(b, target) {
		t.Fatalf("lease workflow touched target bytes: %q, %v", b, err)
	}
}

func TestExportArchiveVerifiesDigest(t *testing.T) {
	folder := t.TempDir()
	dir, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	f, err := archive.Create("plugins/Example.dll")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, "companion"); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := writeArchive(dir, "test", strings.Repeat("0", 64), bytes.NewReader(data.Bytes())); err == nil {
		t.Fatal("export accepted a checksum mismatch")
	}
	if found, err := os.ReadDir(folder); err != nil || len(found) != 0 {
		t.Fatalf("failed download left files: %v, %v", found, err)
	}
	path, err := writeArchive(dir, "test", fixtureDigest(data.Bytes()), bytes.NewReader(data.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data.Bytes(), b) {
		t.Fatalf("verified archive differs: %v", err)
	}
}
