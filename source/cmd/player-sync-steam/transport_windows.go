//go:build windows && amd64

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	steamGameAppID            = 1284190
	steamPreparationChannel   = 0x5055
	steamFriendRelationship   = 3
	steamPreparationSendFlags = 9 | 32 // ReliableNoNagle and AutoRestartBrokenSession.
	steamPreparationOrigin    = "https://playersync.active-iq.com/prepare#"
	steamHostAlphabet         = "ABCDEFGHJKMNPQRSTUVWXYZabcdefghjkmnpqrstuvxyz234"
	steamPreparationReply     = "PSREADY1 "
	steamPreparationLinkLimit = 512
)

// Only the prefix of the Windows SDK message is needed. Steam owns the
// rest and releases the complete message through its flat API.
type steamPreparationIdentity [136]byte

type steamPreparationMessage struct {
	data *byte
	size int32
	_    uint32 // HSteamNetConnection
	peer steamPreparationIdentity
}

type steamPreparationGameInfo struct {
	gameID uint64
	_      uint32 // IPv4
	_      uint16 // Game port
	_      uint16 // Query port
	_      uint64 // Lobby
}

type steamPreparationAPI struct {
	init, shutdown, callbacks                   *syscall.Proc
	user, utils, friends, messages              *syscall.Proc
	loggedOn, self, app, relationship, game     *syscall.Proc
	setID, getID, send, receive, release, close *syscall.Proc
}

func steamPreparationLibrary(gameExe string) (*syscall.DLL, steamPreparationAPI, error) {
	var api steamPreparationAPI
	if !filepath.IsAbs(gameExe) || !strings.EqualFold(filepath.Base(gameExe), "Planet Crafter.exe") {
		return nil, api, errors.New("Steam did not provide a Planet Crafter executable path.")
	}
	dll, err := syscall.LoadDLL(filepath.Join(filepath.Dir(gameExe),
		"Planet Crafter_Data", "Plugins", "x86_64", "steam_api64.dll"))
	if err != nil {
		return nil, api, errors.New("Planet Crafter's Steam API library could not be opened.")
	}
	for _, export := range []struct {
		name string
		proc **syscall.Proc
	}{
		{"SteamAPI_Init", &api.init},
		{"SteamAPI_Shutdown", &api.shutdown},
		{"SteamAPI_RunCallbacks", &api.callbacks},
		{"SteamAPI_SteamUser_v023", &api.user},
		{"SteamAPI_SteamUtils_v010", &api.utils},
		{"SteamAPI_SteamFriends_v017", &api.friends},
		{"SteamAPI_SteamNetworkingMessages_SteamAPI_v002", &api.messages},
		{"SteamAPI_ISteamUser_BLoggedOn", &api.loggedOn},
		{"SteamAPI_ISteamUser_GetSteamID", &api.self},
		{"SteamAPI_ISteamUtils_GetAppID", &api.app},
		{"SteamAPI_ISteamFriends_GetFriendRelationship", &api.relationship},
		{"SteamAPI_ISteamFriends_GetFriendGamePlayed", &api.game},
		{"SteamAPI_SteamNetworkingIdentity_SetSteamID64", &api.setID},
		{"SteamAPI_SteamNetworkingIdentity_GetSteamID64", &api.getID},
		{"SteamAPI_ISteamNetworkingMessages_SendMessageToUser", &api.send},
		{"SteamAPI_ISteamNetworkingMessages_ReceiveMessagesOnChannel", &api.receive},
		{"SteamAPI_SteamNetworkingMessage_t_Release", &api.release},
		{"SteamAPI_ISteamNetworkingMessages_CloseChannelWithUser", &api.close},
	} {
		proc, err := dll.FindProc(export.name)
		if err != nil {
			_ = dll.Release()
			return nil, api, errors.New("Planet Crafter's Steam API version is unsupported by this Player Sync helper.")
		}
		*export.proc = proc
	}
	return dll, api, nil
}

func steamPreparationHost(connect string) uint64 {
	if !validInviteCode(connect) {
		return 0
	}
	// Planet Crafter writes the least significant base-48 digit first.
	prefix := connect[:len(connect)-4]
	if prefix[len(prefix)-1] == steamHostAlphabet[0] {
		return 0
	}
	var host uint64
	for i := len(prefix) - 1; i >= 0; i-- {
		digit := uint64(strings.IndexByte(steamHostAlphabet, prefix[i]))
		if host > (^uint64(0)-digit)/uint64(len(steamHostAlphabet)) {
			return 0
		}
		host = host*uint64(len(steamHostAlphabet)) + digit
	}
	return host
}

