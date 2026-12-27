package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const guestArchiveDirectory = "guest-publisher-archives"

var errGuestPublisherManifest = errors.New("the reviewed archive cannot supply the host package")

type guestPackageRelease struct {
	id, name, version, nexusID, archiveSHA string
	archiveSize                            int64
	looseDLLSHA                            string
	localArchiveOnly                       bool
}

// Reviewed original downloads may be acquired through the Nexus API. The
// locally reviewed ZIPs are exact inputs approved for local import only.
// Neither kind permits a host-supplied location or new release checksum.
func approvedGuestPackageRelease(id string) (guestPackageRelease, bool) {
	switch id {
	case sessionFieldTerminal:
		return guestPackageRelease{
			id: id, name: "Field Terminal", version: "1.1.0", nexusID: "220", archiveSize: 13138803,
			archiveSHA: "a8b30c0f09ee960e7a92673035124800eb5d536097e50556c47538dd2bbd7f2a",
		}, true
	case sessionWarningSounds:
		return guestPackageRelease{
			id: id, name: "Warning Sounds", version: "1.0.5", nexusID: "72", archiveSize: 1103769,
			archiveSHA: "987fe3269ddbc2d02d567e8982ce3fb429776b6a01c26731471b1645125def24",
		}, true
	case "savekeeper":
		return guestPackageRelease{
			id: id, name: "SaveKeeper", version: "1.0.0", nexusID: "215", archiveSize: 58482, localArchiveOnly: true,
			archiveSHA: "238d936cd418235493dcf0c0e65487660a01021692419d4fb94b74ef33f316ae",
		}, true
	case "weatherimpact":
		return guestPackageRelease{
			id: id, name: "WeatherImpact", version: "1.0.1", nexusID: "216", archiveSize: 9578, localArchiveOnly: true,
			archiveSHA:  "bc5bad7b1e66dc4ae705248765f385a85e366c94e7f8443d24e337e14320d8e3",
			looseDLLSHA: "a815d9c3a911fa955747d9c7cf7558f48ddc9d58155c27b292155e44a0b10487",
		}, true
	case "functionalvendingmachine":
		return guestPackageRelease{
			id: id, name: "Functional Vending Machine", version: "2.0.1", nexusID: "192", archiveSize: 23424, localArchiveOnly: true,
			archiveSHA:  "66232bc96a90b52a7ab36ad3418ad2a749cf3b14d27f4f9a913ca2f31c2e08b5",
			looseDLLSHA: "6bc7318e73e5f442d4161484f46d6948595ecc7e1c7fc5226c1c96773631892c",
		}, true
	case "celestialcycle":
		return guestPackageRelease{
			id: id, name: "Celestial Cycle", version: "1.1.0", nexusID: "223", archiveSize: 29102, localArchiveOnly: true,
			archiveSHA:  "8727f29283637e06a83e411856612c2b02fbe9a9b55f81c463c63fdfec1a3f44",
			looseDLLSHA: "d609a2b0853852abea348877d700df349797de1e6368b74086b4206931d8c810",
		}, true
	case "architect":
		return guestPackageRelease{
			id: id, name: "ARCHITECT", version: "1.6.2", nexusID: "197", archiveSize: 982309, localArchiveOnly: true,
			archiveSHA:  "1f6198c8589229b8cacfb711d9b6f3f32fd2805f3d60435cd12066d51c437b8a",
			looseDLLSHA: sessionArchitectSHA,
		}, true
	case "autocrafterlimits":
		return guestPackageRelease{
			id: id, name: "AutoCrafterLimitsReworked", version: "1.1.1", nexusID: "334", archiveSize: 23344, localArchiveOnly: true,
			archiveSHA:  "b71b8049d504edfa8627cdb0cd3345b03bffa7addeb5a6ab7e705746277053c2",
			looseDLLSHA: "99e9acb67a1d9d5dba17dd9e39b2f17e8a9915dacf46597fd457488c915b26bc",
		}, true
	case "modconfmenu":
		return guestPackageRelease{
			id: id, name: "ModConfMenu", version: "9", nexusID: "300", archiveSize: 13752105, localArchiveOnly: true,
			archiveSHA: "3cae72e2a5c4f8eea6d781f9a53b6959e8282737a0632dc64d137a4c9342a110",
		}, true
	case "hudmetrics":
		return guestPackageRelease{
			id: id, name: "HUDMetrics", version: "2", nexusID: "329", archiveSize: 16578, localArchiveOnly: true,
			archiveSHA:  "ce1fadcb82c9a7aeeb52cfee16f6d6340181b211bda31a63955d04388b122df7",
			looseDLLSHA: "3ad96d4f9a35e6491c0757eb987e785c2dad2c87093154ef4a29386c01b0c5e7",
		}, true
	default:
		return guestPackageRelease{}, false
	}
}

