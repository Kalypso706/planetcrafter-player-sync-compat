package desktop

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"planetcrafter-player-sync/internal/presence"
)

const (
	steamFriendsFileLimit   = 2 << 20
	steamFriendsRosterLimit = 2048
	steamFriendNameLimit    = 256
)

// Cached personas supply discovery candidates only. They may include an
// account Steam has since removed from the roster. Delta requires current
// friendship evidence before displaying a peer or authorizing an invitation.
func detectSteamFriends(ctx context.Context, self string) map[string]string {
	if ctx.Err() != nil || !presence.ValidSteamID(self) {
		return nil
	}
	id, _ := strconv.ParseUint(self, 10, 64)
	account := strconv.FormatUint(id-steamID64Individual, 10)
	process, ok := steamPresenceClient()
	if !ok || readSteamConnectedAccount(process, time.Now()) != self {
		return nil
	}
	root, err := os.OpenRoot(process.root)
	if err != nil {
		return nil
	}
	defer root.Close()
	path := filepath.Join("userdata", account, "config", "localconfig.vdf")
	before, err := root.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || bridgeReparse(before) || before.Size() > steamFriendsFileLimit {
		return nil
	}
	file, err := root.OpenFile(path, steamPresenceReadFlags, 0)
	if err != nil {
		return nil
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || before.Size() != opened.Size() ||
		!before.ModTime().Equal(opened.ModTime()) {
		return nil
	}
	friends := parseSteamCachedFriends(ctx, file, self)
	after, err := root.Lstat(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || ctx.Err() != nil {
		return nil
	}
	current, ok := steamPresenceClient()
	if !ok || current != process || readSteamConnectedAccount(current, time.Now()) != self {
		return nil
	}
	return friends
}

func parseSteamCachedFriends(ctx context.Context, input io.Reader, self string) map[string]string {
	input = io.LimitReader(input, steamFriendsFileLimit)
	reader := bufio.NewReader(input)
	if bom, _ := reader.Peek(3); string(bom) == "\uFEFF" {
		_, _ = reader.Discard(3)
	}
	kind, root := steamFriendToken(reader, len("UserLocalConfigStore"))
	if kind != 's' || !strings.EqualFold(root, "UserLocalConfigStore") {
		return nil
	}
	if kind, _ := steamFriendToken(reader, 0); kind != '{' {
		return nil
	}
	for ctx.Err() == nil {
		kind, key := steamFriendToken(reader, len("Friends"))
		if kind != 's' {
			return nil
		}
		if strings.EqualFold(key, "Friends") {
			if kind, _ := steamFriendToken(reader, 0); kind == '{' {
				return steamCachedRoster(ctx, reader, self)
			}
			return nil
		}
		if !skipSteamFriendValue(reader) {
			return nil
		}
	}
	return nil
}

func steamCachedRoster(ctx context.Context, reader *bufio.Reader, self string) map[string]string {
	friends := make(map[string]string)
	for ctx.Err() == nil {
		kind, key := steamFriendToken(reader, 10)
		if kind == '}' {
			return friends
		}
		if kind != 's' {
			break
		}
		number, err := strconv.ParseUint(key, 10, 32)
		if err != nil || number == 0 || strconv.FormatUint(number, 10) != key ||
			steamID64ForAccount(uint32(number)) == self {
			if !skipSteamFriendValue(reader) {
				break
			}
			continue
		}
		if kind, _ := steamFriendToken(reader, 0); kind != '{' {
			break
		}
		name, ok := steamCachedPersona(ctx, reader)
		if !ok {
			break
		}
		id := steamID64ForAccount(uint32(number))
		if _, duplicate := friends[id]; duplicate || len(friends) >= steamFriendsRosterLimit {
			break
		}
		friends[id] = name
	}
	return nil
}

func steamCachedPersona(ctx context.Context, reader *bufio.Reader) (string, bool) {
	var name string
	seen := false
	for ctx.Err() == nil {
		kind, key := steamFriendToken(reader, len("Name"))
		switch kind {
		case '}':
			return name, true
		case 's':
			if strings.EqualFold(key, "Name") {
				kind, value := steamFriendToken(reader, steamFriendNameLimit)
				if seen || kind != 's' {
					return "", false
				}
				seen = true
				if utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
					return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
				}) < 0 {
					name = strings.TrimSpace(value)
				}
			} else if !skipSteamFriendValue(reader) {
				return "", false
			}
		default:
			return "", false
		}
	}
	return "", false
}

func skipSteamFriendValue(reader *bufio.Reader) bool {
	kind, _ := steamFriendToken(reader, 0)
	if kind == 's' {
		return true
	}
	if kind != '{' {
		return false
	}
	for depth := 1; depth > 0; {
		kind, _ := steamFriendToken(reader, 0)
		switch kind {
		case '{':
			depth++
			if depth > 32 {
				return false
			}
		case '}':
			depth--
		case 's':
		default:
			return false
		}
	}
	return true
}

// Stream the structural tokens. Unrelated values are discarded without
// decoding, retaining or exposing them. The caller requests text only for
// narrowly bounded structural keys, account numbers and persona names.
func steamFriendToken(reader *bufio.Reader, capture int) (byte, string) {
	for {
		ch, err := reader.ReadByte()
		if err != nil {
			return 0, ""
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			continue
		case '{', '}':
			return ch, ""
		case '/':
			if slash, err := reader.ReadByte(); err != nil || slash != '/' {
				return 0, ""
			}
			for ch != '\n' {
				ch, err = reader.ReadByte()
				if err != nil {
					return 0, ""
				}
			}
		case '"':
			return steamFriendQuoted(reader, capture)
		default:
			return 0, ""
		}
	}
}

func steamFriendQuoted(reader *bufio.Reader, capture int) (byte, string) {
	var value strings.Builder
	for {
		ch, err := reader.ReadByte()
		if err != nil {
			return 0, ""
		}
		if ch == '"' {
			if value.Len() > capture {
				return 's', ""
			}
			return 's', value.String()
		}
		if ch == '\\' {
			next, err := reader.Peek(1)
			if err != nil {
				return 0, ""
			}
			if next[0] == '"' || next[0] == '\\' {
				ch, _ = reader.ReadByte()
			}
		}
		if capture > 0 && value.Len() <= capture {
			value.WriteByte(ch)
		}
	}
}
