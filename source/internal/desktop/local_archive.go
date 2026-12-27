package desktop

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

const (
	maxLocalZIPBytes     = 32 << 20
	maxLocalZIPExpanded  = 64 << 20
	maxLocalZIPFileBytes = 24 << 20
	maxLocalZIPEntries   = 512
)

type localArchive struct {
	ID            string
	SHA256        string
	ArchiveSHA256 string
	Version       string
	Files         map[string][]byte
	dependencies  []string
}

type localArchiveManifest struct {
	Name         string   `json:"name"`
	Version      string   `json:"version_number"`
	Website      string   `json:"website_url"`
	Description  string   `json:"description"`
	Dependencies []string `json:"dependencies"`
}

var (
	localVersionPattern    = regexp.MustCompile(`^[0-9]{1,8}\.[0-9]{1,8}\.[0-9]{1,8}$`)
	localDependencyPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}-[A-Za-z0-9_]{1,64}-[0-9]{1,8}\.[0-9]{1,8}\.[0-9]{1,8}$`)
)

func parseLocalArchive(data []byte) (*localArchive, error) {
	reader, err := openLocalZIP(data)
	if err != nil {
		return nil, err
	}
	members, dlls, err := localArchiveMembers(reader)
	if err != nil {
		return nil, err
	}
	if len(dlls) != 1 {
		return nil, errors.New("the ZIP must contain one DLL with a valid filename")
	}
	dll := dlls[0]
	prefix, metadataPrefix := localArchiveLayout(dll)
	archive := &localArchive{
		ID: modpackID(path.Base(dll)), ArchiveSHA256: localArchiveDigest(data),
		Files: make(map[string][]byte, len(members)),
	}
	for name, member := range members {
		switch {
		case strings.HasPrefix(name, prefix):
			content, err := readLocalArchiveFile(member)
			if err != nil {
				return nil, err
			}
			archive.Files[strings.TrimPrefix(name, prefix)] = content
			if name == dll {
				if !managedLocalDLL(content) {
					return nil, errors.New("the plugin is not a managed .NET DLL")
				}
				archive.SHA256 = localArchiveDigest(content)
			}
		case strings.HasPrefix(name, metadataPrefix) && localManifestAsset(strings.TrimPrefix(name, metadataPrefix)):
			// Standard package metadata is outside the BepInEx plugin directory.
			content, err := readLocalArchiveFile(member)
			if err != nil {
				return nil, err
			}
			if strings.EqualFold(name, metadataPrefix+"manifest.json") {
				if err := archive.readManifest(content); err != nil {
					return nil, err
				}
			}
		default:
			return nil, errors.New("the ZIP contains files outside its plugin directory")
		}
	}
	return archive, nil
}

func openLocalZIP(data []byte) (*zip.Reader, error) {
	if len(data) == 0 || len(data) > maxLocalZIPBytes {
		return nil, errors.New("choose a ZIP up to 32 MiB")
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(reader.File) == 0 || len(reader.File) > maxLocalZIPEntries {
		return nil, errors.New("the ZIP is unreadable, empty or has too many entries")
	}
	return reader, nil
}

func localArchiveMembers(reader *zip.Reader) (map[string]*zip.File, []string, error) {
	members := make(map[string]*zip.File, len(reader.File))
	seen := make(map[string]localMemberPath, len(reader.File))
	var dlls []string
	var total uint64
	for _, member := range reader.File {
		name := strings.TrimSuffix(member.Name, "/")
		memberType := member.Mode().Type()
		isDir := memberType == fs.ModeDir
		if (memberType != 0 && !isDir) ||
			(!isDir && name != member.Name) ||
			!validLocalArchivePath(name) ||
			!recordLocalMemberPath(seen, name, isDir) {
			return nil, nil, errors.New("the ZIP has a linked, unsafe or duplicate path")
		}
		if member.Flags&1 != 0 {
			return nil, nil, errors.New("password-protected ZIP files are unsupported")
		}
		if isDir {
			if member.UncompressedSize64 != 0 || !strings.HasSuffix(member.Name, "/") {
				return nil, nil, errors.New("the ZIP contains an invalid directory")
			}
			continue
		}
		if member.UncompressedSize64 > maxLocalZIPFileBytes ||
			member.UncompressedSize64 > maxLocalZIPExpanded-total {
			return nil, nil, errors.New("the ZIP expands beyond the supported size")
		}
		total += member.UncompressedSize64
		if strings.EqualFold(path.Ext(name), ".dll") {
			if modpackID(path.Base(name)) == "" {
				return nil, nil, errors.New("the ZIP contains a DLL with an unsupported filename")
			}
			dlls = append(dlls, name)
		}
		members[name] = member
	}
	if len(dlls) == 0 {
		return nil, nil, errors.New("no plugin DLL was found in the ZIP")
	}
	return members, dlls, nil
}

type localMemberPath struct {
	name     string
	dir      bool
	explicit bool
}

func recordLocalMemberPath(seen map[string]localMemberPath, name string, dir bool) bool {
	explicit := true
	for name != "." {
		key := strings.ToLower(name)
		previous, exists := seen[key]
		if exists && (previous.name != name || previous.dir != dir || (previous.explicit && explicit)) {
			return false
		}
		seen[key] = localMemberPath{name, dir, explicit || previous.explicit}
		name, dir, explicit = path.Dir(name), true, false
	}
	return true
}

func validLocalArchivePath(name string) bool {
	if len(name) > 200 || !fs.ValidPath(name) || name == "." {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 10 {
		return false
	}
	for _, part := range parts {
		if len(part) > 100 || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") ||
			strings.ContainsAny(part, `\:<>"|?*`) {
			return false
		}
		for _, char := range part {
			// Restrict imports to portable names. Unicode case folding and Windows
			// device aliases can otherwise cause two members to name one file.
			if char < 0x20 || char > 0x7e {
				return false
			}
		}
		base, _, _ := strings.Cut(strings.ToLower(part), ".")
		base = strings.TrimRight(base, " ")
		switch base {
		case "con", "prn", "aux", "nul", "conin$", "conout$":
			return false
		}
		if len(base) == 4 && base[3] >= '0' && base[3] <= '9' &&
			(strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) {
			return false
		}
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".exe", ".com", ".cpl", ".scr", ".msi", ".msp", ".bat", ".cmd", ".ps1", ".vbs", ".lnk", ".url", ".desktop", ".sh", ".so", ".dylib":
		return false
	}
	return true
}

