package desktop

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

var (
	errSteamOptionsVDF = errors.New("Steam configuration has an invalid or ambiguous structure")
	steamOptionsPath   = []string{"Software", "Valve", "Steam", "apps", planetCrafterAppID, "LaunchOptions"}
)

type steamOptionToken struct {
	steamVDFToken
	start, end int
}

type steamOptionReader struct {
	raw  string
	rest steamVDF
}

// Reuse Steam's tokenizer while retaining source positions for a narrow patch.
func (r *steamOptionReader) next() steamOptionToken {
	rest := string(r.rest)
	for {
		rest = strings.TrimLeft(rest, " \t\r\n")
		if !strings.HasPrefix(rest, "//") {
			break
		}
		_, rest, _ = strings.Cut(rest, "\n")
	}
	start := len(r.raw) - len(rest)
	r.rest = steamVDF(rest)
	token := r.rest.next()
	return steamOptionToken{token, start, len(r.raw) - len(r.rest)}
}

type steamOptionVisitor func(path []string, key, value steamOptionToken) error
type steamOptionClose func(path []string, closing steamOptionToken)

func walkSteamOptions(raw, root string, visit steamOptionVisitor, closeObject steamOptionClose) error {
	if strings.ContainsRune(raw, 0) {
		return errSteamOptionsVDF
	}
	reader := steamOptionReader{raw: raw, rest: steamVDF(strings.TrimPrefix(raw, "\uFEFF"))}
	key, open := reader.next(), reader.next()
	if key.kind != 's' || !strings.EqualFold(key.value, root) || open.kind != '{' {
		return errSteamOptionsVDF
	}
	if err := reader.object(nil, visit, closeObject); err != nil {
		return err
	}
	if reader.next().kind != 0 {
		return errSteamOptionsVDF
	}
	return nil
}

func (r *steamOptionReader) object(path []string, visit steamOptionVisitor, closeObject steamOptionClose) error {
	if len(path) > 32 {
		return errSteamOptionsVDF
	}
	for {
		key := r.next()
		if key.kind == '}' {
			if closeObject != nil {
				closeObject(path, key)
			}
			return nil
		}
		if key.kind != 's' {
			return errSteamOptionsVDF
		}
		value := r.next()
		if value.kind != 's' && value.kind != '{' {
			return errSteamOptionsVDF
		}
		if err := visit(path, key, value); err != nil {
			return err
		}
		if value.kind == '{' {
			if err := r.object(append(path, key.value), visit, closeObject); err != nil {
				return err
			}
		}
	}
}

type steamOptionLocation struct {
	appsClose, appKey, appClose steamOptionToken
	key, value                  steamOptionToken
}

func findSteamOption(raw string) (steamOptionLocation, error) {
	var location steamOptionLocation
	var seen [6]bool
	err := walkSteamOptions(raw, "UserLocalConfigStore", func(path []string, key, value steamOptionToken) error {
		n := len(path)
		if n >= len(steamOptionsPath) ||
			!slices.EqualFunc(path, steamOptionsPath[:n], strings.EqualFold) ||
			!strings.EqualFold(key.value, steamOptionsPath[n]) {
			return nil
		}
		last := n == len(steamOptionsPath)-1
		if seen[n] || last && value.kind != 's' || !last && value.kind != '{' {
			return errSteamOptionsVDF
		}
		seen[n] = true
		if last {
			location.key, location.value = key, value
		} else if n == len(steamOptionsPath)-2 {
			location.appKey = key
		}
		return nil
	}, func(path []string, close steamOptionToken) {
		switch {
		case slices.EqualFunc(path, steamOptionsPath[:4], strings.EqualFold):
			location.appsClose = close
		case slices.EqualFunc(path, steamOptionsPath[:5], strings.EqualFold):
			location.appClose = close
		}
	})
	return location, err
}

func inspectSteamOption(raw []byte) (value string, present bool, err error) {
	location, err := findSteamOption(string(raw))
	if err != nil || location.value.kind == 0 {
		return "", false, err
	}
	return location.value.value, true, nil
}

var steamOptionEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"")

func steamOptionQuote(value string) string {
	return "\"" + steamOptionEscaper.Replace(value) + "\""
}

func steamOptionEntry(value string) string {
	return "\"LaunchOptions\"\t\t" + steamOptionQuote(value)
}

// This compact layout is reserved for a new app record. A missing key in an
// existing app uses the normal insertion path, which adds no trailing tab.
func steamOptionNewApp(value string) string {
	return steamOptionQuote(planetCrafterAppID) + "\t{" + steamOptionEntry(value) + "\t}"
}

