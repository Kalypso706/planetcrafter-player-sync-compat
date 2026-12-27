package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const localReportingConfig = "config/local.planetcrafter.playersync.cfg"
const localBepInExConfig = "config/BepInEx.cfg"

type localReporting struct {
	EnableErrorPopup    bool
	AutoReportErrors    bool
	ShareModDiagnostics bool
}

func (p localReporting) ModDiagnosticsAllowed() bool {
	return p.AutoReportErrors && p.ShareModDiagnostics
}

type localDiagnosticField struct {
	section, key string
}

var localReportingFields = []localDiagnosticField{
	{"Reporting", "EnableErrorPopup"},
	{"Reporting", "AutoReportErrors"},
	{"Reporting", "ShareModDiagnostics"},
}

var localResearchFields = []localDiagnosticField{{"Research", "Enabled"}}

var localBepInExFields = []localDiagnosticField{
	{"Harmony.Logger", "LogChannels"},
	{"Logging", "UnityLogListening"},
	{"Logging.Console", "LogLevels"},
	{"Logging.Disk", "Enabled"},
	{"Logging.Disk", "WriteUnityLog"},
	{"Logging.Disk", "LogLevels"},
}

type localModDiagnostic struct {
	config, plugin string
	field          localDiagnosticField
	builds         []string
}

var reviewedModDiagnostics = []localModDiagnostic{
	{"config/aedenthorn.AutoMine.cfg", "automine", localDiagnosticField{"General", "IsDebug"}, nil},
	{"config/aedenthorn.BuildRestrictionTweaks.cfg", "buildrestrictiontweaks", localDiagnosticField{"General", "IsDebug"}, []string{"4c3c198409d05d4ec139dde023b7653346f64790d62ed5eca6b27826e5733906"}},
	{"config/aedenthorn.CraftFromContainers.cfg", "craftfromcontainers", localDiagnosticField{"General", "IsDebug"}, []string{"9ef8109f5f8062350e63b837c4fd7c410524ade9cd2428caa3613ea1f2cb8629"}},
	{"config/aedenthorn.QuickStore.cfg", "quickstore", localDiagnosticField{"General", "IsDebug"}, []string{"933cb922922ff5f82dc380608b86b47a52e2391aec06f1f03f4906a5f2d1cc47"}},
	{"config/aedenthorn.ResourceScan.cfg", "resourcescan", localDiagnosticField{"General", "IsDebug"}, []string{"820f85d2401fab7bf037572b8f5b7ea2bffe6db8f2b4bb84e85cecf10a06a6ab"}},
	{"config/aedenthorn.SpawnObject.cfg", "spawnobject", localDiagnosticField{"General", "IsDebug"}, []string{sessionSpawnObjectSHA}},
	{"config/aedenthorn.StorageCustomization.cfg", "storagecustomization", localDiagnosticField{"General", "IsDebug"}, nil},
	{"config/magicdasao.planetcrafter.buildupgrade.cfg", "buildingupgrade", localDiagnosticField{"General", "IsDebug"}, []string{sessionBuildingUpgradeSHA}},
	{"config/magicdasao.quickstashnearby.cfg", "quickstashnearby", localDiagnosticField{"General", "IsDebug"}, []string{"6f215bc4bc7388b739720b544b59cb18a448dc0d9b1055052f9a8d6d90e33fe4"}},
	{"config/com.frozenshtoldts.inventorystacking.cfg", "planetcrafterinventorystacking", localDiagnosticField{"General", "DebugLogging"}, nil},
	{"config/davemuziek.planetcrafter.architect.cfg", "architect", localDiagnosticField{"General", "Diagnostics"}, []string{sessionArchitectSHA}},
	{"config/modconfmenu.cfg", "modconfmenu", localDiagnosticField{"Debug", "DumpTheme"}, []string{sessionMenuV5SHA, sessionMenuNexusV5SHA, sessionMenuLocalSHA}},
}

func (d localModDiagnostic) acceptsBuild(digest string) bool {
	if schema := sessionConfigForPath(d.config); schema != nil {
		return schema.acceptsBuild(digest)
	}
	return slices.Contains(d.builds, digest)
}

