package desktop

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

type preparationPackage struct {
	ID        string   `json:"id"`
	Version   string   `json:"version"`
	Latest    string   `json:"latest,omitempty"`
	Source    string   `json:"source,omitempty"`
	Status    string   `json:"status"`
	Digests   []string `json:"digests"`
	CacheName string   `json:"cache_name,omitempty"`
}

type preparationPackageCache struct {
	mu       sync.Mutex
	resolved map[string]preparationPackageResolution
}

type preparationPackageResolution struct {
	expires time.Time
	status  string
	latest  string
}

const preparationWorkers = 4

// Indexed by owner before examining the manifests of individual packages.
// Source hints never change the session manifest or authorize other files.
func preparationOwners(profile hostR2Profile) map[string]hostR2Package {
	owners := make(map[string]hostR2Package)
	for _, pkg := range profile.packages {
		if pkg.Enabled {
			owners[strings.ToLower(pkg.Name)] = pkg
		}
	}
	return owners
}

func preparationOwningDLL(file sessionFile) string {
	if file.Path == sessionMenuPatcher || strings.HasPrefix(file.Path, sessionMenuDir) {
		return "modconfmenu"
	}
	if asset := sessionPluginAssetForPath(file.Path); asset != nil {
		return asset.pluginID
	}
	return modpackID(path.Base(file.Path))
}

func (a *App) preparationInventory(ctx context.Context, root, manager string, manifest sessionManifest) ([]preparationPackage, error) {
	if err := validateSessionManifest(manifest); err != nil {
		return nil, err
	}
	deployed, err := scanModpackWithLinks(root, nil, allowVortexRead(manager))
	if err != nil {
		return nil, err
	}
	profile, _ := hostR2ReadProfile(ctx, root, manager)
	owners := preparationOwners(profile)
	pins := map[string]packItem{}
	if library, _, err := loadPackLibrary(a.dir); err == nil {
		if active := library.Activations[root].Active; active != nil {
			pins = packItemsByID(active.Items)
		}
	}
	groups := make(map[string]preparationPackage)
	localMenu := sessionMenuMainDigest(manifest.Files) == sessionMenuLocalSHA
	for _, file := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if preflightLocalOnly(file) {
			continue
		}
		id := preparationOwningDLL(file)
		pkg := preparationPackage{ID: id, Status: "unknown"}
		var source string
		switch {
		case id == "modconfmenu" && localMenu:
			pkg.Status = "local"
		case sessionConfigForPath(file.Path) != nil:
			pkg.ID = "gameplay-settings"
			pkg.Status = "local"
		case id == modpackID(bridgeDLL):
			pkg.Version = DesktopVersion
		case id != "":
			dll := deployed.files[id]
			if id == "modconfmenu" && sessionMenuPublishedV5(dll.digest) {
				pkg.Version, source = "5", "https://www.nexusmods.com/planetcrafter/mods/300"
			}
			if release, ok := findModpackRelease(id, dll.digest); ok {
				pkg.Version, source = release.version, release.releases
			}
			if rest, ok := strings.CutPrefix(dll.path, "plugins/"); ok {
				name, _, nested := strings.Cut(rest, "/")
				if owner, owned := owners[strings.ToLower(name)]; nested && owned && owner.Version != nil {
					pkg.ID = strings.ToLower(owner.Name)
					pkg.CacheName = owner.Name
					pkg.Version = fmt.Sprintf("%d.%d.%d", owner.Version.Major, owner.Version.Minor, owner.Version.Patch)
					source = owner.WebsiteURL
					if source == "" && owner.OnlineSource != nil && *owner.OnlineSource {
						namespace, name, _ := strings.Cut(owner.Name, "-")
						source = "https://thunderstore.io/c/the-planet-crafter/p/" + namespace + "/" + name + "/"
					}
					pkg.Status = "local"
				}
			}
			if pin := pins[id]; pin.SHA256 != "" && pin.SHA256 == dll.digest {
				if pin.SourceRef != "" {
					source = pin.SourceRef
				}
				if pkg.Version == "" {
					pkg.Version = pin.Version
				}
			}
		}
		if pkg.ID == "" {
			return nil, fmt.Errorf("the preparation manifest contains a file with no package owner")
		}
		if _, ref, err := canonicalPackSource(source); err == nil {
			pkg.Source = ref
		}
		if current, exists := groups[pkg.ID]; exists {
			if current.Source != pkg.Source {
				// Two pins disagree about this manager package. Keep its bytes
				// eligible only for an explicitly approved private transfer.
				pkg.Source = ""
				pkg.Status = "unknown"
			}
			pkg.Digests = current.Digests
		}
		pkg.Digests = append(pkg.Digests, file.SHA256)
		groups[pkg.ID] = pkg
	}
	out := make([]preparationPackage, 0, len(groups))
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		pkg := groups[key]
		slices.Sort(pkg.Digests)
		pkg.Digests = slices.Compact(pkg.Digests)
		out = append(out, pkg)
	}
	return out, nil
}

func (a *App) inspectPreparationPackages(ctx context.Context, root, manager string, manifest sessionManifest) ([]preparationPackage, error) {
	return a.inspectPreparationPackagesWith(ctx, root, manager, manifest, normalDependencies())
}

