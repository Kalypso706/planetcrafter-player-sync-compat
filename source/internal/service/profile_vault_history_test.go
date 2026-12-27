package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

func managerHistoryFixture(version string, installed, enabled, loaded int, timestamp int64) string {
	return fmt.Sprintf(
		`{"schema":1,"supportAccess":true,"profiles":[{"id":"%s","manager":"r2modman","observedAt":%d,"mods":[{"id":"example.managerfixture","version":"%s","installed":%d,"managerEnabled":%d,"loaded":%d,"active":0,"enabled":0,"observedAt":%d,"reason":"unknown","reasonSource":"unknown","settings":[]}]}]}`,
		strings.Repeat("a", 64), timestamp, version, installed, enabled, loaded, timestamp,
	)
}

func managerHistoryView(t *testing.T, h http.Handler, owner string) profilevault.History {
	t.Helper()
	w := request(t, h, http.MethodGet, profileVaultHistoryPath, "", owner, "")
	statusCode(t, w, http.StatusOK)
	var history profilevault.History
	if json.Unmarshal(w.Body.Bytes(), &history) != nil || history.Entries == nil {
		t.Fatal("invalid history response")
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get(profileVaultRefHeader) == "" {
		t.Fatal("missing history response protections")
	}
	return history
}

func TestProfileVaultManagerHistoryAtomicEncryptedAndPrivate(t *testing.T) {
	opts := vaultFixtureOptions(t)
	service := vaultFixture(t, opts)
	public := service.PublicHandler()
	owner, other := packExchangeTestToken(31), packExchangeTestToken(32)
	first := managerHistoryFixture("1.0.0", 2, 2, 0, 1700000001000)
	created := vaultCall(public, vaultRequest(http.MethodPut, owner, "*", first))
	statusCode(t, created, http.StatusCreated)
	ref := created.Header().Get(profileVaultRefHeader)
	tag := created.Header().Get("ETag")
	history := managerHistoryView(t, public, owner)
	if len(history.Entries) != 0 || history.Discarded != 0 {
		t.Fatal("baseline upload should not be treated as a manager edit")
	}
	path := filepath.Join(opts.StateDir, "profile-vault", ref+profileVaultSuffix)
	legacy, err := os.ReadFile(path)
	if err != nil || len(legacy) != len(first)+28 {
		t.Fatal("pre-history format could not be written")
	}

	second := managerHistoryFixture("2.0.0", 2, 1, 0, 1700000002000)
	update := vaultCall(public, vaultRequest(http.MethodPut, owner, tag, second))
	statusCode(t, update, http.StatusOK)
	statusCode(t, vaultCall(public, vaultRequest(http.MethodPut, owner, tag, first)), http.StatusPreconditionFailed)
	history = managerHistoryView(t, public, owner)
	if len(history.Entries) != 1 || history.Entries[0].Version == nil || history.Entries[0].Version.After != "2.0.0" ||
		history.Entries[0].ManagerEnabled == nil || history.Entries[0].ManagerEnabled.After != 1 {
		t.Fatal("successful update did not give exactly one history entry")
	}
	sealed, err := os.ReadFile(path)
	if err != nil || bytes.Contains(sealed, []byte("example.managerfixture")) ||
		bytes.Contains(sealed, []byte(profileVaultRecordMagic)) || bytes.Contains(sealed, []byte(owner)) {
		t.Fatal("observations are not stored as private ciphertext")
	}

	service = vaultFixture(t, opts)
	public = service.PublicHandler()
	history = managerHistoryView(t, public, owner)
	latest := vaultCall(public, vaultRequest(http.MethodGet, owner, "", ""))
	statusCode(t, latest, http.StatusOK)
	if len(history.Entries) != 1 || latest.Body.String() != second || latest.Header().Get("ETag") != profileVaultTag([]byte(second)) {
		t.Fatal("restart did not preserve history, exact snapshot, and its ETag")
	}
	third := managerHistoryFixture("2.0.0", 2, 1, 2, 1700000003000)
	runtimeUpdate := vaultCall(public, vaultRequest(http.MethodPut, owner, latest.Header().Get("ETag"), third))
	statusCode(t, runtimeUpdate, http.StatusOK)
	if len(managerHistoryView(t, public, owner).Entries) != 1 || service.profileVault.status().HistoryEvents != 0 {
		t.Fatal("runtime and time changes were reported as a manager edit")
	}

	supportPath := "/api/triage/profiles/" + ref + "/history"
	statusCode(t, request(t, public, http.MethodGet, profileVaultHistoryPath, "", "", ""), http.StatusNotFound)
	statusCode(t, request(t, public, http.MethodGet, profileVaultHistoryPath, "", other, ""), http.StatusNotFound)
	statusCode(t, request(t, public, http.MethodGet, supportPath, "", testToken, ""), http.StatusNotFound)
	statusCode(t, request(t, service.Handler(), http.MethodGet, supportPath, "", owner, ""), http.StatusUnauthorized)
	staff := request(t, service.Handler(), http.MethodGet, supportPath, "", testToken, "")
	statusCode(t, staff, http.StatusOK)
	var supported profilevault.History
	if json.Unmarshal(staff.Body.Bytes(), &supported) != nil || len(supported.Entries) != 1 ||
		service.profileVault.status().HistorySupportReads != 1 {
		t.Fatal("authorized maintainer audit was not accounted for")
	}
	statusCode(t, vaultCall(public, vaultRequest(http.MethodDelete, owner, runtimeUpdate.Header().Get("ETag"), "")), http.StatusNoContent)
	statusCode(t, request(t, public, http.MethodGet, profileVaultHistoryPath, "", owner, ""), http.StatusNotFound)
	statusCode(t, request(t, service.Handler(), http.MethodGet, supportPath, "", testToken, ""), http.StatusNotFound)
}

func TestProfileVaultManagerHistoryExpiresWithSnapshot(t *testing.T) {
	service := vaultFixture(t, vaultFixtureOptions(t))
	public := service.PublicHandler()
	owner := packExchangeTestToken(33)
	first := managerHistoryFixture("1.0.0", 2, 2, 0, 1700000001000)
	created := vaultCall(public, vaultRequest(http.MethodPut, owner, "*", first))
	statusCode(t, created, http.StatusCreated)
	second := managerHistoryFixture("1.0.0", 1, 1, 0, 1700000002000)
	updated := vaultCall(public, vaultRequest(http.MethodPut, owner, created.Header().Get("ETag"), second))
	statusCode(t, updated, http.StatusOK)
	if len(managerHistoryView(t, public, owner).Entries) != 1 {
		t.Fatal("explicit removal did not enter history")
	}
	service.profileVault.expire(time.Now().Add(profileVaultRetention + time.Second))
	statusCode(t, request(t, public, http.MethodGet, profileVaultHistoryPath, "", owner, ""), http.StatusNotFound)
	statusCode(t, vaultCall(public, vaultRequest(http.MethodGet, owner, "", "")), http.StatusNotFound)
}