// Only exact, typed fields are read. Unknown keys do not become part of the
// staged preferences. Duplicate or case-ambiguous recognized entries fail
// closed even if both copies contain the same value.
func localDiagnosticValues(data []byte, fields []localDiagnosticField) (map[localDiagnosticField]string, error) {
	invalid := errors.New("local diagnostics settings contain duplicate or invalid values")
	if len(data) > sessionConfigLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, invalid
	}
	values := make(map[localDiagnosticField]string, len(fields))
	section := ""
	for _, raw := range strings.Split(string(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})), "\n") {
		if strings.ContainsRune(strings.TrimSuffix(raw, "\r"), '\r') {
			return nil, invalid
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		key, value, assigned := strings.Cut(line, "=")
		if !assigned {
			continue
		}
		key = strings.TrimSpace(key)
		for _, field := range fields {
			if !strings.EqualFold(section, field.section) || !strings.EqualFold(key, field.key) {
				continue
			}
			if section != field.section || key != field.key || values[field] != "" {
				return nil, invalid
			}
			value = strings.TrimSpace(value)
			switch field.key {
			case "LogLevels":
				value = localDiagnosticFlags(value, "All None Fatal Error Warning Message Info Debug")
			case "LogChannels":
				value = localDiagnosticFlags(value, "None Info Warn Error Debug")
			default:
				value = strings.ToLower(value)
				if value != "true" && value != "false" {
					return nil, invalid
				}
			}
			if value == "" {
				return nil, invalid
			}
			values[field] = value
		}
	}
	return values, nil
}

func localDiagnosticFlags(value, allowed string) string {
	flags := strings.Split(value, ",")
	choices := strings.Fields(allowed)
	seen := make(map[string]bool, len(choices))
	for i, flag := range flags {
		flag = strings.TrimSpace(flag)
		if seen[flag] || !slices.Contains(choices, flag) ||
			(len(flags) > 1 && (flag == "All" || flag == "None")) {
			return ""
		}
		flags[i] = flag
		seen[flag] = true
	}
	return strings.Join(flags, ", ")
}

func readLocalDiagnosticConfig(ctx context.Context, root *os.Root, name string) ([]byte, error) {
	// The Vortex directory helper groups missing entries with unsafe links.
	// Defaults apply only to an absent local configuration directory.
	info, err := root.Lstat("config")
	if err != nil {
		return nil, err
	}
	if bridgeReparse(info) || !info.IsDir() {
		return nil, errors.New("the local diagnostics directory is redirected")
	}
	folder, err := openVortexDirectories(root, "config")
	if err != nil {
		return nil, err
	}
	if folder == nil {
		return nil, errors.New("the local diagnostics directory is redirected")
	}
	defer folder.Close()
	data, err := sessionSourceFile(ctx, folder, nil, path.Base(name), sessionConfigLimit)
	if err != nil {
		return nil, err
	}
	current, err := root.Lstat("config")
	opened, openErr := folder.Stat(".")
	if err != nil || openErr != nil || bridgeReparse(current) || !os.SameFile(current, opened) {
		return nil, errors.New("the local diagnostics directory changed during inspection")
	}
	return data, nil
}

func openLocalDiagnosticsProfile(ctx context.Context, rootPath string) (*os.Root, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("the local diagnostics profile is redirected")
	}
	return root, nil
}

func readLocalReporting(ctx context.Context, rootPath string) (localReporting, error) {
	root, err := openLocalDiagnosticsProfile(ctx, rootPath)
	if err != nil {
		return localReporting{}, err
	}
	defer root.Close()
	policy, _, err := localReportingAt(ctx, root)
	return policy, err
}

func localReportingAt(ctx context.Context, root *os.Root) (localReporting, bool, error) {
	data, err := readLocalDiagnosticConfig(ctx, root, localReportingConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return localReporting{EnableErrorPopup: true}, false, ctx.Err()
	}
	if err != nil {
		return localReporting{}, false, err
	}
	return parseLocalReporting(data)
}

func parseLocalReporting(data []byte) (localReporting, bool, error) {
	values, err := localDiagnosticValues(data, localReportingFields)
	if err != nil {
		return localReporting{}, false, err
	}
	return localReporting{
		EnableErrorPopup:    values[localReportingFields[0]] != "false",
		AutoReportErrors:    values[localReportingFields[1]] == "true",
		ShareModDiagnostics: values[localReportingFields[2]] == "true",
	}, len(values) > 0, nil
}

func (p localReporting) render() []byte {
	return []byte("[Reporting]\nEnableErrorPopup = " + strconv.FormatBool(p.EnableErrorPopup) +
		"\nAutoReportErrors = " + strconv.FormatBool(p.AutoReportErrors) +
		"\nShareModDiagnostics = " + strconv.FormatBool(p.ShareModDiagnostics) + "\n")
}

