package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSupportCLIProjectsStatusAndUsesCSRF(t *testing.T) {
	const hiddenValue = "private-value-never-emitted"
	token := strings.Repeat("a", 64)
	tests := []struct {
		name string
		args []string
		body string
	}{
		{"status", []string{"status"}, ""},
		{"suggest", []string{"suggest", "manager"}, `{"action":"suggest","step":"manager"}`},
		{"end", []string{"end"}, `{"action":"end"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch calls.Add(1) {
				case 1:
					if r.Method != http.MethodGet || r.URL.Path != "/api/desktop-info" {
						t.Error("support did not first identify the local monitor")
					}
					fmt.Fprintf(w, `{"product":"planetcrafter-player-sync","protocol":1,"csrf":%q}`, token)
				case 2:
					if r.URL.Path != "/api/support" {
						t.Error("support contacted an unexpected endpoint")
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != tc.body {
						t.Error("unexpected request body")
					}
					if tc.body == "" && (r.Method != http.MethodGet || r.Header.Get("X-CSRF-Token") != "") {
						t.Error("status should use GET without a token")
					}
					if tc.body != "" && (r.Method != http.MethodPost ||
						r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-CSRF-Token") != token ||
						r.Header.Get("Content-Type") != "application/json") {
						t.Error("support mutation was not sent with the validated origin and token")
					}
					fmt.Fprintf(w, `{"role":"helper","phase":"active","phrase":%q,"csrf":%q,
						"peer":{"version":"0.5.4","manager":"vortex","profileCount":2,"activeProfile":true,"compatibilityIssues":0,"playRole":"guest","profileName":%q},
						"proposal":{"id":7,"step":"manager","text":%q},"result":{"id":6,"outcome":"reviewed"}}`,
						hiddenValue, token, hiddenValue, hiddenValue)
				default:
					t.Error("unexpected extra request")
				}
			}))
			defer server.Close()
			var out bytes.Buffer
			args := append([]string{"-listen", server.Listener.Addr().String()}, tc.args...)
			if err := runSupport(t.Context(), args, &out); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 || strings.Contains(out.String(), hiddenValue) || strings.Contains(out.String(), token) {
				t.Fatal("support used an unexpected endpoint or printed private data")
			}
			for _, expected := range []string{`"manager":"vortex"`, `"profileCount":2`, `"compatibilityIssues":0`, `"playRole":"guest"`, `"id":7`, `"outcome":"reviewed"`} {
				if !strings.Contains(out.String(), expected) {
					t.Errorf("support omitted %s", expected)
				}
			}
		})
	}
}

func TestSupportCLIDoesNotFollowRedirects(t *testing.T) {
	cases := []struct {
		name string
		path string
	}{
		{"monitor discovery", "/api/desktop-info"},
		{"support mutation", "/api/support"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := strings.Repeat("a", 64)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.path {
					http.Redirect(w, r, "/should-not-follow", http.StatusTemporaryRedirect)
					return
				}
				if r.URL.Path == "/api/desktop-info" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"product":"planetcrafter-player-sync","protocol":1,"csrf":%q}`, token)
					return
				}
				t.Error("client followed a redirect")
			}))
			defer server.Close()
			var out bytes.Buffer
			err := runSupport(t.Context(), []string{"-listen", server.Listener.Addr().String(), "suggest", "manager"}, &out)
			if err == nil || !strings.Contains(err.Error(), "HTTP 307") || out.Len() != 0 {
				t.Fatal("a redirected operation should be reported as failed")
			}
		})
	}
}

func TestSupportCLIDoesNotPrintUnrecognizedResponses(t *testing.T) {
	const private = "session-private-data"
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"server error", http.StatusConflict, `{"error":"` + private + `"}`},
		{"malformed JSON", http.StatusOK, `{"phase":` + private},
		{"oversize reply", http.StatusOK, strings.Repeat(" ", supportJSONLimit+1)},
		{"unknown phase", http.StatusOK, `{"phase":"` + private + `"}`},
		{"free text manager", http.StatusOK, `{"phase":"active","peer":{"version":"0.5.4","manager":"` + private + `"}}`},
		{"unknown step", http.StatusOK, `{"phase":"active","proposal":{"id":1,"step":"` + private + `"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/desktop-info" {
					fmt.Fprintf(w, `{"product":"planetcrafter-player-sync","protocol":1,"csrf":%q}`, strings.Repeat("a", 64))
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			var out bytes.Buffer
			err := runSupport(t.Context(), []string{"-listen", server.Listener.Addr().String(), "status"}, &out)
			if err == nil || out.Len() != 0 || strings.Contains(err.Error(), private) {
				t.Fatal("support failed to reject or redact an unexpected response")
			}
		})
	}
}

func TestSupportCLIRejectsUntrustedArguments(t *testing.T) {
	cases := [][]string{
		{"-listen", "localhost:48120", "status"},
		{"-listen", "192.0.2.1:48120", "status"},
		{"-listen", "127.0.0.2:48120", "status"},
		{"-listen", "127.0.0.1:0", "status"},
		{"join", "private-code"},
		{"suggest", "unknown-step"},
		{"end", "extra"},
	}
	for _, args := range cases {
		var out bytes.Buffer
		err := runSupport(t.Context(), args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "private-code") {
			t.Fatal("support accepted invalid arguments or printed private input")
		}
	}
}
