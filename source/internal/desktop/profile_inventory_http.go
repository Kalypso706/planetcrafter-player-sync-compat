package desktop

import (
	"errors"
	"net/http"
	"strings"
)

func (a *App) getProfileInventory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.profileInventorySnapshot())
}

func (a *App) postProfileInventory(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var form profileInventoryForm
	if !readJSON(w, r, &form) {
		return
	}
	form.Name = strings.TrimSpace(form.Name)
	if err := validateProfileInventoryForm(form); err != nil {
		a.flag("Profile inventory malformed requests", "warn", "An invalid Profile inventory request was refused.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	view, err := a.startProfileInventory(form)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func validateProfileInventoryForm(form profileInventoryForm) error {
	target := modpackSHA256Pattern.MatchString(form.ID) && modpackSHA256Pattern.MatchString(form.Revision)
	other := modpackSHA256Pattern.MatchString(form.OtherID) && modpackSHA256Pattern.MatchString(form.OtherRevision)
	noTarget := form.ID == "" && form.Revision == ""
	noOther := form.OtherID == "" && form.OtherRevision == ""
	noSave := form.LibraryRevision == "" && form.Name == ""
	libraryRevision := form.LibraryRevision == missingPackRevision || modpackSHA256Pattern.MatchString(form.LibraryRevision)
	review := (form.LibraryRevision == "" || libraryRevision) && form.Name == ""
	save := libraryRevision &&
		form.Name != "" && len(form.Name) <= 64 && validPackText(form.Name, false)
	switch form.Action {
	case "refresh":
		if noTarget && noOther && noSave {
			return nil
		}
	case "compare":
		if target && other && form.ID != form.OtherID && review {
			return nil
		}
	case "validate", "play":
		if target && noOther && review {
			return nil
		}
	case "clone":
		if target && noOther && save {
			return nil
		}
	}
	return errors.New("Choose a valid Profile inventory action and provide the reviewed profile revision.")
}
