package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

var (
	ErrInvalid      = errors.New("the Steam presence request or response is invalid")
	ErrUnauthorized = errors.New("the presence lease is no longer available")
	ErrUnavailable  = errors.New("Steam presence is unavailable")
	ErrBusy         = errors.New("the Steam presence service is busy")
)

type Client struct {
	origin string
	http   *http.Client
}

func NewClient(origin string) *Client {
	return &Client{
		origin: normalizedOrigin(origin),
		http: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func normalizedOrigin(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Hostname() == "" || parsed.Opaque != "" || parsed.User != nil ||
		parsed.Fragment != "" || parsed.RawFragment != "" || parsed.RawQuery != "" ||
		parsed.ForceQuery || parsed.RawPath != "" || (parsed.Path != "" && parsed.Path != "/") {
		return ""
	}
	ip := net.ParseIP(parsed.Hostname())
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (c *Client) Pulse(ctx context.Context, lease, state string, tags []string) (PulseResponse, error) {
	if (lease != "" && !ValidToken(lease)) || !ValidState(state) || len(tags) > MaxTags {
		return PulseResponse{}, ErrInvalid
	}
	requested := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !ValidTag(tag) || requested[tag] {
			return PulseResponse{}, ErrInvalid
		}
		requested[tag] = true
	}
	if tags == nil {
		tags = []string{}
	}
	var result PulseResponse
	if err := c.post(ctx, "/pulse", lease, PulseRequest{State: state, Tags: tags}, &result); err != nil {
		return PulseResponse{}, err
	}
	if result.Lease == "" {
		result.Lease = lease
	}
	if !ValidToken(result.Lease) || (lease != "" && result.Lease != lease) || len(result.Peers) > MaxPeers {
		return PulseResponse{}, ErrInvalid
	}
	for _, peer := range result.Peers {
		if !requested[peer.Tag] || !ValidState(peer.State) {
			return PulseResponse{}, ErrInvalid
		}
		delete(requested, peer.Tag)
	}
	return result, nil
}

func (c *Client) Logout(ctx context.Context, lease string) error {
	if !ValidToken(lease) {
		return ErrInvalid
	}
	return c.post(ctx, "/logout", lease, nil, nil)
}

func (c *Client) post(ctx context.Context, route, lease string, body, response any) error {
	if c == nil || c.origin == "" {
		return ErrInvalid
	}
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return ErrInvalid
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+Path+route, bytes.NewReader(data))
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Cache-Control", "no-store")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if lease != "" {
		req.Header.Set("Authorization", "Bearer "+lease)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if response == nil {
			return ErrInvalid
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
		if err != nil || len(raw) > MaxResponse || json.Unmarshal(raw, response) != nil {
			return ErrInvalid
		}
		return nil
	case http.StatusNoContent:
		if response != nil {
			return ErrInvalid
		}
		return nil
	case http.StatusBadRequest:
		return ErrInvalid
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusGone:
		return ErrUnauthorized
	case http.StatusTooManyRequests, http.StatusInsufficientStorage:
		return ErrBusy
	default:
		return ErrUnavailable
	}
}
