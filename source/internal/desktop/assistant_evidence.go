package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/assembly"
	"planetcrafter-player-sync/internal/assistant"
)

type assistantInventoryFile struct {
	id   string
	file modpackLocal
}

type assistantHostInventory struct {
	manager          string
	expected, loaded int
	missing          []assistantInventoryFile
	extra            []string
}

func captureAssistantHostInventory(manager string, expected map[string]bool,
	files map[string]modpackLocal, loaded []string) *assistantHostInventory {
	seen := make(map[string]bool, len(loaded))
	for _, hash := range loaded {
		seen[hash] = true
	}
	result := &assistantHostInventory{manager: manager, expected: len(expected), loaded: len(seen)}
	known := make(map[string]string, len(files))
	for _, id := range sortedModpackIDs(files) {
		file := files[id]
		if !assistantPackageID.MatchString(id) {
			continue
		}
		known[file.digest] = id
		if expected[file.digest] && !seen[file.digest] && len(result.missing) < assistantPackageLimit {
			result.missing = append(result.missing, assistantInventoryFile{id, file})
		}
	}
	for _, hash := range loaded {
		if !expected[hash] && len(result.extra) < assistantPackageLimit {
			id := known[hash]
			if id == "" {
				id = "unidentified"
			}
			if !slices.Contains(result.extra, id) {
				result.extra = append(result.extra, id)
			}
		}
	}
	return result
}

func (inv *assistantHostInventory) evidence(ctx context.Context, root string) (assistant.Evidence, int) {
	e := assistant.Evidence{
		Kind: "inventory_mismatch", Manager: inv.manager, Expected: inv.expected, Loaded: inv.loaded, Extra: inv.extra,
	}
	for _, item := range inv.missing {
		e.Missing = append(e.Missing, item.id)
	}
	dir, err := openLocalInstallRoot(root)
	if err != nil {
		return e, len(inv.missing)
	}
	defer dir.Close()
	var links *vortexLinkInventory
	if inv.manager == "vortex" {
		links = currentVortexLinks(dir)
		defer links.close()
	}
	var total int64
	unresolved := 0
	for _, item := range inv.missing {
		if ctx.Err() != nil {
			unresolved++
			continue
		}
		raw, err := sessionSourceFile(ctx, dir, links, item.file.path, min(addonDLLLimit, sessionMaxBytes-total))
		if err != nil || syncDigest(raw) != item.file.digest {
			unresolved++
			continue
		}
		total += int64(len(raw))
		plugin, err := assembly.Inspect(raw)
		if err != nil {
			unresolved++
		} else if !plugin {
			e.Companions = append(e.Companions, item.id)
		}
	}
	return e, unresolved
}

func (a *App) queueAssistantHostInventoryLocked(j *hostLaunchJob) {
	if j.assistantInventory == nil || !a.config.Assistant || !a.assistantServiceAllowed(a.config.Server) {
		return
	}
	err := a.startAssistantLocked("", "Why did Player Sync block this Host launch?", assistant.Evidence{},
		j.assistantInventory, nil, assistantProposal{}, "")
	if err != nil {
		a.assistantEventLocked("automatic analyses dropped", "warn", "The Assistant could not queue analysis of the host inventory mismatch.")
	} else {
		a.counters["Assistant host mismatches queued"]++
	}
}

