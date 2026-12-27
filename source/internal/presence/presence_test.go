package presence

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	hostSteamID  = "76561197960265729"
	guestSteamID = "76561197960265730"
)

func fixtureLease(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, tokenBytes))
}

func TestTagMatchesOnlyReciprocalPair(t *testing.T) {
	left, right := Tag(hostSteamID, guestSteamID), Tag(guestSteamID, hostSteamID)
	if !ValidTag(left) || !ValidTag(right) || left == right || Complement(left) != right || Complement(right) != left {
		t.Fatal("the pair tags did not match in opposite directions")
	}
	if right == Tag("76561197960265731", hostSteamID) || Tag(hostSteamID, hostSteamID) != "" ||
		Tag("1", guestSteamID) != "" || Complement(strings.ToUpper(left)) != "" {
		t.Fatal("accepted an unrelated or invalid pair")
	}
}

func TestClientRegistersRenewsAndReleasesLease(t *testing.T) {
	lease := fixtureLease(9)
	tag := Tag(hostSteamID, guestSteamID)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error("unexpected HTTP method")
		}
		authorization := r.Header.Get("Authorization")
		switch r.URL.Path {
		case Path + "/pulse":
			var input PulseRequest
			raw, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(raw, &input) != nil ||
				len(input.Tags) != 1 || input.Tags[0] != tag || input.State != "idle" ||
				bytes.Contains(raw, []byte(hostSteamID)) || bytes.Contains(raw, []byte(guestSteamID)) {
				t.Error("pulse did not restrict request to state and pair tags")
			}
			result := PulseResponse{Peers: []Peer{{Tag: tag, State: "ready"}}}
			if authorization == "" {
				result.Lease = lease
			} else if authorization != "Bearer "+lease {
				t.Error("renewal used an unexpected lease")
			}
			_ = json.NewEncoder(w).Encode(result)
		case Path + "/logout":
			if authorization != "Bearer "+lease || r.ContentLength != 0 {
				t.Error("logout did not present only its lease")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := NewClient(server.URL)
	presence, err := client.Pulse(t.Context(), "", "idle", []string{tag})
	if err != nil || presence.Lease != lease || len(presence.Peers) != 1 || presence.Peers[0].Tag != tag {
		t.Fatal("initial pulse did not register the lease or return the matching tag", err)
	}
	presence, err = client.Pulse(t.Context(), presence.Lease, "idle", []string{tag})
	if err != nil || presence.Lease != lease {
		t.Fatal("renewal did not retain the lease", err)
	}
	if err := client.Logout(t.Context(), presence.Lease); err != nil {
		t.Fatal("logout failed", err)
	}
}

func TestClientRejectsRedirectOversizedAndUnrequestedPeers(t *testing.T) {
	lease, tag := fixtureLease(9), Tag(hostSteamID, guestSteamID)
	cases := map[string]struct {
		response func(http.ResponseWriter, *http.Request)
		err      error
	}{
		"redirect": {
			func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
			},
			ErrUnavailable,
		},
		"oversized": {
			func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, strings.Repeat(" ", MaxResponse+1))
			},
			ErrInvalid,
		},
		"unrequested tag": {
			func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(PulseResponse{Peers: []Peer{{Tag: Complement(tag), State: "ready"}}})
			},
			ErrInvalid,
		},
		"expired lease": {
			func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
			ErrUnauthorized,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != Path+"/pulse" {
					t.Error("the client followed a redirect")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				tc.response(w, r)
			}))
			defer server.Close()
			_, err := NewClient(server.URL).Pulse(t.Context(), lease, "idle", []string{tag})
			if !errors.Is(err, tc.err) {
				t.Fatal("unexpected pulse result", err)
			}
		})
	}
	if _, err := NewClient("http://playersync.example.test").Pulse(t.Context(), "", "idle", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("insecure non-loopback service origin was accepted", err)
	}
}