func steamPreparationLink(payload string) string {
	link, ok := strings.CutPrefix(payload, steamPreparationReply)
	if !ok || len(link) > steamPreparationLinkLimit {
		return ""
	}
	fragment, ok := strings.CutPrefix(link, steamPreparationOrigin)
	if !ok || fragment == "" {
		return ""
	}
	for _, c := range fragment {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '_') {
			return ""
		}
	}
	return link
}

func (api steamPreparationAPI) readPreparationReply(messages uintptr, host uint64) (string, bool) {
	var message *steamPreparationMessage
	n, _, _ := api.receive.Call(messages, steamPreparationChannel, uintptr(unsafe.Pointer(&message)), 1)
	if n != 1 || message == nil {
		return "", false
	}
	defer func() { api.release.Call(uintptr(unsafe.Pointer(message))) }()
	sender, _, _ := api.getID.Call(uintptr(unsafe.Pointer(&message.peer)))
	if uint64(sender) != host || message.data == nil || message.size <= 0 ||
		int(message.size) > len(steamPreparationReply)+steamPreparationLinkLimit {
		return "", true
	}
	return steamPreparationLink(string(unsafe.Slice(message.data, int(message.size)))), true
}

func requestHostPreparation(ctx context.Context, gameExe, connect string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	host := steamPreparationHost(connect)
	if host == 0 {
		return "", errors.New("Steam did not provide a valid Planet Crafter invitation.")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dll, api, err := steamPreparationLibrary(gameExe)
	if err != nil {
		return "", err
	}
	defer dll.Release()
	initialized, _, _ := api.init.Call()
	if byte(initialized) == 0 {
		return "", errors.New("Steam could not initialize Planet Crafter for this invitation.")
	}
	defer api.shutdown.Call()
	user, _, _ := api.user.Call()
	utils, _, _ := api.utils.Call()
	friends, _, _ := api.friends.Call()
	messages, _, _ := api.messages.Call()
	if user == 0 || utils == 0 || friends == 0 || messages == 0 {
		return "", errors.New("Steam does not have an active Planet Crafter connection.")
	}
	loggedOn, _, _ := api.loggedOn.Call(user)
	app, _, _ := api.app.Call(utils)
	self, _, _ := api.self.Call(user)
	if byte(loggedOn) == 0 || uint32(app) != steamGameAppID || self == 0 || uint64(self) == host {
		return "", errors.New("Sign into Steam with the account that received the Planet Crafter invitation.")
	}
	relationship, _, _ := api.relationship.Call(friends, uintptr(host))
	if uint32(relationship) != steamFriendRelationship {
		return "", errors.New("The Planet Crafter invitation must be from a Steam friend.")
	}

	var peer steamPreparationIdentity
	api.setID.Call(uintptr(unsafe.Pointer(&peer)), uintptr(host))
	defer func() { api.close.Call(messages, uintptr(unsafe.Pointer(&peer)), steamPreparationChannel) }()
	request := []byte("PSPRE1 " + connect)
	tick := time.NewTicker(75 * time.Millisecond)
	defer tick.Stop()
	var nextSend time.Time
	var sent, sendErrors, ignored int
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("Steam host did not provide a preparation link (requests: %d, send errors: %d, ignored replies: %d): %w",
				sent, sendErrors, ignored, err)
		}
		api.callbacks.Call()
		if now := time.Now(); !now.Before(nextSend) {
			nextSend = now.Add(2 * time.Second)
			var game steamPreparationGameInfo
			playing, _, _ := api.game.Call(friends, uintptr(host), uintptr(unsafe.Pointer(&game)))
			if byte(playing) != 0 && game.gameID&0xffffff == steamGameAppID {
				sent++
				result, _, _ := api.send.Call(messages, uintptr(unsafe.Pointer(&peer)), uintptr(unsafe.Pointer(&request[0])),
					uintptr(len(request)), steamPreparationSendFlags, steamPreparationChannel)
				if uint32(result) != 1 { // k_EResultOK
					sendErrors++
				}
			}
		}
		if link, received := api.readPreparationReply(messages, host); link != "" {
			return link, nil
		} else if received {
			ignored++
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}
