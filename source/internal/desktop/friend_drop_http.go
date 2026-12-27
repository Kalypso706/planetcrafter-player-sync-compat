package desktop

import (
	"errors"
	"io"
	"net/http"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

func (a *App) getFriendDropSuggestion(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.friendDropViewLocked(time.Now())
	a.mu.Unlock()
	if view.Phase != "received" || view.SupportPatch || view.Review == nil {
		view = friendDropView{Phase: "idle"}
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) dismissFriendDropSuggestion(digest string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, binding := a.friendDrop, a.presence
	if s == nil || s.phase != "received" || s.supportPatch || s.review == nil ||
		s.review.Digest != digest || !a.presenceCurrentLocked(binding, time.Now()) || binding.id != s.self {
		return errors.New("Review the incoming mod suggestion received by this Steam account before dismissing it.")
	}
	s.finish("idle", "")
	a.friendDrop = nil
	a.friendDropAuditLocked("dismissed", "info", "The player dismissed an incoming mod suggestion.")
	return nil
}

func (a *App) postFriendDropSuggestion(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Action   string `json:"action"`
		Digest   string `json:"digest"`
		Revision string `json:"revision,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if !readJSON(w, r, &form) {
		return
	}
	if !modpackSHA256Pattern.MatchString(form.Digest) {
		writeError(w, http.StatusBadRequest, errors.New("Refresh the received mod suggestion before applying changes."))
		return
	}
	var err error
	switch form.Action {
	case "install":
		if !modpackSHA256Pattern.MatchString(form.Revision) {
			writeError(w, http.StatusBadRequest, errors.New("Refresh your Managed profile before installing the mod."))
			return
		}
		err = a.installFriendDrop(friendDropForm{Digest: form.Digest, Revision: form.Revision})
	case "dismiss":
		if form.Revision != "" {
			writeError(w, http.StatusBadRequest, errors.New("Dismiss only the selected mod suggestion."))
			return
		}
		err = a.dismissFriendDropSuggestion(form.Digest)
	default:
		writeError(w, http.StatusBadRequest, errors.New("Review the received mod suggestion before applying changes."))
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result{OK: true})
}

// This local automation endpoint accepts only bytes provided explicitly by its
// caller. Handler enforces its established loopback, origin and CSRF checks.
func (a *App) dispatchFriendDrop(w http.ResponseWriter, r *http.Request) {
	if !a.friendDropUploadMu.TryLock() {
		writeError(w, http.StatusConflict, errFriendDropBusy)
		return
	}
	defer a.friendDropUploadMu.Unlock()
	peer, archive, err := readFriendDropDispatch(w, r)
	if err != nil {
		a.flag("Friend mod delivery dispatch rejected", "warn", "The local mod delivery dispatch was malformed.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := a.startVerifiedFriendDrop(peer, archive); err != nil {
		a.flag("Friend mod delivery dispatch rejected", "warn", "The local dispatch had no current verified peer or an earlier delivery is pending.")
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result{OK: true})
}

func readFriendDropDispatch(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLocalZIPBytes+(32<<10))
	parts, err := r.MultipartReader()
	bad := errors.New("Provide a verified Steam peer and one mod ZIP up to 32 MiB.")
	if err != nil {
		return "", nil, bad
	}
	var peer string
	var archive []byte
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			if !presence.ValidSteamID(peer) || len(archive) == 0 {
				return "", nil, bad
			}
			return peer, archive, nil
		}
		if err != nil {
			return "", nil, bad
		}
		switch part.FormName() {
		case "peer":
			if peer != "" || part.FileName() != "" {
				return "", nil, bad
			}
			value, err := io.ReadAll(io.LimitReader(part, 18))
			if err != nil || !presence.ValidSteamID(string(value)) {
				return "", nil, bad
			}
			peer = string(value)
		case "file":
			if archive != nil || part.FileName() == "" {
				return "", nil, bad
			}
			archive, err = io.ReadAll(io.LimitReader(part, maxLocalZIPBytes+1))
			if err != nil || len(archive) == 0 || len(archive) > maxLocalZIPBytes {
				return "", nil, bad
			}
		default:
			return "", nil, bad
		}
	}
}