func editSteamOption(raw []byte, value string, remove bool) ([]byte, error) {
	if strings.ContainsAny(value, "\x00\r\n") {
		return nil, errSteamOptionsVDF
	}
	text := string(raw)
	loc, err := findSteamOption(text)
	if err != nil {
		return nil, err
	}
	var start, end int
	var insert string
	switch {
	case remove && loc.key.kind == 0:
		return raw, nil
	case remove:
		start, end = loc.key.start, loc.value.end
		if text[loc.appKey.start:loc.appClose.end] == steamOptionNewApp(loc.value.value) {
			start, end = loc.appKey.start, loc.appClose.end
		}
		start, end = steamOptionRemoveSpan(text, start, end)
	case loc.key.kind != 0:
		if loc.value.value == value {
			return raw, nil
		}
		start, end, insert = loc.value.start, loc.value.end, steamOptionQuote(value)
	case loc.appClose.kind != 0:
		start, insert = steamOptionInsertAt(text, loc.appClose.start, steamOptionEntry(value))
		end = start
	case loc.appsClose.kind != 0:
		start, insert = steamOptionInsertAt(text, loc.appsClose.start, steamOptionNewApp(value))
		end = start
	default:
		return nil, errSteamOptionsVDF
	}
	next := make([]byte, 0, len(raw)-(end-start)+len(insert))
	next = append(next, raw[:start]...)
	next = append(next, insert...)
	return append(next, raw[end:]...), nil
}

func steamOptionLineStart(raw string, offset int) int {
	return strings.LastIndexByte(raw[:offset], '\n') + 1
}

func steamOptionInsertAt(raw string, close int, entry string) (int, string) {
	line := steamOptionLineStart(raw, close)
	indent := raw[line:close]
	if line == 0 || strings.Trim(indent, " \t") != "" {
		return close, entry
	}
	newline := "\n"
	if line > 1 && raw[line-2] == '\r' {
		newline = "\r\n"
	}
	return line, indent + "\t" + entry + newline
}

func steamOptionRemoveSpan(raw string, start, end int) (int, int) {
	line := steamOptionLineStart(raw, start)
	tail := strings.IndexByte(raw[end:], '\n')
	if tail >= 0 && strings.Trim(raw[line:start], " \t") == "" && strings.Trim(raw[end:end+tail], " \t\r") == "" {
		return line, end + tail + 1
	}
	return start, end
}

func mostRecentSteamAccount(raw []byte) (string, error) {
	type account struct {
		number                uint64
		mostRecent, autoLogin bool
	}
	var mostRecent, autoLogin, soleAccount string
	var hasMostRecent bool
	accounts := map[string]account{}
	err := walkSteamOptions(string(raw), "users", func(path []string, key, value steamOptionToken) error {
		switch {
		case len(path) == 0:
			id, err := strconv.ParseUint(key.value, 10, 64)
			if err != nil || id <= steamID64Individual || id-steamID64Individual > 0xffffffff ||
				strconv.FormatUint(id, 10) != key.value || value.kind != '{' {
				return errSteamOptionsVDF
			}
			if _, found := accounts[key.value]; found {
				return errSteamOptionsVDF
			}
			number := id - steamID64Individual
			accounts[key.value] = account{number: number}
			soleAccount = strconv.FormatUint(number, 10)
		case len(path) == 1 && (strings.EqualFold(key.value, "MostRecent") || strings.EqualFold(key.value, "AutoLogin")):
			entry := accounts[path[0]]
			flag, selected := &entry.autoLogin, &autoLogin
			if strings.EqualFold(key.value, "MostRecent") {
				flag, selected = &entry.mostRecent, &mostRecent
				hasMostRecent = true
			}
			if *flag || value.kind != 's' || (value.value != "0" && value.value != "1") {
				return errSteamOptionsVDF
			}
			*flag = true
			accounts[path[0]] = entry
			if value.value == "1" {
				if *selected != "" {
					return errSteamAccountUnavailable
				}
				*selected = strconv.FormatUint(entry.number, 10)
			}
		}
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	if hasMostRecent {
		if mostRecent != "" && (autoLogin == "" || autoLogin == mostRecent) {
			return mostRecent, nil
		}
		return "", errSteamAccountUnavailable
	}
	if autoLogin != "" {
		return autoLogin, nil
	}
	if len(accounts) == 1 {
		return soleAccount, nil
	}
	return "", errSteamAccountUnavailable
}