// Each staged overlay has a private digest. Shared files, download caches,
// recovery receipts and signed manifests retain exactly their original bytes.
func (a *App) overlaySessionDiagnostics(ctx context.Context, rootPath, manager string, stage *sessionStage, files map[string][]byte) map[string][]byte {
	root, err := openLocalDiagnosticsProfile(ctx, rootPath)
	if err != nil {
		a.sessionAudit("reporting preferences unavailable", "warn", "Could not verify this profile’s local reporting preferences.")
		return nil
	}
	defer root.Close()
	data, err := readLocalDiagnosticConfig(ctx, root, localReportingConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		a.sessionAudit("reporting preferences unavailable", "warn", "Could not verify this profile’s local reporting preferences.")
		return nil
	}
	var settings []byte
	p, explicit, err := parseLocalReporting(data)
	if err != nil {
		a.sessionAudit("reporting preferences unavailable", "warn", "Could not verify this profile’s local reporting preferences.")
	} else if explicit {
		settings = p.render()
		a.sessionAudit("reporting preferences staged", "info", "Kept local reporting preferences in the temporary profile.")
	}
	research, err := localDiagnosticValues(data, localResearchFields)
	if err != nil {
		a.sessionAudit("research preference unavailable", "warn", "Could not verify this profile’s local research recording setting.")
	} else if len(research) > 0 {
		settings = appendLocalDiagnosticSettings(settings, localResearchFields, research)
		a.sessionAudit("research preference staged", "info", "Kept the local research recording setting in the temporary profile.")
	}
	if len(settings) == 0 {
		return nil
	}
	privateFiles := map[string][]byte{localReportingConfig: settings}
	if !p.ModDiagnosticsAllowed() {
		return privateFiles
	}
	copied, skipped := stageLocalDebugSettings(ctx, root, manager, stage, files, privateFiles)
	if copied > 0 {
		a.sessionAudit("debug settings staged", "info", fmt.Sprintf("Kept %d reviewed local debug settings in the temporary profile.", copied))
	}
	if skipped > 0 {
		a.sessionAudit("debug settings skipped", "warn", fmt.Sprintf("Could not verify %d local debug settings. Those settings use their defaults.", skipped))
	}
	return privateFiles
}

