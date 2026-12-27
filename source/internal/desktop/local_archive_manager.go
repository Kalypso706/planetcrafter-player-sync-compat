package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"maps"
	"path"
	"slices"
	"strings"
)

func (a *localArchive) managerZIP(manager, sourceURL, version string) ([]byte, error) {
	var files map[string][]byte
	var err error
	switch manager {
	case "r2modman", "thunderstore":
		files, err = a.thunderstoreFiles(sourceURL, version)
		if err != nil {
			return nil, err
		}
	case "vortex":
		// Planet Crafter's Vortex extension deploys a DLL-only mod into
		// BepInEx/plugins. Keep assets beside their plugin using the same layout.
		files = a.Files
	case "modconfmenu":
		if len(a.Files) != 1 {
			return nil, errors.New("ModConfMenu direct import accepts one DLL. Use the publisher’s installation instructions for this archive and its assets")
		}
		for name := range a.Files {
			// Direct import looks for the DLL at the ZIP root.
			files = map[string][]byte{path.Base(name): a.Files[name]}
		}
	default:
		return nil, errors.New("select a supported mod manager for ZIP export")
	}
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		member, err := writer.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := member.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func (a *localArchive) thunderstoreFiles(sourceURL, version string) (map[string][]byte, error) {
	if version == "" {
		version = a.Version
	}
	if !localVersionPattern.MatchString(version) {
		return nil, errors.New("enter the publisher’s three-part version for the manager ZIP")
	}
	if a.Version != "" && a.Version != version {
		return nil, errors.New("the entered version differs from the source ZIP manifest")
	}
	_, sourceURL, err := canonicalPackSource(sourceURL)
	if err != nil {
		return nil, err
	}
	name := localManagerPackageName(a.ID)
	manifest, err := json.Marshal(localArchiveManifest{
		Name: name, Version: version, Website: sourceURL,
		Description:  "Locally imported Planet Crafter mod",
		Dependencies: append([]string{}, a.dependencies...),
	})
	if err != nil {
		return nil, err
	}
	icon, err := localManagerIcon()
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{
		"manifest.json": manifest,
		"icon.png":      icon,
		"README.md":     []byte("# " + name + "\n\nLocally prepared ZIP for mod manager import.\n\nSource: " + sourceURL + "\n"),
	}
	prefix := "BepInEx/plugins/" + name + "/"
	for rel, data := range a.Files {
		files[prefix+rel] = data
	}
	return files, nil
}

func localManagerPackageName(id string) string {
	name := strings.Map(func(char rune) rune {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
			return char
		default:
			return '_'
		}
	}, id)
	if len(name) > 64 {
		return name[:64]
	}
	return name
}

func localManagerIcon() ([]byte, error) {
	icon := image.NewRGBA(image.Rect(0, 0, 256, 256))
	bg := image.NewUniform(color.RGBA{25, 38, 46, 255})
	fg := image.NewUniform(color.RGBA{102, 238, 178, 255})
	draw.Draw(icon, icon.Bounds(), bg, image.Point{}, draw.Src)
	draw.Draw(icon, image.Rect(52, 52, 118, 118), fg, image.Point{}, draw.Src)
	draw.Draw(icon, image.Rect(138, 52, 204, 118), fg, image.Point{}, draw.Src)
	draw.Draw(icon, image.Rect(52, 138, 118, 204), fg, image.Point{}, draw.Src)
	draw.Draw(icon, image.Rect(138, 138, 204, 204), fg, image.Point{}, draw.Src)
	var output bytes.Buffer
	err := png.Encode(&output, icon)
	return output.Bytes(), err
}
