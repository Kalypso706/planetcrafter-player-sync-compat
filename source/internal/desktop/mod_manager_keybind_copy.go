package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

const managerArchitectKeybindLimit = 64 << 10

var errModManagerKeybinds = errors.New("The private ARCHITECT key bindings could not be verified. Review the local settings file before preparing or launching the copy.")

// Only the reviewed ARCHITECT DLL has a generated setting beside it. An
// identically named file in another plugin directory remains a package asset.
func modManagerArchitectKeybindPath(plan []nativePackage) (dll, config string) {
	for _, pkg := range plan {
		for member, digest := range pkg.Files {
			if !runtimePluginPath(member) || !strings.EqualFold(path.Base(member), "ARCHITECT.dll") {
				continue
			}
			if digest != sessionArchitectSHA || !validLocalArchivePath(member) || dll != "" && dll != member {
				return "", ""
			}
			dll = member
		}
	}
	if dll != "" {
		config = path.Join(path.Dir(dll), managerArchitectKeybinds)
	}
	return dll, config
}

func validateModManagerKeybinds(raw []byte) error {
	if len(raw) == 0 || len(raw) > managerArchitectKeybindLimit {
		return errModManagerKeybinds
	}
	fields, err := decodeManagerKeybindObject(raw)
	if err != nil {
		return errModManagerKeybinds
	}
	for action, encoded := range fields {
		if action == "_comment" {
			var comment *string
			if json.Unmarshal(encoded, &comment) != nil || comment == nil || len(*comment) > 1024 {
				return errModManagerKeybinds
			}
			continue
		}
		if !validModManagerKeybindWord(action) || action == "" {
			return errModManagerKeybinds
		}
		inputs, err := decodeManagerKeybindObject(encoded)
		if err != nil {
			return errModManagerKeybinds
		}
		for input, text := range inputs {
			var value *string
			if input != "kb" && input != "controller" || json.Unmarshal(text, &value) != nil ||
				value == nil || !validModManagerKeybindWord(*value) {
				return errModManagerKeybinds
			}
		}
	}
	return nil
}

// Unity KeyCode and ARCHITECT ControllerSlot values are enum member names.
func validModManagerKeybindWord(value string) bool {
	if len(value) > 80 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func readModManagerKeybindFile(ctx context.Context, root *os.Root, member string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := root.Lstat(member)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 ||
		info.Size() > managerArchitectKeybindLimit || verifySessionFolders(root, path.Dir(member)) != nil {
		return nil, errModManagerKeybinds
	}
	file, err := setupOpenDLL(root, member, info)
	if err != nil {
		return nil, errModManagerKeybinds
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, managerArchitectKeybindLimit+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil, errModManagerKeybinds
	}
	latest, err := root.Lstat(member)
	if err != nil || bridgeReparse(latest) || !sameVortexFile(info, latest) {
		return nil, errModManagerKeybinds
	}
	if linked, err := bridgeHardLink(file, latest); err != nil || linked {
		return nil, errModManagerKeybinds
	}
	if err := validateModManagerKeybinds(raw); err != nil {
		return nil, err
	}
	return raw, ctx.Err()
}

func copyModManagerKeybindFile(ctx context.Context, source, dll, member string) ([]byte, error) {
	root, err := openVortexAbsoluteDirectory(source)
	if err != nil {
		return nil, errModManagerKeybinds
	}
	defer root.Close()
	data, err := readModManagerKeybindFile(ctx, root, member)
	if err != nil || data == nil {
		return data, err
	}
	assembly, err := sessionSourceFile(ctx, root, nil, dll, 64<<20)
	if err != nil || syncDigest(assembly) != sessionArchitectSHA {
		return nil, errModManagerKeybinds
	}
	return data, nil
}

// Do not record generated bindings in the content-addressed package. An
// adjacent file from a verified installation is read separately as local
// configuration, while archive-supplied key bindings are excluded in review.
func stripModManagerKeybindAsset(pkg *nativePackage, files nativeFiles) string {
	_, name := modManagerArchitectKeybindPath([]nativePackage{*pkg})
	if name != "" && pkg.Files[name] != "" {
		delete(pkg.Files, name)
		delete(files, name)
		pkg.Key = nativeKey(pkg.Files)
		return name
	}
	return ""
}