func (a *App) inspectPreparationPackagesWith(ctx context.Context, root, manager string, manifest sessionManifest, sources dependencySources) ([]preparationPackage, error) {
	packages, err := a.preparationInventory(ctx, root, manager, manifest)
	if err != nil {
		return nil, err
	}
	files := preparationFileIndex(manifest)
	audit := make(map[string]int)
	start := time.Now()
	runPreparationJobs(ctx, len(packages), func(i int) {
		task, stop := context.WithTimeout(ctx, 18*time.Second)
		defer stop()
		pkg := &packages[i]
		a.resolvePreparationPackage(task, pkg, preparationFiles(pkg.Digests, files, nil), sources)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, pkg := range packages {
		audit[pkg.Status]++
	}
	a.sessionAudit("package source checks complete", "info", fmt.Sprintf(
		"Checked %d packages in %d ms. %d published, %d modified, %d local, %d unknown, %d unavailable.",
		len(packages), time.Since(start).Milliseconds(), audit["published"], audit["modified"], audit["local"], audit["unknown"], audit["unavailable"],
	))
	return packages, nil
}

func (a *App) resolvePreparationPackage(ctx context.Context, pkg *preparationPackage, files []sessionFile, sources dependencySources) {
	if pkg.Source == "" && pkg.ID != modpackID(bridgeDLL) {
		return
	}
	key := pkg.ID + "\n" + pkg.Source + "\n" + pkg.Version + "\n" + strings.Join(pkg.Digests, ",")
	cache := &a.preparationPackages
	cache.mu.Lock()
	known, ok := cache.resolved[key]
	cache.mu.Unlock()
	if ok && time.Now().Before(known.expires) {
		pkg.Latest, pkg.Status = known.latest, known.status
		return
	}
	result := projectPreparationArchive(ctx, sources, *pkg, files, true)
	if ctx.Err() != nil {
		pkg.Status = "unavailable"
		return
	}
	pkg.Latest, pkg.Status = result.latest, result.status
	ttl := 15 * time.Minute
	if result.status == "unavailable" {
		ttl = time.Minute
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.resolved) >= sessionMaxFiles*2 {
		for key, record := range cache.resolved {
			if !time.Now().Before(record.expires) {
				delete(cache.resolved, key)
			}
		}
	}
	if len(cache.resolved) >= sessionMaxFiles*2 {
		return
	}
	if cache.resolved == nil {
		cache.resolved = make(map[string]preparationPackageResolution)
	}
	cache.resolved[key] = preparationPackageResolution{time.Now().Add(ttl), result.status, result.latest}
}

func runPreparationJobs(ctx context.Context, count int, resolve func(int)) {
	var workers sync.WaitGroup
	for worker := range min(count, preparationWorkers) {
		workers.Go(func() {
			for index := worker; index < count && ctx.Err() == nil; index += preparationWorkers {
				resolve(index)
			}
		})
	}
	workers.Wait()
}

func preparationFileIndex(manifest sessionManifest) map[string]sessionFile {
	files := make(map[string]sessionFile, len(manifest.Files))
	for _, file := range manifest.Files {
		files[file.SHA256] = file
	}
	return files
}

func preparationFiles(digests []string, files map[string]sessionFile, have map[string][]byte) []sessionFile {
	var wanted []sessionFile
	seen := make(map[string]bool)
	for _, digest := range digests {
		if file, ok := files[digest]; ok && !seen[digest] && !file.matches(have[digest]) {
			wanted = append(wanted, file)
			seen[digest] = true
		}
	}
	return wanted
}

func (a *App) acquirePreparationFiles(ctx context.Context, root, manager string, manifest sessionManifest, packages []preparationPackage, cached map[string][]byte) (map[string][]byte, error) {
	return a.acquirePreparationFilesWith(ctx, root, manager, manifest, packages, cached, normalDependencies())
}

func (a *App) acquirePreparationFilesWith(ctx context.Context, root, manager string, manifest sessionManifest, packages []preparationPackage, cached map[string][]byte, sources dependencySources) (map[string][]byte, error) {
	output, err := a.acquireLocalPreparationFiles(ctx, root, manager, manifest, packages, cached)
	if err != nil {
		return nil, err
	}
	have := make(map[string][]byte, len(cached)+len(output))
	maps.Copy(have, cached)
	maps.Copy(have, output)
	published, err := a.acquirePublishedPreparationFilesWith(ctx, manifest, packages, have, sources)
	if err != nil {
		return nil, err
	}
	maps.Copy(output, published)
	return output, nil
}

func (a *App) acquireLocalPreparationFiles(ctx context.Context, root, manager string, manifest sessionManifest, packages []preparationPackage, cached map[string][]byte) (map[string][]byte, error) {
	if err := validateSessionManifest(manifest); err != nil {
		return nil, err
	}
	files := preparationFileIndex(manifest)
	if err := validatePreparationPackages(packages, files, len(manifest.Files)); err != nil {
		return nil, err
	}
	have := make(map[string][]byte)
	for _, file := range files {
		if data := cached[file.SHA256]; file.matches(data) {
			have[file.SHA256] = data
		}
	}
	output := preparationInstalledFiles(ctx, root, manager, files, have)
	installed := len(output)
	maps.Copy(have, output)
	cacheFiles := preparationManagerFiles(ctx, root, manager, packages, files, have)
	maps.Copy(output, cacheFiles)
	a.sessionAudit("local package acquisition checked", "info", fmt.Sprintf(
		"Reused %d deployed files and %d manager-cache files.", installed, len(cacheFiles),
	))
	return output, ctx.Err()
}

func (a *App) acquirePublishedPreparationFiles(ctx context.Context, manifest sessionManifest, packages []preparationPackage, have map[string][]byte) (map[string][]byte, error) {
	return a.acquirePublishedPreparationFilesWith(ctx, manifest, packages, have, normalDependencies())
}

func (a *App) acquirePublishedPreparationFilesWith(ctx context.Context, manifest sessionManifest, packages []preparationPackage, have map[string][]byte, sources dependencySources) (map[string][]byte, error) {
	if err := validateSessionManifest(manifest); err != nil {
		return nil, err
	}
	files := preparationFileIndex(manifest)
	if err := validatePreparationPackages(packages, files, len(manifest.Files)); err != nil {
		return nil, err
	}

	start := time.Now()
	results := make([]map[string][]byte, len(packages))
	runPreparationJobs(ctx, len(packages), func(i int) {
		pkg := packages[i]
		if pkg.Status != "published" {
			return
		}
		wanted := preparationFiles(pkg.Digests, files, have)
		if len(wanted) != 0 {
			results[i] = projectPreparationArchive(ctx, sources, pkg, wanted, false).files
		}
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output := make(map[string][]byte)
	for _, published := range results {
		maps.Copy(output, published)
	}
	remaining := 0
	for _, file := range files {
		if !file.matches(have[file.SHA256]) && output[file.SHA256] == nil {
			remaining++
		}
	}
	a.sessionAudit("published package acquisition checked", "info", fmt.Sprintf(
		"Acquired %d exact files from publishers or bundled packages in %d ms. %d files remain for the session transfer or manager review.",
		len(output), time.Since(start).Milliseconds(), remaining,
	))
	return output, nil
}

func validatePreparationPackages(packages []preparationPackage, files map[string]sessionFile, maxMembers int) error {
	if len(packages) > maxMembers {
		return errors.New("the preparation package list exceeds the approved file count")
	}
	ids := make(map[string]bool)
	members := 0
	for _, pkg := range packages {
		switch pkg.Status {
		case "published", "modified", "unavailable", "local", "unknown":
		default:
			return errors.New("a preparation package has an invalid source status")
		}
		if pkg.ID == "" || modpackID(pkg.ID+".dll") != pkg.ID || ids[pkg.ID] ||
			pkg.Version != "" && !modpackVersionPattern.MatchString(pkg.Version) ||
			pkg.Latest != "" && !modpackVersionPattern.MatchString(pkg.Latest) ||
			pkg.CacheName != "" && !hostR2PackageName.MatchString(pkg.CacheName) {
			return errors.New("the approved package contains an invalid or repeated identity")
		}
		if pkg.Source != "" {
			if _, ref, err := canonicalPackSource(pkg.Source); err != nil || ref != pkg.Source {
				return errors.New("the approved package contains an invalid publisher reference")
			}
		}
		ids[pkg.ID] = true
		members += len(pkg.Digests)
		if len(pkg.Digests) == 0 || members > maxMembers {
			return errors.New("the approved package membership exceeds the session file count")
		}
		seen := make(map[string]bool)
		for _, digest := range pkg.Digests {
			if _, ok := files[digest]; !ok || seen[digest] {
				return errors.New("the approved package contains an unknown or duplicate file")
			}
			seen[digest] = true
		}
	}
	return nil
}

func (a *App) watchPreparationPackages(ctx context.Context) {
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			a.warmPreparationPackages(ctx)
			timer.Reset(2 * time.Minute)
		}
	}
}

func (a *App) warmPreparationPackages(ctx context.Context) {
	a.mu.Lock()
	root := a.config.Root
	manager := selectedManager(a.config, root)
	a.mu.Unlock()
	if root == "" {
		return
	}
	library, _, err := loadPackLibrary(a.dir)
	if err != nil || library.Activations[root].Active == nil {
		return
	}
	ctx, stop := context.WithTimeout(ctx, 75*time.Second)
	defer stop()
	manifest, _, err := snapshotSessionManifestWithPackages(ctx, root, manager, library.Activations[root].Active.Items, false, a.dir)
	if err == nil && hasSessionPackages(manifest.Files) {
		a.sessionAudit("package background checks local", "info", "Verified local package files. Guests need matching installations for this profile.")
		return
	}
	if err == nil {
		_, err = a.inspectPreparationPackages(ctx, root, manager, manifest)
	}
	if err != nil && ctx.Err() != context.Canceled {
		a.sessionAudit("package background checks deferred", "warn", "The selected profile could not be completely verified in the background.")
	}
}