func (a *App) assistantEvidence(j *assistantJob) (assistant.Evidence, string, map[string]string) {
	e := j.evidence
	if j.inventory != nil {
		var unresolved int
		e, unresolved = j.inventory.evidence(j.ctx, j.scope.root)
		if unresolved != 0 {
			a.flag("Assistant companion classifications unresolved", "warn", "Some missing DLLs could not be classified from their verified assembly metadata.")
		}
	}
	if e.Kind == "" {
		e.Kind = "chat"
	}
	if namedManager(j.scope.manager) {
		e.Manager = j.scope.manager
	}
	e.Packages, e.AvailablePackages, e.DependencyState = nil, nil, ""
	e.PackageCount, e.AvailablePackageCount = 0, 0
	if j.scope.root == "" || j.ctx.Err() != nil {
		return e, "", nil
	}
	a.mu.Lock()
	current := a.assistantStillCurrentLocked(j) && (j.session == "" || a.runtimeRootLocked() == j.scope.root)
	a.mu.Unlock()
	if !current {
		return e, "", nil
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		a.flag("Assistant evidence unavailable", "warn", "The Assistant could not read the selected ModPack profile.")
		revision = ""
	}
	activation := library.Activations[j.scope.root].Active
	if a.launchInspect != nil && j.ctx.Err() == nil {
		e.DependencyState = assistantDependencies(a.launchInspect(j.scope.root, j.scope.manager, j.owner))
	}
	if activation == nil || j.ctx.Err() != nil {
		return e, "", nil
	}
	selected := make(map[string]bool, len(activation.Items))
	var packages []string
	for _, item := range activation.Items {
		selected[item.ID] = true
		if packItemEnabled(item, false) {
			e.PackageCount++
			if assistantPackageID.MatchString(item.ID) {
				packages = append(packages, item.ID)
			}
		}
	}
	e.Packages = relevantAssistantPackages(packages, j.question)
	if j.session != "" {
		return e, "", nil
	}
	inventory, err := scanModpack(j.scope.root, nil)
	if err != nil || inventory.incomplete {
		a.flag("Assistant evidence ambiguous", "warn", "The Assistant could not establish the deployment inventory for a ModPack draft.")
		return e, revision, nil
	}
	var available []string
	for _, id := range sortedModpackIDs(inventory.files) {
		if !selected[id] && inventory.files[id].verifiedRead() {
			e.AvailablePackageCount++
			if assistantPackageID.MatchString(id) {
				available = append(available, id)
			}
		}
	}
	e.AvailablePackages = relevantAssistantPackages(available, j.question)
	reviewed := make(map[string]string, len(e.AvailablePackages))
	for _, id := range e.AvailablePackages {
		reviewed[id] = inventory.files[id].digest
	}
	return e, revision, reviewed
}

func relevantAssistantPackages(ids []string, question string) []string {
	slices.Sort(ids)
	question = strings.ToLower(question)
	slices.SortStableFunc(ids, func(a, b string) int {
		favoredA, favoredB := strings.Contains(question, a), strings.Contains(question, b)
		if favoredA == favoredB {
			return 0
		}
		if favoredA {
			return -1
		}
		return 1
	})
	return ids[:min(len(ids), assistant.MaxPackageIDs)]
}

func assistantDependencies(inspection setupInspection) string {
	switch {
	case inspection.Problem != "":
		return "unknown"
	case !inspection.BepInEx:
		return "missing_loader"
	case !inspection.ModConfMenu:
		return "missing_menu"
	case !compatibleLaunchBridge(inspection):
		return "bridge_unverified"
	default:
		return "ready"
	}
}

func (a *App) checkAssistantDependencies(j *assistantJob) (string, error) {
	form := modpackLaunchForm{Root: j.scope.root, Revision: j.proposal.revision}
	if _, _, _, err := a.readLaunchTarget(form); err != nil {
		return "", errors.New("The installation or profile changed. Ask the Assistant to review it again.")
	}
	if j.ctx.Err() != nil || a.launchInspect == nil {
		return "", errors.New("The dependency check could not finish.")
	}
	state := assistantDependencies(a.launchInspect(j.scope.root, j.scope.manager, j.owner))
	if _, _, _, err := a.readLaunchTarget(form); err != nil || j.ctx.Err() != nil {
		return "", errors.New("The installation or profile changed during the dependency check.")
	}
	j.evidence = assistant.Evidence{Kind: "chat", Manager: j.scope.manager, DependencyState: state}
	switch state {
	case "ready":
		return "Player Sync verified the loader, ModConfMenu, and the matching bridge.", nil
	case "missing_loader":
		return "Player Sync could not find BepInEx in the selected installation.", nil
	case "missing_menu":
		return "Player Sync could not verify ModConfMenu in the selected installation.", nil
	case "bridge_unverified":
		return "Player Sync could not verify the matching game bridge.", nil
	default:
		return "", errors.New("Player Sync could not verify the selected installation's dependencies.")
	}
}
