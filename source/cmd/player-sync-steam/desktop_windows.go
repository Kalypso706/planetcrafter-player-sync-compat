package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

const desktopOrigin = "http://127.0.0.1:48120"

// Keep the capability in the local request body, away from process arguments,
// Steam's log and browser history. There is no browser or second game request.
func prepareGuest(ctx context.Context, gameExe, connect string) (string, string, error) {
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, ResponseHeaderTimeout: 310 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	var info struct {
		Product, CSRF      string
		InvitePreparedJoin bool
	}
	call := func(ctx context.Context, action, id, offer string, out any) bool {
		method, path := "GET", "/api/desktop-info"
		var body io.Reader
		if action != "" {
			method, path = "POST", "/api/steam-guest"
			raw, err := json.Marshal(map[string]string{"action": action, "id": id, "connect": connect, "offer": offer})
			if err != nil {
				return false
			}
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, desktopOrigin+path, body)
		if err != nil {
			return false
		}
		if action != "" {
			req.Header.Set("Origin", desktopOrigin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", info.CSRF)
		}
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 16384)).Decode(out) == nil
	}
	start, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var receipt struct{ ID string }
	if !call(start, "", "", "", &info) || info.Product != "planetcrafter-player-sync" || info.CSRF == "" || !info.InvitePreparedJoin ||
		!call(start, "begin", "", "", &receipt) || len(receipt.ID) != 32 {
		return "", "", errors.New("open Player Sync and select your mod manager before accepting the Steam invitation")
	}
	// Leave time to stage the files before the desktop reservation expires.
	host, stopHost := context.WithTimeout(ctx, 2*time.Minute)
	offer, err := requestHostPreparation(host, gameExe, connect)
	stopHost()
	if err != nil {
		report, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		var ignored struct{ OK bool }
		call(report, "failed", receipt.ID, "", &ignored)
		return "", "", err
	}
	var release struct{ Assembly, Generation string }
	if !call(ctx, "stage", receipt.ID, offer, &release) {
		return "", "", errors.New("the guest profile could not be prepared. See Player Sync")
	}
	return release.Assembly, release.Generation, nil
}
