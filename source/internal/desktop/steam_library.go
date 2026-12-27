package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const (
	planetCrafterAppID = "1284190"
	steamLibraryLimit  = 64
	steamVDFLimit      = 1 << 20
)

var (
	planetSteamApp = regexp.MustCompile(`(?mi)^\s*"appid"\s+"1284190"\s*$`)
	planetSteamDir = regexp.MustCompile(`(?mi)^\s*"installdir"\s+"The Planet Crafter"\s*$`)
	errSteamVDF    = errors.New("invalid Steam library metadata")
)

type steamGame struct {
	library string
	dir     string
}

func nativeSteamRoots() []string {
	switch runtime.GOOS {
	case "linux":
		if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
			return []string{
				filepath.Join(home, ".local", "share", "Steam"),
				filepath.Join(home, ".steam", "steam"),
				filepath.Join(home, ".steam", "root"),
			}
		}
	case "windows":
		roots := registeredSteamRoots()
		for _, variable := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
			if path := os.Getenv(variable); filepath.IsAbs(path) {
				roots = append(roots, filepath.Join(path, "Steam"))
			}
		}
		return roots
	}
	return nil
}

func discoverySteamRoots() []string {
	roots := nativeSteamRoots()
	if runtime.GOOS == "linux" {
		if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
			roots = append(roots, filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", "data", "Steam"))
		}
	}
	return roots
}

func steamPathKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// steamGames finds installations from the client's actual library metadata.
// Missing default roots and libraries which do not hold this app are expected.
func steamGames(steamRoot string) (games []steamGame, issues int) {
	client, err := os.OpenRoot(steamRoot)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			issues++
		}
		return games, issues
	}
	data, present, readErr := readF7File(client, "steamapps/libraryfolders.vdf", steamVDFLimit)
	client.Close()
	libraries := []string{steamRoot}
	if present && readErr == nil {
		paths, err := steamLibraryPaths(string(data))
		if err != nil {
			issues++
		} else {
			libraries = append(libraries, paths...)
		}
	} else if readErr != nil {
		issues++
	}
	seen := make(map[string]bool, len(libraries))
	for _, path := range libraries {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			issues++
			continue
		}
		library, err := filepath.EvalSymlinks(path)
		if err != nil {
			issues++
			continue
		}
		key := steamPathKey(library)
		if seen[key] {
			continue
		}
		seen[key] = true
		game, present, err := scanSteamGame(library)
		if err != nil {
			issues++
		} else if present {
			games = append(games, game)
		}
	}
	return games, issues
}

func scanSteamGame(library string) (steamGame, bool, error) {
	root, err := os.OpenRoot(library)
	if err != nil {
		return steamGame{}, false, err
	}
	defer root.Close()
	manifest, present, err := readF7File(root, "steamapps/appmanifest_"+planetCrafterAppID+".acf", 128<<10)
	if err != nil || !present {
		return steamGame{}, false, err
	}
	const game = "steamapps/common/The Planet Crafter"
	if !planetSteamApp.Match(manifest) || !planetSteamDir.Match(manifest) ||
		!launchRegularFile(root, game+"/Planet Crafter.exe", false) {
		return steamGame{}, false, errors.New("Planet Crafter Steam manifest has no matching game")
	}
	return steamGame{library, filepath.Join(library, filepath.FromSlash(game))}, true, nil
}

// Steam uses Valve KeyValues for both the old indexed string format and the
// current indexed object format. Parse only the library path fields.
func steamLibraryPaths(raw string) ([]string, error) {
	vdf := steamVDF(strings.TrimPrefix(raw, "\uFEFF"))
	name := vdf.next()
	if !strings.EqualFold(name.value, "libraryfolders") || vdf.next().kind != '{' {
		return nil, errSteamVDF
	}
	var paths []string
	for {
		key := vdf.next()
		if key.kind == '}' && vdf.next().kind == 0 {
			return paths, nil
		}
		if key.kind != 's' {
			return nil, errSteamVDF
		}
		value := vdf.next()
		var path string
		switch value.kind {
		case 's':
			path = value.value
		case '{':
			var err error
			path, err = vdf.objectPath(1)
			if err != nil {
				return nil, err
			}
		default:
			return nil, errSteamVDF
		}
		if strings.Trim(key.value, "0123456789") == "" && key.value != "" && path != "" {
			if len(paths) == steamLibraryLimit {
				return nil, errSteamVDF
			}
			paths = append(paths, path)
		}
	}
}

type steamVDF string

type steamVDFToken struct {
	kind  byte
	value string
}

func (vdf *steamVDF) next() (token steamVDFToken) {
	raw := string(*vdf)
	defer func() { *vdf = steamVDF(raw) }()
	for {
		raw = strings.TrimLeft(raw, " \t\r\n")
		if !strings.HasPrefix(raw, "//") {
			break
		}
		_, raw, _ = strings.Cut(raw, "\n")
	}
	if raw == "" {
		return token
	}
	switch raw[0] {
	case '{', '}':
		token.kind, raw = raw[0], raw[1:]
		return token
	case '"':
		var value strings.Builder
		raw = raw[1:]
		for len(raw) > 0 {
			ch := raw[0]
			raw = raw[1:]
			if ch == '"' {
				return steamVDFToken{'s', value.String()}
			}
			if ch == '\\' && len(raw) > 0 && (raw[0] == '\\' || raw[0] == '"') {
				ch, raw = raw[0], raw[1:]
			}
			value.WriteByte(ch)
		}
		return steamVDFToken{kind: '?'}
	default:
		end := strings.IndexAny(raw, "{}\" \t\r\n")
		if end < 0 {
			end = len(raw)
		}
		token, raw = steamVDFToken{'s', raw[:end]}, raw[end:]
		return token
	}
}

func (vdf *steamVDF) objectPath(depth int) (string, error) {
	if depth > 12 {
		return "", errSteamVDF
	}
	var path string
	pathSeen := false
	for {
		key := vdf.next()
		if key.kind == '}' {
			return path, nil
		}
		if key.kind != 's' {
			return "", errSteamVDF
		}
		value := vdf.next()
		switch value.kind {
		case 's':
			if depth == 1 && strings.EqualFold(key.value, "path") {
				if pathSeen {
					return "", errSteamVDF
				}
				path, pathSeen = value.value, true
			}
		case '{':
			if _, err := vdf.objectPath(depth + 1); err != nil {
				return "", err
			}
		default:
			return "", errSteamVDF
		}
	}
}