func localArchiveLayout(dll string) (payload, metadata string) {
	parts := strings.Split(dll, "/")
	// Recognize a normal manager ZIP, with or without one wrapping directory.
	for index := 0; index < len(parts)-1 && index < 2; index++ {
		count := 0
		switch {
		case strings.EqualFold(parts[index], "plugins"):
			count = 1
		case strings.EqualFold(parts[index], "BepInEx") &&
			index+2 < len(parts) && strings.EqualFold(parts[index+1], "plugins"):
			count = 2
		}
		if count != 0 {
			if index > 0 {
				metadata = strings.Join(parts[:index], "/") + "/"
			}
			return strings.Join(parts[:index+count], "/") + "/", metadata
		}
	}
	dir := path.Dir(dll)
	if dir == "." {
		return "", ""
	}
	return dir + "/", dir + "/"
}

func localManifestAsset(name string) bool {
	name = strings.ToLower(name)
	if strings.ContainsRune(name, '/') {
		return false
	}
	switch name {
	case "manifest.json", "icon.png", "readme", "readme.md", "readme.txt",
		"changelog", "changelog.md", "changelog.txt", "license", "license.md", "license.txt":
		return true
	}
	return false
}

func readLocalArchiveFile(member *zip.File) ([]byte, error) {
	body, err := member.Open()
	if err != nil {
		return nil, errors.New("a ZIP file member could not be opened")
	}
	defer body.Close()
	content, err := io.ReadAll(io.LimitReader(body, int64(member.UncompressedSize64)+1))
	if err != nil || uint64(len(content)) != member.UncompressedSize64 {
		return nil, errors.New("a ZIP file member is damaged")
	}
	return content, nil
}

func (a *localArchive) readManifest(data []byte) error {
	var manifest localArchiveManifest
	if len(data) > 64<<10 || json.Unmarshal(data, &manifest) != nil ||
		!localVersionPattern.MatchString(manifest.Version) || len(manifest.Dependencies) > 64 {
		return errors.New("the ZIP has an invalid manager manifest")
	}
	for _, dependency := range manifest.Dependencies {
		if !localDependencyPattern.MatchString(dependency) {
			return errors.New("the ZIP has an invalid manager dependency")
		}
	}
	a.Version, a.dependencies = manifest.Version, manifest.Dependencies
	return nil
}

func localArchiveDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