type guestPackageRequirement struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Reason        string        `json:"reason"`
	Version       string        `json:"version,omitempty"`
	SourceURL     string        `json:"sourceUrl,omitempty"`
	NexusID       string        `json:"-"`
	ArchiveSHA256 string        `json:"archiveSHA256,omitempty"`
	ArchiveSize   int64         `json:"archiveSize,omitempty"`
	Files         []sessionFile `json:"-"`
}

type guestPackageRequirementsError struct {
	Requirements []guestPackageRequirement
}

func (e *guestPackageRequirementsError) Error() string {
	names := make([]string, 0, len(e.Requirements))
	for _, item := range e.Requirements {
		names = append(names, strings.TrimSpace(item.Name+" "+item.Version))
	}
	return "Install the same complete local packages before joining: " + strings.Join(names, ", ")
}

func (e *guestPackageRequirementsError) Unwrap() error {
	if slices.ContainsFunc(e.Requirements, func(item guestPackageRequirement) bool { return item.ID == "modconfmenu" }) {
		return errSessionMenuLocalInstall
	}
	return nil
}

func newGuestPackageRequirement(id, reason string, files map[string]sessionFile) guestPackageRequirement {
	name := localSessionPackageName(id)
	if name == "" {
		name = id
	}
	req := guestPackageRequirement{ID: id, Name: name, Reason: reason}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		req.Files = append(req.Files, files[name])
	}
	if release, ok := approvedGuestPackageRelease(id); ok {
		req.Name, req.Version = release.name, release.version
		if !release.localArchiveOnly {
			req.NexusID = release.nexusID
		}
		req.SourceURL = "https://www.nexusmods.com/planetcrafter/mods/" + release.nexusID + "?tab=files"
		req.ArchiveSHA256, req.ArchiveSize = release.archiveSHA, release.archiveSize
	}
	return req
}

