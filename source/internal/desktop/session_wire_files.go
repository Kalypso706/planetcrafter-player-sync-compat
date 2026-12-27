package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"
)

func validSessionRequests(manifest sessionManifest, missing []string) bool {
	if len(missing) > len(manifest.Files) {
		return false
	}
	available := make(map[string]bool, len(manifest.Files))
	for _, f := range manifest.Files {
		if _, _, local := sessionPackagePath(f.Path); !local && !sessionMenuLocalDigest(f.SHA256) {
			available[f.SHA256] = true
		}
	}
	for _, digest := range missing {
		if !available[digest] {
			return false
		}
		delete(available, digest)
	}
	return true
}

func sessionWireFiles(manifest sessionManifest) map[string]sessionFile {
	files := make(map[string]sessionFile, len(manifest.Files))
	for _, file := range manifest.Files {
		old, prior := files[file.SHA256]
		// If any path sharing this digest is executable, verify the DLL
		// structure even when a data file has the same bytes.
		if !prior || (!strings.HasSuffix(strings.ToLower(old.Path), ".dll") && strings.HasSuffix(strings.ToLower(file.Path), ".dll")) {
			files[file.SHA256] = file
		}
	}
	return files
}

func sendSessionFiles(ctx context.Context, wire *directWire, manifest sessionManifest, files map[string][]byte) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := wire.wait(ctx); err != nil {
		return errSessionLink
	}
	req, err := wire.receive(ctx)
	if err != nil {
		return errSessionLink
	}
	var missing []string
	if !decodeSessionJSON(req, 24<<10, &missing) || missing == nil || !validSessionRequests(manifest, missing) {
		return errSessionData
	}
	specs := sessionWireFiles(manifest)
	for _, digest := range missing {
		data := files[digest]
		if !specs[digest].matches(data) {
			return errSessionData
		}
		for len(data) > 0 {
			size := min(len(data), 16000)
			if err := wire.send(ctx, append([]byte{0}, data[:size]...)); err != nil {
				return errSessionLink
			}
			data = data[size:]
		}
		if err := wire.send(ctx, []byte{1}); err != nil {
			return errSessionLink
		}
	}
	if err := wire.send(ctx, []byte{2}); err != nil {
		return errSessionLink
	}
	return nil
}

func fetchSessionFiles(ctx context.Context, wire *directWire, manifest sessionManifest, missing []string) (map[string][]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := wire.wait(ctx); err != nil {
		return nil, errSessionLink
	}
	request, err := json.Marshal(append([]string{}, missing...))
	if err != nil || wire.send(ctx, request) != nil {
		return nil, errSessionLink
	}
	specs := sessionWireFiles(manifest)
	files := make(map[string][]byte, len(missing))
	var total int64
	for _, digest := range missing {
		spec := specs[digest]
		var file []byte
		for {
			frame, err := wire.receive(ctx)
			if err != nil {
				return nil, errSessionLink
			}
			if bytes.Equal(frame, []byte{1}) {
				break
			}
			if len(frame) < 2 || frame[0] != 0 {
				return nil, errSessionData
			}
			size := int64(len(frame) - 1)
			total += size
			if total > sessionMaxBytes || int64(len(file))+size > spec.Size {
				return nil, errSessionData
			}
			file = append(file, frame[1:]...)
		}
		if !spec.matches(file) {
			return nil, errSessionData
		}
		files[digest] = file
	}
	frame, err := wire.receive(ctx)
	if err != nil {
		return nil, errSessionLink
	}
	if !bytes.Equal(frame, []byte{2}) {
		return nil, errSessionData
	}
	return files, nil
}
