package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func relayRequest(m *http.ServeMux, method, credential string, sequence uint64, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, friendRelayPath, bytes.NewReader(body))
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	if sequence > 0 {
		req.Header.Set(relaySequence, strconv.FormatUint(sequence, 10))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	return w
}

func TestFriendRelayOwnershipAndRevocation(t *testing.T) {
	store := &friendRelayStore{}
	mux := http.NewServeMux()
	store.register(mux)
	reserved := relayRequest(mux, http.MethodPost, "", 0, nil)
	var grant relayReservation
	if reserved.Code != http.StatusCreated || json.Unmarshal(reserved.Body.Bytes(), &grant) != nil ||
		grant.Read == "" || grant.Write == "" || grant.Read == grant.Write {
		t.Fatal("could not reserve independent relay capabilities")
	}
	check := func(method, token string, seq uint64, body []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := relayRequest(mux, method, token, seq, body)
		if w.Code != want {
			t.Fatalf("%s %d response, want %d", method, w.Code, want)
		}
		return w
	}
	data := bytes.Repeat([]byte{61}, 128)
	check(http.MethodPut, grant.Read, 1, data, http.StatusNotFound)
	check(http.MethodGet, grant.Write, 0, nil, http.StatusNotFound)
	check(http.MethodGet, grant.Read, 0, nil, http.StatusNoContent)
	check(http.MethodPut, grant.Write, 1, data, http.StatusNoContent)
	if w := check(http.MethodGet, grant.Read, 0, nil, http.StatusOK); w.Header().Get(relaySequence) != "1" || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatal("ciphertext transfer mismatch")
	}
	check(http.MethodGet, grant.Read, 1, nil, http.StatusNoContent)
	check(http.MethodPut, grant.Write, 1, data, http.StatusConflict)
	check(http.MethodPut, grant.Write, 2, make([]byte, maxRelayEnvelope+1), http.StatusBadRequest)
	check(http.MethodDelete, grant.Read, 0, nil, http.StatusNoContent)
	check(http.MethodDelete, grant.Read, 0, nil, http.StatusNoContent)
	check(http.MethodPut, grant.Write, 2, data, http.StatusNotFound)
	check(http.MethodGet, grant.Read, 0, nil, http.StatusNotFound)
	if stats := store.status(); stats.Mailboxes != 0 || stats.Reserved != 1 || stats.Stored != 1 ||
		stats.Read != 1 || stats.Deleted != 1 || stats.Rejected != 6 {
		t.Fatalf("wrong relay status counters: %+v", stats)
	}
}

func TestFriendRelayExpiryAndQuota(t *testing.T) {
	store := &friendRelayStore{}
	mux := http.NewServeMux()
	store.register(mux)
	var grants []relayReservation
	for i := 0; i < 24; i++ {
		w := relayRequest(mux, http.MethodPost, "", 0, nil)
		var grant relayReservation
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &grant) != nil {
			t.Fatal("initial reservation had to be allowed")
		}
		grants = append(grants, grant)
	}
	defer func() {
		for _, grant := range grants {
			relayRequest(mux, http.MethodDelete, grant.Read, 0, nil)
		}
	}()
	if w := relayRequest(mux, http.MethodPost, "", 0, nil); w.Code != http.StatusTooManyRequests {
		t.Fatal("reservation quota was bypassed")
	}
	store.mu.Lock()
	for _, slot := range store.readers {
		slot.expires = time.Now().Add(-time.Second)
	}
	store.mu.Unlock()
	if w := relayRequest(mux, http.MethodGet, grants[0].Read, 0, nil); w.Code != http.StatusNotFound {
		t.Fatal("expired relay was accessible")
	}
	if stats := store.status(); stats.Expired != 1 || stats.Limited != 1 {
		t.Fatalf("expiry and rate limit counters missing: %+v", stats)
	}
}
