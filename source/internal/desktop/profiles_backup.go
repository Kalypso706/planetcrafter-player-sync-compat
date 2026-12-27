package desktop

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const maxPackBackups = 64

// A backup is an inactive copy of a profile definition. It is kept apart
// from saved profiles and activation snapshots, including when checking pins.
type packBackup struct {
	ID        string      `json:"id"`
	CreatedAt time.Time   `json:"created_at"`
	Profile   packProfile `json:"profile"`
}

type packBackupView struct {
	ID        string    `json:"id"`
	ProfileID string    `json:"profile_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	ItemCount int       `json:"item_count"`
}

func packBackupViews(backups []packBackup) []packBackupView {
	views := make([]packBackupView, 0, len(backups))
	for _, backup := range slices.Backward(backups) {
		views = append(views, packBackupView{
			ID: backup.ID, ProfileID: backup.Profile.ID, Name: backup.Profile.Name,
			CreatedAt: backup.CreatedAt, ItemCount: len(backup.Profile.Items),
		})
	}
	return views
}

func activePackIDs(activations map[string]packActivation) []string {
	seen := make(map[string]struct{}, len(activations))
	for _, activation := range activations {
		if activation.Active != nil {
			seen[activation.Active.ID] = struct{}{}
		}
	}
	ids := slices.AppendSeq(make([]string, 0, len(seen)), maps.Keys(seen))
	slices.Sort(ids)
	return ids
}

func validatePackBackups(backups []packBackup) error {
	if len(backups) > maxPackBackups {
		return errors.New("the ModPack library exceeds its backup limit")
	}
	seen := make(map[string]bool, len(backups))
	for _, backup := range backups {
		if seen[backup.ID] || !packProfileIDPattern.MatchString(backup.ID) || backup.CreatedAt.IsZero() {
			return errors.New("the ModPack library contains invalid or duplicate backup metadata")
		}
		if err := validatePackProfile(backup.Profile); err != nil {
			return err
		}
		seen[backup.ID] = true
	}
	return nil
}

func backUpOrRemovePackProfile(library *packLibrary, form packProfileForm) (string, bool, error) {
	remove := form.Action == "remove" || form.Action == "delete"
	// Older desktop clients already confirm the legacy delete action in their UI.
	if form.Action == "remove" && !form.Confirm {
		return "", false, errors.New("confirm removal of the saved profile")
	}
	index := findPackProfile(library.Profiles, form.ID)
	if index == -1 {
		return "", false, errors.New("the saved ModPack profile was not found")
	}
	if remove && slices.Contains(activePackIDs(library.Activations), form.ID) {
		return "", false, errors.New("this profile is active in an installation. Activate a different profile there before removing it")
	}
	profile := library.Profiles[index]
	id, added, err := backUpPackProfile(library, profile)
	if err != nil {
		return "", false, err
	}
	if remove {
		library.Profiles = slices.Delete(library.Profiles, index, index+1)
	}
	return id, added || remove, nil
}

func backUpPackProfile(library *packLibrary, profile packProfile) (string, bool, error) {
	for _, backup := range slices.Backward(library.Backups) {
		if samePackTarget(backup.Profile, profile) {
			return backup.ID, false, nil
		}
	}
	if len(library.Backups) >= maxPackBackups {
		return "", false, errors.New("there are 64 local ModPack backups. Discard an old backup before saving a new one")
	}
	id, err := newPackProfileID()
	if err != nil {
		return "", false, err
	}
	profile.Items = slices.Clone(profile.Items)
	library.Backups = append(library.Backups, packBackup{ID: id, CreatedAt: time.Now().UTC(), Profile: profile})
	return id, true, nil
}

func findPackBackup(backups []packBackup, id string) int {
	return slices.IndexFunc(backups, func(backup packBackup) bool { return backup.ID == id })
}

func restorePackBackup(library *packLibrary, form packProfileForm) (string, error) {
	index := findPackBackup(library.Backups, form.ID)
	if index == -1 {
		return "", errors.New("the ModPack backup was not found")
	}
	profile := library.Backups[index].Profile
	name := strings.TrimSpace(form.Name)
	if name == "" {
		name = availableBackupProfileName(library.Profiles, profile.Name)
	} else if namedPackProfileExists(library.Profiles, name) {
		return "", errors.New("a saved profile already uses that name. Choose another name")
	}
	err := saveNamedPackProfile(library, packProfileForm{
		Name: name, Description: profile.Description, Items: profile.Items,
	})
	if err != nil {
		return "", err
	}
	return library.Profiles[len(library.Profiles)-1].ID, nil
}

func namedPackProfileExists(profiles []packProfile, name string) bool {
	return slices.ContainsFunc(profiles, func(profile packProfile) bool {
		return strings.EqualFold(strings.TrimSpace(profile.Name), name)
	})
}

func availableBackupProfileName(profiles []packProfile, original string) string {
	name := strings.TrimSpace(original)
	if !namedPackProfileExists(profiles, name) {
		return name
	}
	runes := []rune(name)
	for copyNumber := 1; ; copyNumber++ {
		suffix := " (restored)"
		if copyNumber > 1 {
			suffix = fmt.Sprintf(" (restored %d)", copyNumber)
		}
		candidate := strings.TrimSpace(string(runes[:min(len(runes), 80-len(suffix))])) + suffix
		if !namedPackProfileExists(profiles, candidate) {
			return candidate
		}
	}
}

func discardPackBackup(library *packLibrary, form packProfileForm) error {
	if !form.Confirm {
		return errors.New("confirm discarding this ModPack backup")
	}
	index := findPackBackup(library.Backups, form.ID)
	if index == -1 {
		return errors.New("the ModPack backup was not found")
	}
	library.Backups = slices.Delete(library.Backups, index, index+1)
	return nil
}
