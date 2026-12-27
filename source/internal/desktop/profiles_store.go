package desktop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	packLibraryFile        = "modpack-profiles.json"
	missingPackRevision    = "missing"
	maxPackLibrarySize     = 8 << 20
	maxPackProfiles        = 64
	maxPackActivationRoots = 64
)

var (
	packProfileIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	packLibraryWriteMu     sync.Mutex
	errPackLibraryConflict = errors.New("the modpack library changed. Refresh the saved profiles and try again")
)

type packProfile struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Items       []packItem `json:"items"`
}

type packActivation struct {
	Active   *packProfile `json:"active"`
	Previous *packProfile `json:"previous"`
}

type packLibrary struct {
	Profiles    []packProfile             `json:"profiles"`
	Activations map[string]packActivation `json:"activations"`
	Backups     []packBackup              `json:"backups,omitempty"`
}

func emptyPackLibrary() packLibrary {
	return packLibrary{Profiles: []packProfile{}, Activations: map[string]packActivation{}}
}

func validatePackProfile(profile packProfile) error {
	if !packProfileIDPattern.MatchString(profile.ID) {
		return errors.New("the modpack profile has an invalid ID")
	}
	nameLength := utf8.RuneCountInString(profile.Name)
	if strings.TrimSpace(profile.Name) == "" || nameLength > 80 ||
		!validPackText(profile.Name, false) {
		return errors.New("enter a modpack profile name of up to 80 characters")
	}
	if utf8.RuneCountInString(profile.Description) > 512 || !validPackText(profile.Description, true) {
		return errors.New("enter a modpack profile description of up to 512 characters")
	}
	return validatePackItems(profile.Items)
}

func validPackText(text string, multiline bool) bool {
	return utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t'))
	}) == -1
}

func validatePackLibrary(library packLibrary) error {
	if library.Profiles == nil || library.Activations == nil {
		return errors.New("the modpack library must contain a profile list and activation map")
	}
	if len(library.Profiles) > maxPackProfiles || len(library.Activations) > maxPackActivationRoots {
		return errors.New("the modpack library exceeds its profile or activation limit")
	}
	seen := make(map[string]bool, len(library.Profiles))
	for _, profile := range library.Profiles {
		if err := validatePackProfile(profile); err != nil {
			return err
		}
		if seen[profile.ID] {
			return errors.New("the modpack library contains a duplicate profile ID")
		}
		seen[profile.ID] = true
	}
	for root, snapshots := range library.Activations {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root ||
			!strings.EqualFold(filepath.Base(root), "BepInEx") || !validPackText(root, false) {
			return errors.New("the modpack library contains an invalid activation location")
		}
		for _, profile := range []*packProfile{snapshots.Active, snapshots.Previous} {
			if profile != nil {
				if err := validatePackProfile(*profile); err != nil {
					return err
				}
			}
		}
	}
	return validatePackBackups(library.Backups)
}

func loadPackLibrary(dir string) (packLibrary, string, error) {
	if dir == "" {
		return packLibrary{}, "", errors.New("the modpack library location is unavailable")
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return emptyPackLibrary(), missingPackRevision, nil
	}
	if err != nil {
		return packLibrary{}, "", errors.New("the modpack library folder could not be opened")
	}
	defer root.Close()
	raw, revision, err := readPackLibrary(root)
	if err != nil {
		return packLibrary{}, "", err
	}
	if revision == missingPackRevision {
		return emptyPackLibrary(), revision, nil
	}
	library, err := decodePackLibrary(raw)
	if err != nil {
		return packLibrary{}, "", err
	}
	return library, revision, nil
}

func decodePackLibrary(raw []byte) (packLibrary, error) {
	var library packLibrary
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&library); err != nil {
		return packLibrary{}, errors.New("the modpack library contains invalid profile data")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return packLibrary{}, errors.New("the modpack library contains trailing data")
	}
	if err := validatePackLibrary(library); err != nil {
		return packLibrary{}, err
	}
	return library, nil
}

func savePackLibrary(dir, revision string, library packLibrary) (string, error) {
	if dir == "" {
		return "", errors.New("the modpack library location is unavailable")
	}
	if revision != missingPackRevision && !modpackSHA256Pattern.MatchString(revision) {
		return "", errPackLibraryConflict
	}
	if err := validatePackLibrary(library); err != nil {
		return "", err
	}
	raw, err := json.Marshal(library)
	if err != nil || len(raw) > maxPackLibrarySize {
		return "", errors.New("the modpack library exceeds its storage limit")
	}
	// Prepare earlier than the revision check to keep the commit interval short.
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("the modpack library folder could not be created")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errors.New("the modpack library folder could not be opened")
	}
	defer root.Close()
	f, err := createUnique(root, ".modpack-library-", ".part")
	if err != nil {
		return "", errors.New("the modpack library could not be staged")
	}
	temp := filepath.Base(f.Name())
	defer root.Remove(temp)
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if errors.Join(err, f.Close()) != nil {
		return "", errors.New("the modpack library could not be written")
	}

	packLibraryWriteMu.Lock()
	defer packLibraryWriteMu.Unlock()
	currentRaw, current, err := readPackLibrary(root)
	if err != nil {
		return "", err
	}
	if current != revision {
		return "", errPackLibraryConflict
	}
	if current != missingPackRevision {
		if _, err := decodePackLibrary(currentRaw); err != nil {
			return "", err
		}
	}
	if err := root.Rename(temp, packLibraryFile); err != nil {
		return "", errors.New("the modpack library could not be replaced")
	}
	return packLibraryRevision(raw), nil
}

func readPackLibrary(root *os.Root) ([]byte, string, error) {
	info, err := root.Lstat(packLibraryFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, missingPackRevision, nil
	}
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > maxPackLibrarySize {
		return nil, "", errors.New("the modpack library is unreadable, redirected or too large")
	}
	f, err := setupOpenDLL(root, packLibraryFile, info)
	if err != nil {
		return nil, "", errors.New("the modpack library changed during inspection")
	}
	defer f.Close()
	linked, err := bridgeHardLink(f, info)
	if err != nil || linked {
		return nil, "", errors.New("the modpack library must be a private regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil, "", errors.New("the modpack library changed during inspection")
	}
	return raw, packLibraryRevision(raw), nil
}

func packLibraryRevision(raw []byte) string {
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}
