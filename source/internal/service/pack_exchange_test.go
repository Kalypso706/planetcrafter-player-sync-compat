package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func packExchangeTestToken(i int) string {
	var token [32]byte
	binary.BigEndian.PutUint64(token[:], uint64(i))
	return base64.RawURLEncoding.EncodeToString(token[:])
}

func packExchangeTestRequest(method, token string, body []byte) *http.Request {
	req := httptest.NewRequest(method, packExchangePath, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if method == http.MethodPut {
		req.Header.Set("Content-Type", packExchangeType)
	}
	return req
}

func packExchangeTestCall(handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func packExchangeTestMux(t *testing.T) (*packExchangeStore, *http.ServeMux) {
	t.Helper()
	store := &packExchangeStore{}
	m := http.NewServeMux()
	store.register(m)
	t.Cleanup(func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		for _, slot := range store.slots {
			slot.timer.Stop()
		}
	})
	return store, m
}

func TestPackExchangeServiceLifecycle(t *testing.T) {
	root := t.TempDir()
	service, err := New(Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	h := service.PublicHandler()
	t.Cleanup(func() {
		service.packExchange.mu.Lock()
		defer service.packExchange.mu.Unlock()
		for _, slot := range service.packExchange.slots {
			slot.timer.Stop()
		}
	})
	ciphertext := bytes.Repeat([]byte{0xA5}, packExchangeMaxBody)
	check := func(method string, tokenID, status int, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		w := packExchangeTestCall(h, packExchangeTestRequest(method, packExchangeTestToken(tokenID), body))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s returned %d, want %d with no-store", method, w.Code, status)
		}
		return w
	}
	start := time.Now()
	created := check(http.MethodPut, 1, http.StatusCreated, ciphertext)
	var receipt packExchangeCreated
	if err := json.Unmarshal(created.Body.Bytes(), &receipt); err != nil ||
		receipt.Expires < start.Add(packExchangeTTL).Unix() || receipt.Expires > time.Now().Add(packExchangeTTL).Unix() {
		t.Fatal("expiry response invalid")
	}
	check(http.MethodPut, 1, http.StatusConflict, ciphertext)
	missing := check(http.MethodPost, 2, http.StatusNotFound, nil)
	got := check(http.MethodPost, 1, http.StatusOK, nil)
	if !bytes.Equal(got.Body.Bytes(), ciphertext) || got.Header().Get("Content-Type") != packExchangeType ||
		got.Header().Get("Content-Length") != strconv.Itoa(len(ciphertext)) {
		t.Fatal("ciphertext response differed")
	}
	if consumed := check(http.MethodPost, 1, http.StatusNotFound, nil); consumed.Body.String() != missing.Body.String() {
		t.Fatal("consumed exchange and missing exchange gave different errors")
	}
	check(http.MethodPut, 1, http.StatusConflict, ciphertext)
	check(http.MethodDelete, 1, http.StatusNotFound, nil)
	check(http.MethodPut, 2, http.StatusCreated, ciphertext)
	check(http.MethodDelete, 2, http.StatusNoContent, nil)
	check(http.MethodPost, 2, http.StatusNotFound, nil)
	check(http.MethodPut, 2, http.StatusConflict, ciphertext)

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("pairing data created persistent state")
	}
	checkStats := packExchangeStats{Created: 2, Claimed: 1, Cancelled: 1, Rejected: 7}
	status := packExchangeTestCall(h, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var report struct {
		Exchange packExchangeStats `json:"pack_exchange"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &report); err != nil || report.Exchange != checkStats {
		t.Fatalf("status counters mismatch: %+v", report.Exchange)
	}
	if strings.Contains(status.Body.String(), packExchangeTestToken(1)) || strings.Contains(created.Body.String(), packExchangeTestToken(1)) {
		t.Fatal("credential leaked in HTTP metadata")
	}
	service.packExchange.mu.Lock()
	defer service.packExchange.mu.Unlock()
	raw, err := base64.RawURLEncoding.DecodeString(packExchangeTestToken(1))
	if err != nil || len(service.packExchange.slots) != 2 ||
		service.packExchange.slots[sha256.Sum256(raw)] == nil ||
		service.packExchange.slots[sha256.Sum256(raw)].payload != nil {
		t.Fatal("consumed slot should retain only its hashed identifier and expiry")
	}
}

func TestPackExchangeConcurrentClaim(t *testing.T) {
	store, mux := packExchangeTestMux(t)
	body := bytes.Repeat([]byte{3}, packExchangeMinBody)
	key := packExchangeTestToken(1)
	if got := packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPut, key, body)); got.Code != http.StatusCreated {
		t.Fatal("could not create exchange")
	}
	const claims = 16
	var group sync.WaitGroup
	start := make(chan struct{})
	responses := make(chan int, claims)
	for range claims {
		group.Go(func() {
			<-start
			got := packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPost, key, nil))
			responses <- got.Code
		})
	}
	close(start)
	group.Wait()
	close(responses)
	results := make(map[int]int)
	for status := range responses {
		results[status]++
	}
	if results[http.StatusOK] != 1 || results[http.StatusNotFound] != claims-1 {
		t.Fatalf("unexpected claim results: %v", results)
	}
	if stats := store.status(); stats.Active != 0 || stats.Claimed != 1 {
		t.Fatalf("exchange was consumed more than once: %+v", stats)
	}
}

func TestPackExchangeRejectsInvalidRequests(t *testing.T) {
	_, mux := packExchangeTestMux(t)
	token := packExchangeTestToken(1)
	body := make([]byte, packExchangeMinBody)
	for _, tc := range []struct {
		name   string
		method string
		body   []byte
		edit   func(*http.Request)
		status int
	}{
		{"query", http.MethodPut, body, func(r *http.Request) { r.URL.RawQuery = "x=1" }, http.StatusBadRequest},
		{"empty query", http.MethodPut, body, func(r *http.Request) { r.URL.ForceQuery = true }, http.StatusBadRequest},
		{"invalid token", http.MethodPut, body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer bad") }, http.StatusNotFound},
		{"duplicate token", http.MethodPut, body, func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+token) }, http.StatusNotFound},
		{"unknown length", http.MethodPut, body, func(r *http.Request) { r.ContentLength = -1 }, http.StatusBadRequest},
		{"truncated body", http.MethodPut, body, func(r *http.Request) { r.ContentLength++ }, http.StatusBadRequest},
		{"too short", http.MethodPut, body[:28], nil, http.StatusBadRequest},
		{"too large", http.MethodPut, make([]byte, packExchangeMaxBody+1), nil, http.StatusBadRequest},
		{"wrong content type", http.MethodPut, body, func(r *http.Request) { r.Header.Del("Content-Type") }, http.StatusBadRequest},
		{"nonempty claim", http.MethodPost, body, nil, http.StatusBadRequest},
		{"nonempty cancel", http.MethodDelete, body, nil, http.StatusBadRequest},
		{"chunked claim", http.MethodPost, nil, func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }, http.StatusBadRequest},
		{"unsupported method", http.MethodGet, nil, nil, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := packExchangeTestRequest(tc.method, token, tc.body)
			if tc.edit != nil {
				tc.edit(req)
			}
			w := packExchangeTestCall(mux, req)
			if w.Code != tc.status || strings.Contains(w.Body.String(), token) || w.Header().Get("Location") != "" {
				t.Fatalf("returned %d, want %d with no credential or redirect", w.Code, tc.status)
			}
		})
	}
}

func TestPackExchangeExpiry(t *testing.T) {
	store, mux := packExchangeTestMux(t)
	body := make([]byte, packExchangeMinBody)
	for _, id := range []int{1, 2} {
		if packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPut, packExchangeTestToken(id), body)).Code != http.StatusCreated {
			t.Fatal("could not create exchange")
		}
	}
	redeemed := packExchangeTestToken(2)
	if packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPost, redeemed, nil)).Code != http.StatusOK {
		t.Fatal("could not claim exchange")
	}
	// Move both deadlines into the past to exercise timer cleanup immediately.
	store.mu.Lock()
	for _, slot := range store.slots {
		slot.expires = time.Now().Add(-time.Second)
		slot.timer.Reset(0)
	}
	store.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for {
		store.mu.Lock()
		remaining := len(store.slots)
		store.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expiry timers did not clear both payloads and consumed records")
		}
		time.Sleep(time.Millisecond)
	}
	if stats := store.status(); stats.Active != 0 || stats.Expired != 1 {
		t.Fatalf("expiry counters mismatched: %+v", stats)
	}
	if packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPost, packExchangeTestToken(1), nil)).Code != http.StatusNotFound {
		t.Fatal("expired payload still accessible")
	}
	if packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPut, redeemed, body)).Code != http.StatusCreated {
		t.Fatal("consumed record blocked creation beyond its deadline")
	}
}

func TestPackExchangeRateBounds(t *testing.T) {
	t.Run("per peer", func(t *testing.T) {
		store, mux := packExchangeTestMux(t)
		for i := 0; i <= packExchangePerHost; i++ {
			req := packExchangeTestRequest(http.MethodPost, packExchangeTestToken(i), nil)
			req.RemoteAddr = "192.0.2.49:" + strconv.Itoa(32768+i)
			req.Header.Set("X-Forwarded-For", "203.0.113."+strconv.Itoa(i+1))
			want := http.StatusNotFound
			if i == packExchangePerHost {
				want = http.StatusTooManyRequests
			}
			if got := packExchangeTestCall(mux, req); got.Code != want {
				t.Fatalf("request %d returned %d, want %d", i, got.Code, want)
			}
		}
		if store.status().Limited != 1 {
			t.Fatal("rate limit missing from status")
		}
	})
	t.Run("global", func(t *testing.T) {
		_, mux := packExchangeTestMux(t)
		for i := 0; i <= packExchangePerMinute; i++ {
			req := packExchangeTestRequest(http.MethodPost, packExchangeTestToken(i), nil)
			req.RemoteAddr = "198.51.100." + strconv.Itoa(i+1) + ":40000"
			want := http.StatusNotFound
			if i == packExchangePerMinute {
				want = http.StatusTooManyRequests
			}
			if got := packExchangeTestCall(mux, req); got.Code != want {
				t.Fatalf("request %d returned %d, want %d", i, got.Code, want)
			}
		}
	})
}

func TestPackExchangeStorageLimits(t *testing.T) {
	store, mux := packExchangeTestMux(t)
	future := time.Now().Add(packExchangeTTL)
	body := make([]byte, packExchangeMinBody)
	store.mu.Lock()
	store.slots = make(map[[sha256.Size]byte]*packExchangeSlot)
	for i := range packExchangeLiveCap {
		key, _ := packExchangeDigest([]string{"Bearer " + packExchangeTestToken(i)})
		store.slots[key] = &packExchangeSlot{expires: future, timer: time.NewTimer(packExchangeTTL), payload: body}
		store.stats.Active++
	}
	store.mu.Unlock()
	req := packExchangeTestRequest(http.MethodPut, packExchangeTestToken(packExchangeRecordCap), body)
	if got := packExchangeTestCall(mux, req); got.Code != http.StatusTooManyRequests {
		t.Fatalf("active limit returned %d", got.Code)
	}
	store.mu.Lock()
	for i := packExchangeLiveCap; i < packExchangeRecordCap; i++ {
		key, _ := packExchangeDigest([]string{"Bearer " + packExchangeTestToken(i)})
		store.slots[key] = &packExchangeSlot{expires: future, timer: time.NewTimer(packExchangeTTL)}
	}
	for _, slot := range store.slots {
		slot.payload = nil
	}
	store.stats.Active = 0
	store.mu.Unlock()
	req = packExchangeTestRequest(http.MethodPut, packExchangeTestToken(packExchangeRecordCap), body)
	if got := packExchangeTestCall(mux, req); got.Code != http.StatusTooManyRequests {
		t.Fatalf("record limit returned %d", got.Code)
	}
	if stats := store.status(); stats.Active != 0 || stats.Limited != 2 {
		t.Fatalf("storage limit counters mismatched: %+v", stats)
	}
}

type failingPackExchangeWriter struct {
	*httptest.ResponseRecorder
}

func (w failingPackExchangeWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestPackExchangeFailedClaimWrite(t *testing.T) {
	store, mux := packExchangeTestMux(t)
	token := packExchangeTestToken(1)
	body := make([]byte, packExchangeMinBody)
	if packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPut, token, body)).Code != http.StatusCreated {
		t.Fatal("could not create exchange")
	}
	mux.ServeHTTP(failingPackExchangeWriter{httptest.NewRecorder()}, packExchangeTestRequest(http.MethodPost, token, nil))
	if store.status().FailedWrites != 1 {
		t.Fatal("failed delivery was not recorded")
	}
	if got := packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPost, token, nil)); got.Code != http.StatusNotFound {
		t.Fatal("failed delivery left a replayable exchange")
	}
}

type gatedPackExchangeReader struct {
	entered chan<- struct{}
	release <-chan struct{}
	body    *bytes.Reader
}

func (r *gatedPackExchangeReader) Read(p []byte) (int, error) {
	if r.entered != nil {
		r.entered <- struct{}{}
		r.entered = nil
		<-r.release
	}
	return r.body.Read(p)
}

func TestPackExchangeConcurrentBodyLimit(t *testing.T) {
	store, mux := packExchangeTestMux(t)
	var group sync.WaitGroup
	entered := make(chan struct{}, packExchangeReaders)
	release := make(chan struct{})
	defer group.Wait()
	defer close(release)
	body := make([]byte, packExchangeMinBody)
	for i := range packExchangeReaders {
		group.Go(func() {
			req := packExchangeTestRequest(http.MethodPut, packExchangeTestToken(i), body)
			req.Body = io.NopCloser(&gatedPackExchangeReader{entered, release, bytes.NewReader(body)})
			if got := packExchangeTestCall(mux, req); got.Code != http.StatusCreated {
				t.Errorf("upload %d returned %d", i, got.Code)
			}
		})
	}
	for range packExchangeReaders {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("body reads could not run concurrently")
		}
	}
	w := packExchangeTestCall(mux, packExchangeTestRequest(http.MethodPut, packExchangeTestToken(packExchangeReaders), body))
	if w.Code != http.StatusTooManyRequests || store.status().Limited != 1 {
		t.Fatal("too many uploads could read bodies concurrently")
	}
}