func stageLocalDebugSettings(ctx context.Context, root *os.Root, manager string, stage *sessionStage, files, privateFiles map[string][]byte) (copied, skipped int) {
	if data, err := readLocalDiagnosticConfig(ctx, root, localBepInExConfig); err == nil {
		values := make(map[localDiagnosticField]string, len(localBepInExFields))
		for _, field := range localBepInExFields {
			selected, err := localDiagnosticValues(data, []localDiagnosticField{field})
			if err != nil {
				skipped++
			} else if value := selected[field]; value != "" {
				values[field] = value
			}
		}
		if len(values) > 0 {
			privateFiles[localBepInExConfig] = appendLocalDiagnosticSettings(nil, localBepInExFields, values)
			copied += len(values)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		skipped++
	}
	builds := make(map[string]string, len(stage.files))
	for _, file := range stage.files {
		if runtimePluginPath(file.Path) {
			builds[modpackID(path.Base(file.Path))] = file.SHA256
		}
	}
	required := make(map[string]bool)
	for _, entry := range reviewedModDiagnostics {
		if digest := builds[entry.plugin]; digest != "" {
			if entry.acceptsBuild(digest) {
				required[entry.plugin] = true
			} else {
				skipped++
			}
		}
	}
	if len(required) == 0 || ctx.Err() != nil {
		return copied, skipped
	}
	local, err := scanModpackWithLinks(root.Name(), required, allowVortexRead(manager))
	if err != nil || local.incomplete {
		return copied, skipped + len(required)
	}
	for _, entry := range reviewedModDiagnostics {
		if !required[entry.plugin] || ctx.Err() != nil {
			continue
		}
		deployed := local.files[entry.plugin]
		if deployed.copies == 0 {
			continue
		}
		if !deployed.verifiedRead() || deployed.digest != builds[entry.plugin] {
			skipped++
			continue
		}
		data, err := readLocalDiagnosticConfig(ctx, root, entry.config)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		fields := []localDiagnosticField{entry.field}
		values, parseErr := localDiagnosticValues(data, fields)
		if err != nil || parseErr != nil {
			skipped++
			continue
		}
		if len(values) == 0 {
			continue
		}
		base := files[entry.config]
		updated := appendLocalDiagnosticSettings(base, fields, values)
		if len(updated) > sessionConfigLimit {
			skipped++
			continue
		}
		if base == nil {
			privateFiles[entry.config] = updated
		} else {
			if stage.personalConfigDigests == nil {
				stage.personalConfigDigests = make(map[string]string)
			}
			files[entry.config] = updated
			stage.personalConfigDigests[entry.config] = syncDigest(updated)
		}
		copied++
	}
	return copied, skipped
}

// These local fields are absent from the host schema and control overlay.
// BepInEx accepts another block for an existing section without replacing
// earlier settings.
func appendLocalDiagnosticSettings(base []byte, fields []localDiagnosticField, values map[localDiagnosticField]string) []byte {
	var output bytes.Buffer
	output.Write(base)
	section := ""
	for _, field := range fields {
		if value := values[field]; value != "" {
			if field.section != section {
				section = field.section
				fmt.Fprintf(&output, "\n[%s]\n", section)
			}
			fmt.Fprintf(&output, "%s = %s\n", field.key, value)
		}
	}
	return output.Bytes()
}

// Called immediately before dispatch on the serialized launch worker. The
// original profile can revoke a seeded grant between staging and launch.
// Disconnecting that permission does not invalidate the gameplay manifest.
func (a *App) recheckSessionReportingBeforeLaunch(ctx context.Context, stage sessionStage, source string) error {
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return err
	}
	runs, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return err
	}
	defer runs.Close()
	dir, err := openVortexDirectories(runs, path.Join(run, "BepInEx"))
	if err != nil || dir == nil {
		return errors.New("the temporary reporting profile could not be verified")
	}
	defer dir.Close()
	data, err := readLocalDiagnosticConfig(ctx, dir, localReportingConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	values, err := localDiagnosticValues(data, localReportingFields)
	if err != nil {
		return err
	}
	research, err := localDiagnosticValues(data, localResearchFields)
	if err != nil {
		return err
	}
	reports := values[localReportingFields[1]] == "true" || values[localReportingFields[2]] == "true"
	recording := research[localResearchFields[0]] == "true"
	if !reports && !recording {
		return ctx.Err()
	}
	var currentData []byte
	sourceRoot, sourceErr := openLocalDiagnosticsProfile(ctx, source)
	if sourceErr == nil {
		currentData, sourceErr = readLocalDiagnosticConfig(ctx, sourceRoot, localReportingConfig)
		sourceRoot.Close()
		if errors.Is(sourceErr, fs.ErrNotExist) {
			sourceErr = nil
		}
	}
	disabled := make(map[localDiagnosticField]bool, 3)
	if reports {
		current, _, err := parseLocalReporting(currentData)
		if sourceErr != nil || err != nil {
			current = localReporting{}
			a.sessionAudit("reporting preferences unavailable", "warn", "Could not recheck the original profile’s reporting preferences. The temporary session will use local reporting.")
		}
		if values[localReportingFields[1]] == "true" && !current.AutoReportErrors {
			disabled[localReportingFields[1]] = true
		}
		if values[localReportingFields[2]] == "true" && !current.ModDiagnosticsAllowed() {
			disabled[localReportingFields[2]] = true
		}
	}
	if recording {
		current, err := localDiagnosticValues(currentData, localResearchFields)
		if sourceErr != nil || err != nil {
			a.sessionAudit("research preference unavailable", "warn", "Could not recheck the original profile’s research recording setting.")
		}
		if sourceErr != nil || err != nil || current[localResearchFields[0]] != "true" {
			disabled[localResearchFields[0]] = true
		}
	}
	if len(disabled) == 0 || ctx.Err() != nil {
		return ctx.Err()
	}
	config, err := openVortexDirectories(dir, "config")
	if err != nil || config == nil {
		return errors.New("the local reporting file could not be rechecked")
	}
	defer config.Close()
	name := path.Base(localReportingConfig)
	latest, err := sessionSourceFile(ctx, config, nil, name, sessionConfigLimit)
	if err != nil || !bytes.Equal(data, latest) {
		return errors.New("the local reporting file changed during verification")
	}
	updated := disableLocalDiagnosticFields(data, disabled)
	if err := putSessionBlob(config, name, updated); err != nil {
		return err
	}
	readback, err := readLocalDiagnosticConfig(ctx, dir, localReportingConfig)
	if err != nil || !bytes.Equal(readback, updated) {
		return errors.New("the reporting opt-out could not be verified")
	}
	if disabled[localReportingFields[1]] || disabled[localReportingFields[2]] {
		a.sessionAudit("reporting opt-out applied", "info", "Respected the original profile’s reporting opt-out before opening the temporary session.")
	}
	if disabled[localResearchFields[0]] {
		a.sessionAudit("research opt-out applied", "info", "Respected the original profile’s research recording opt-out before opening the temporary session.")
	}
	return nil
}

func disableLocalDiagnosticFields(data []byte, disabled map[localDiagnosticField]bool) []byte {
	lines := strings.Split(string(data), "\n")
	section := ""
	for i, raw := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		key, _, valid := strings.Cut(line, "=")
		if valid && disabled[localDiagnosticField{section, strings.TrimSpace(key)}] {
			lines[i] = key + " = false"
			if strings.HasSuffix(raw, "\r") {
				lines[i] += "\r"
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
