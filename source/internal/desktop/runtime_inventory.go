package desktop

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"planetcrafter-player-sync/internal/assembly"
)

// Runtime inventory is a subset of the verified installation. Companion
// classification cannot change the reviewed profile or signed file manifest.
type runtimeInventory struct {
	expected     map[string]bool
	companions   int
	unclassified int
}

type runtimeInventoryRead func(context.Context, sessionFile, int64) ([]byte, error)

func runtimePluginPath(name string) bool {
	return strings.HasPrefix(name, "plugins/") && strings.EqualFold(path.Ext(name), ".dll")
}

// The caller supplies approved file records and a local, scoped reader.
// Every candidate is hashed again before metadata can remove it from the
// runtime set. Unsupported assemblies still require exact runtime proof.
func runtimeInventoryProof(ctx context.Context, files []sessionFile, read runtimeInventoryRead) (runtimeInventory, error) {
	proof := runtimeInventory{expected: make(map[string]bool)}
	var total int64
	var count int
	for _, file := range files {
		if !runtimePluginPath(file.Path) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return runtimeInventory{}, err
		}
		count++
		limit := min(addonDLLLimit, sessionMaxBytes-total)
		if count > sessionMaxFiles || limit <= 0 || file.Size < 0 || file.Size > limit ||
			!modpackSHA256Pattern.MatchString(file.SHA256) {
			return runtimeInventory{}, errors.New("the deployed runtime inventory exceeds the verification limits or contains an invalid DLL record")
		}
		raw, err := read(ctx, file, limit)
		if err != nil {
			return runtimeInventory{}, err
		}
		actual := int64(len(raw))
		if actual == 0 || actual > limit || (file.Size != 0 && actual != file.Size) || syncDigest(raw) != file.SHA256 {
			return runtimeInventory{}, fmt.Errorf("the reviewed DLL changed before runtime verification: %s", path.Base(file.Path))
		}
		total += actual
		id := modpackID(path.Base(file.Path))
		if id != modpackID(bridgeDLL) && id != "modconfmenu" {
			plugin, err := assembly.Inspect(raw)
			switch {
			case err != nil:
				proof.unclassified++
			case !plugin:
				proof.companions++
				continue
			}
		}
		proof.expected[file.SHA256] = true
	}
	if err := ctx.Err(); err != nil {
		return runtimeInventory{}, err
	}
	if len(proof.expected) == 0 {
		return runtimeInventory{}, errors.New("the reviewed inventory contains no required runtime plugins")
	}
	return proof, nil
}

func proveDeployedRuntime(ctx context.Context, rootPath, manager string, locs map[string]modpackLocal, approved []sessionFile) (runtimeInventory, error) {
	root, err := openLocalInstallRoot(rootPath)
	if err != nil {
		return runtimeInventory{}, errors.New("could not open the reviewed installation for runtime verification")
	}
	defer root.Close()
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	return runtimeInventoryProof(ctx, approved, func(ctx context.Context, file sessionFile, limit int64) ([]byte, error) {
		id := modpackID(path.Base(file.Path))
		loc := locs[id]
		if !loc.verifiedRead() || loc.digest != file.SHA256 {
			return nil, fmt.Errorf("the reviewed runtime candidate could not be verified: %s", id)
		}
		return sessionSourceFile(ctx, root, links, loc.path, limit)
	})
}

func (a *App) proveStagedRuntime(ctx context.Context, stage sessionStage) (runtimeInventory, error) {
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return runtimeInventory{}, err
	}
	base, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return runtimeInventory{}, err
	}
	defer base.Close()
	loc := run + "/BepInEx"
	if err := verifySessionFolders(base, loc); err != nil {
		return runtimeInventory{}, err
	}
	root, err := base.OpenRoot(loc)
	if err != nil {
		return runtimeInventory{}, err
	}
	defer root.Close()
	return runtimeInventoryProof(ctx, stage.files, func(ctx context.Context, file sessionFile, limit int64) ([]byte, error) {
		return sessionSourceFile(ctx, root, nil, file.Path, limit)
	})
}

func (a *App) auditRuntimeInventory(scope string, proof runtimeInventory) {
	a.mu.Lock()
	a.counters["Runtime inventories verified"]++
	a.counters["Runtime companion assemblies verified"] += uint64(proof.companions)
	a.counters["Runtime assemblies unclassified"] += uint64(proof.unclassified)
	a.mu.Unlock()
	level := "info"
	if proof.unclassified != 0 {
		level = "warn"
	}
	a.sessionAudit("Steam runtime inventory planned", level, fmt.Sprintf(
		"%s requires %d exact loaded plugin hashes. Verified %d companion assemblies as files. %d unclassified assemblies still require loaded proof.",
		scope, len(proof.expected), proof.companions, proof.unclassified))
}