// readGuestPackageArchive reads a complete ordinary file inside a trusted root.
// It is shared by the cache verifier and the bounded Downloads scan.
func readGuestPackageArchive(ctx context.Context, dir *os.Root, name string, size int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name || !strings.EqualFold(filepath.Ext(name), ".zip") ||
		size <= 0 || size > maxLocalZIPBytes {
		return nil, errors.New("invalid reviewed ZIP selection")
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() != size {
		return nil, errors.New("the ZIP must be an ordinary file of the expected size")
	}
	file, err := setupOpenDLL(dir, name, info)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if linked, err := bridgeHardLink(file, info); linked || err != nil {
		return nil, errors.New("the ZIP could not be verified as an independent file")
	}
	data, err := io.ReadAll(io.LimitReader(file, size+1))
	if err != nil || int64(len(data)) != size {
		return nil, errors.New("the ZIP changed during inspection")
	}
	return data, ctx.Err()
}

func verifyGuestPublisherArchive(ctx context.Context, release guestPackageRelease, wanted []sessionFile, data []byte) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if int64(len(data)) != release.archiveSize || syncDigest(data) != release.archiveSHA {
		return nil, errors.New("the ZIP does not match the reviewed archive")
	}
	reader, err := openLocalZIP(data)
	if err != nil {
		return nil, err
	}
	members, dlls, err := localArchiveMembers(reader)
	if err != nil {
		return nil, err
	}
	var wrapper string
	for _, member := range dlls {
		if modpackID(path.Base(member)) == release.id {
			if wrapper != "" {
				return nil, errors.New("the ZIP repeats the main plugin")
			}
			wrapper = path.Dir(member)
		}
	}
	if wrapper == "" {
		return nil, errors.New("the ZIP is missing its main plugin")
	}
	prefix := ""
	if wrapper != "." {
		prefix = wrapper + "/"
	}
	if release.id == "modconfmenu" {
		// The unmodified ZIP contains both plugins/ and patchers/ beneath
		// BepInEx. Their exact relative destinations are already reviewed.
		prefix = "BepInEx/"
	}
	if len(members) != len(wanted) || len(members) > sessionMaxFiles {
		return nil, errors.New("the ZIP file list differs from the host package")
	}
	expected := make(map[string]sessionFile, len(wanted))
	layout := make(map[string]localMemberPath, len(wanted))
	var hasMain bool
	for _, record := range wanted {
		member, ok := release.manifestMember(record)
		if !ok || !recordLocalMemberPath(layout, member, false) {
			return nil, errors.New("the host package lists unsupported or conflicting paths")
		}
		hasMain = hasMain || modpackID(path.Base(member)) == release.id
		expected[member] = record
	}
	if !hasMain {
		return nil, errors.New("the host package is missing its main plugin")
	}
	result := make(map[string][]byte, len(wanted))
	for name, member := range members {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, inside := strings.CutPrefix(name, prefix)
		record, offered := expected[rel]
		if !inside || !offered || record.Size <= 0 || uint64(record.Size) != member.UncompressedSize64 {
			return nil, errors.New("a ZIP path or size differs from the host package")
		}
		payload, err := readLocalArchiveFile(member)
		if err != nil || !record.matches(payload) {
			return nil, errors.New("a ZIP file differs from the host package or has an unsupported format")
		}
		result[record.SHA256] = payload
	}
	return result, ctx.Err()
}

func (release guestPackageRelease) manifestMember(file sessionFile) (string, bool) {
	if release.id == "modconfmenu" {
		return file.Path, sessionMenuLocalFile(file) || sessionMenuSidecarPath(file.Path)
	}
	if id, name, ok := sessionPackagePath(file.Path); ok && id == release.id {
		return name, true
	}
	name, loose := strings.CutPrefix(file.Path, sessionHostDir)
	if !loose || release.looseDLLSHA == "" {
		return "", false
	}
	if path.Base(name) == name && modpackID(name) == release.id && file.SHA256 == release.looseDLLSHA {
		return name, true
	}
	asset := sessionPluginAssetForPath(file.Path)
	return name, asset != nil && asset.pluginID == release.id && asset.matchesOwner(release.looseDLLSHA) &&
		file.SHA256 == asset.sha && file.Size == asset.size
}

// Some manager deployments offer a single DLL, or a DLL and reviewed assets,
// in HostSession. The ZIP must cover the entire matching release group.
func guestLooseArchiveOffers(manifest sessionManifest) map[string]map[string]sessionFile {
	groups := make(map[string]map[string]sessionFile)
	for _, file := range manifest.Files {
		if file.SHA256 == sessionMenuLocalSHA && sessionMenuLocalFile(file) {
			groups["modconfmenu"] = map[string]sessionFile{file.Path: file}
			continue
		}
		if !strings.HasPrefix(file.Path, sessionHostDir) {
			continue
		}
		id := modpackID(path.Base(file.Path))
		if release, ok := approvedGuestPackageRelease(id); ok && release.looseDLLSHA != "" && file.SHA256 == release.looseDLLSHA {
			groups[id] = map[string]sessionFile{file.Path: file}
		}
	}
	for _, file := range manifest.Files {
		if menu := groups["modconfmenu"]; menu != nil && (sessionMenuLocalFile(file) || sessionMenuSidecarPath(file.Path)) {
			menu[file.Path] = file
			continue
		}
		asset := sessionPluginAssetForPath(file.Path)
		if asset != nil && groups[asset.pluginID] != nil {
			groups[asset.pluginID][file.Path] = file
		}
	}
	return groups
}

