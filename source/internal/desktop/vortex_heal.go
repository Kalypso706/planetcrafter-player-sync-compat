package desktop

import (
	"context"
	"fmt"
	"path/filepath"
)

// Each request covers a single plugin. Only Vortex can change mod enablement.
// Re-read both deployment and profile after each change, before refreshing pins.
func (a *App) healVortexDuplicates(ctx context.Context, root, expected string, pins []packItem) error {
	prior := packItemsByID(pins)
	var scope vortexGameProfiles
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		inv, err := scanModpackWithLinks(root, nil, true)
		if err != nil {
			return err
		}
		if inv.incomplete {
			return fmt.Errorf("Incomplete Vortex inventory before repair")
		}
		var id string
		for _, key := range sortedModpackIDs(inv.files) {
			if inv.files[key].copies > 1 {
				id = key
				break
			}
		}
		if id == "" {
			return nil
		}
		if count >= 16 {
			return fmt.Errorf("Too many duplicate groups for one Host operation")
		}
		if id == modpackID(bridgeDLL) || id == "modconfmenu" || id == "modconfmenu.addon" {
			return fmt.Errorf("Duplicate protected dependency %s.dll requires a dependency repair", id)
		}
		game, view := currentVortexProfileGame(filepath.Dir(root))
		if !view.Fresh || game.HostBusy || game.ActiveID == "" || game.ActiveID != game.DeployedID || (expected != "" && game.ActiveID != expected) || (count > 0 && !sameHostVortexProfile(scope, game)) {
			return fmt.Errorf("Vortex profile changed before repairing %s.dll", id)
		}
		scope = game
		if running, err := a.launchGameRunning(ctx); err != nil || running {
			return fmt.Errorf("Close Planet Crafter before repairing %s.dll", id)
		}
		pin := prior[id].SHA256
		if pin == "" {
			pin = inv.files[id].digest
		}
		if !modpackSHA256Pattern.MatchString(pin) {
			return fmt.Errorf("Conflicting %s.dll versions have no verified profile pin; choose a saved profile containing the intended version", id)
		}
		dir, err := vortexHostFolder()
		if err != nil {
			return err
		}
		err = a.dispatchVortexRequest(ctx, dir, root, game, id+":"+pin)
		dir.Close()
		if err != nil {
			return fmt.Errorf("Vortex repair for %s.dll failed: %w", id, err)
		}
		after, err := scanModpackWithLinks(root, nil, true)
		if err != nil || after.incomplete || after.files[id].copies != 1 || after.files[id].digest != pin {
			return fmt.Errorf("Vortex did not retain exactly the selected %s.dll", id)
		}
		a.flag("Vortex duplicate repaired", "info", "Verified a single deployed copy of "+id+".dll after redeployment.")
	}
}