func (a *App) cachedGuestLoosePackages(ctx context.Context, manifest sessionManifest, installed map[string][]byte) (map[string][]byte, []guestPackageRequirement, error) {
	groups := guestLooseArchiveOffers(manifest)
	var requirements []guestPackageRequirement
	have := make(map[string][]byte)
	for _, id := range slices.Sorted(maps.Keys(groups)) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		group := groups[id]
		required := false
		for _, file := range group {
			if !file.matches(installed[file.SHA256]) {
				required = true
				break
			}
		}
		if !required {
			continue
		}
		req := newGuestPackageRequirement(id, "incomplete", group)
		local, err := a.cachedGuestPackageFiles(ctx, req)
		if err == nil {
			maps.Copy(have, local)
			a.sessionAudit("guest archive cache hit", "info", "Verified a cached local ZIP for the host's complete mod package.")
			continue
		}
		if !errors.Is(err, os.ErrNotExist) && ctx.Err() == nil {
			a.sessionAudit("guest archive cache rejected", "warn", "The cached local ZIP could not be verified for this invitation.")
		}
		requirements = append(requirements, req)
		a.sessionAudit("local package blocked", "warn", "A required mod was missing or incomplete in the local installation.")
	}
	return have, requirements, ctx.Err()
}

func openGuestArchiveDirectory(appDir string, create bool) (*os.Root, error) {
	root, err := openLocalInstallRoot(appDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := localInstallDirectory(root, guestArchiveDirectory, create); err != nil {
		return nil, err
	}
	return root.OpenRoot(guestArchiveDirectory)
}

func (a *App) cachedGuestPackageFiles(ctx context.Context, req guestPackageRequirement) (map[string][]byte, error) {
	release, ok := approvedGuestPackageRelease(req.ID)
	if !ok {
		return nil, errors.New("no reviewed archive is available")
	}
	dir, err := openGuestArchiveDirectory(a.dir, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	data, err := readGuestPackageArchive(ctx, dir, release.archiveSHA+".zip", release.archiveSize)
	if err != nil {
		return nil, err
	}
	return verifyGuestPublisherArchive(ctx, release, req.Files, data)
}

func (a *App) cacheGuestPackageArchive(ctx context.Context, req guestPackageRequirement, data []byte) error {
	release, ok := approvedGuestPackageRelease(req.ID)
	if !ok {
		return errors.New("no reviewed archive is available")
	}
	if _, err := verifyGuestPublisherArchive(ctx, release, req.Files, data); err != nil {
		if ctx.Err() == nil {
			a.sessionAudit("guest archive rejected", "warn", "The selected ZIP did not pass verification for the pending session.")
			if int64(len(data)) == release.archiveSize && syncDigest(data) == release.archiveSHA {
				return fmt.Errorf("%w: %w", errGuestPublisherManifest, err)
			}
		}
		return err
	}
	dir, err := openGuestArchiveDirectory(a.dir, true)
	if err != nil {
		return errors.New("the private guest archive cache could not be opened")
	}
	defer dir.Close()
	if err := publishGuestArchive(ctx, dir, release.archiveSHA+".zip", data); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.sessionAudit("guest archive cache write failed", "warn", "A verified ZIP could not be saved.")
		return errors.New("the verified ZIP could not be saved in the private cache")
	}
	a.sessionAudit("guest archive verified", "info", fmt.Sprintf("Verified and cached the reviewed archive for %s.", release.name))
	return nil
}

func publishGuestArchive(ctx context.Context, dir *os.Root, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := createUnique(dir, ".guest-archive-", ".partial")
	if err != nil {
		return err
	}
	temp := filepath.Base(file.Name())
	defer dir.Remove(temp)
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close(), ctx.Err()); err != nil {
		return err
	}
	return dir.Rename(temp, name)
}
