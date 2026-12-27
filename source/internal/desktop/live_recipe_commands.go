package desktop

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/liverecipe"
	"planetcrafter-player-sync/internal/liverepair"
)

const (
	liveRecipeVersion = 1
	liveRecipeID      = "hud-power"
)

type liveRecipeOfferView struct {
	Title    string `json:"title"`
	Revision int    `json:"revision"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Digest   string `json:"digest"`
	Expires  int64  `json:"expires"`
}

type liveRecipeView struct {
	Status         string               `json:"status"`
	Inbox          string               `json:"inbox"`
	Offer          *liveRecipeOfferView `json:"offer,omitempty"`
	RevokedThrough int                  `json:"revokedThrough,omitempty"`
	ActiveRevision int                  `json:"activeRevision,omitempty"`
	ActiveDigest   string               `json:"activeDigest,omitempty"`
	ControlID      string               `json:"controlId,omitempty"`
	CanActivate    bool                 `json:"canActivate"`
	CanWithdraw    bool                 `json:"canWithdraw"`
	Operation      *repairCommandStatus `json:"operation,omitempty"`
}

func liveRecipeMatchesKit(r liverecipe.Recipe, receipt liverepair.Receipt) bool {
	if !receipt.Verified || !repairScope(receipt).valid() || r.Revoked {
		return false
	}
	for _, build := range receipt.Kit {
		if strings.EqualFold(build.GUID, r.Target) && build.Version == r.Version && strings.EqualFold(build.SHA256, r.SHA256) {
			return true
		}
	}
	return false
}

func (a *App) liveRecipeViewLocked(now time.Time) liveRecipeView {
	book, b := a.liveRecipes, &a.repairChannel
	view := liveRecipeView{Inbox: filepath.Join(a.dir, liveRecipeInboxName), RevokedThrough: book.revokedThrough()}
	offer, eligibleOffer := book.offer(now)
	if eligibleOffer {
		view.Offer = &liveRecipeOfferView{
			Title: "HUD Metrics power readout guard", Revision: offer.recipe.Revision,
			Version: offer.recipe.Version, SHA256: offer.recipe.SHA256, Digest: offer.digest, Expires: offer.recipe.Expires,
		}
	}
	receipt, root := a.liveRepairScopeAtLocked(now)
	hasBridge := a.repairChannelReadyLocked() && b.recipeVersion == liveRecipeVersion
	if hasBridge {
		view.ControlID = b.controlID
		view.ActiveRevision, view.ActiveDigest = b.activeRecipeRevision, b.activeRecipeDigest
		if operation := a.repairChannelStatusLocked(); operation != nil && operation.RecipeDigest != "" {
			view.Operation = operation
		}
	}
	view.CanWithdraw = hasBridge && b.pending == nil && view.ActiveRevision > view.RevokedThrough
	view.CanActivate = eligibleOffer && hasBridge && b.pending == nil && root != "" &&
		offer.recipe.Revision > view.ActiveRevision && liveRecipeMatchesKit(offer.recipe, receipt)
	switch {
	case book.blocked:
		view.Status = "registry-unavailable"
	case !book.ready || book.writing:
		view.Status = "checking"
	case !hasBridge:
		view.Status = "bridge-unavailable"
	case view.ActiveRevision > 0 && view.ActiveRevision <= view.RevokedThrough:
		view.Status = "revocation-pending"
	case view.ActiveRevision > 0:
		view.Status = "active"
	case !eligibleOffer && book.latest.recipe.Revoked:
		view.Status = "revoked"
	case !eligibleOffer && book.latest.digest != "":
		view.Status = "expired"
	case !eligibleOffer:
		view.Status = "empty"
	case !liveRecipeMatchesKit(offer.recipe, receipt):
		view.Status = "target-mismatch"
	default:
		view.Status = "available"
	}
	return view
}

func (a *App) getLiveRecipes(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.liveRecipeViewLocked(time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

type liveRecipeOperationForm struct {
	Operation string `json:"operation"`
	Revision  int    `json:"revision"`
	Digest    string `json:"digest"`
	ControlID string `json:"controlId"`
	Consent   bool   `json:"consent"`
}

func (a *App) postLiveRecipeOperation(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	var f liveRecipeOperationForm
	if !readJSON(w, r, &f) {
		return
	}
	if !f.Consent || !bindingSessionID.MatchString(f.ControlID) || !modpackSHA256Pattern.MatchString(f.Digest) ||
		f.Revision <= 0 || f.Revision > 1<<31-1 || (f.Operation != "activate" && f.Operation != "withdraw") {
		writeError(w, http.StatusBadRequest, errors.New("Review and confirm a signed repair for this game."))
		return
	}
	a.mu.Lock()
	status, err := a.queueLiveRecipeLocked(time.Now(), f)
	if err != nil {
		a.counters["Signed repair commands blocked"]++
	}
	a.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

func (a *App) queueLiveRecipeLocked(now time.Time, f liveRecipeOperationForm) (repairCommandStatus, error) {
	r, root := a.liveRepairScopeAtLocked(now)
	b := &a.repairChannel
	a.refreshRepairChannelLocked(now, r, root)
	if b.controlID == "" || b.controlID != f.ControlID || b.recipeVersion != liveRecipeVersion ||
		now.Sub(b.polled) >= repairPollAge || b.root != root || root == "" || b.scope != repairScope(r) || !r.Verified {
		return repairCommandStatus{}, errors.New("The current game must verify the signed-repair bridge. Review the game again.")
	}
	if b.pending != nil {
		return repairCommandStatus{}, errors.New("Finish the pending repair request in ModConfMenu first.")
	}
	p := &repairOperationLease{
		recipeDigest: f.Digest, priorRecipeRevision: b.activeRecipeRevision, priorRecipeDigest: b.activeRecipeDigest,
		expires: now.Add(repairIntentLifetime),
		status: repairCommandStatus{Operation: f.Operation, RepairID: liveRecipeID, Revision: f.Revision,
			State: "awaiting-game", Origin: "local", RecipeDigest: f.Digest},
	}
	if f.Operation == "activate" {
		offer, ok := a.liveRecipes.offer(now)
		if !ok || offer.digest != f.Digest || offer.recipe.Revision != f.Revision || f.Revision <= b.activeRecipeRevision ||
			!liveRecipeMatchesKit(offer.recipe, r) {
			return repairCommandStatus{}, errors.New("The signed repair or running HUD Metrics build changed. Review the exact build and revision again.")
		}
		recipe := offer.recipe
		p.recipe = &recipe
		p.expires = minRepairTime(p.expires, time.Unix(recipe.Expires, 0))
	} else if f.Operation != "withdraw" || f.Revision <= a.liveRecipes.revokedThrough() ||
		b.activeRecipeDigest != f.Digest || b.activeRecipeRevision != f.Revision {
		return repairCommandStatus{}, errors.New("The active signed repair changed or has been revoked.")
	}
	id, err := newFriendID()
	if err != nil {
		return repairCommandStatus{}, errors.New("A repair request ID is unavailable.")
	}
	p.status.ID = id
	b.pending = p
	a.counters["Signed repair commands queued"]++
	return p.status, nil
}

func (a *App) liveRecipeGrantAllowedLocked(now time.Time, p *repairOperationLease, receipt liverepair.Receipt) bool {
	b := &a.repairChannel
	if b.recipeVersion != liveRecipeVersion || p.status.Origin != "local" || p.status.RepairID != liveRecipeID ||
		b.activeRecipeRevision != p.priorRecipeRevision || b.activeRecipeDigest != p.priorRecipeDigest {
		return false
	}
	switch p.status.Operation {
	case "activate":
		offer, ok := a.liveRecipes.offer(now)
		return ok && offer.digest == p.recipeDigest && offer.recipe.Revision == p.status.Revision &&
			p.status.Revision > b.activeRecipeRevision && liveRecipeMatchesKit(offer.recipe, receipt)
	case "withdraw":
		return p.status.Revision > a.liveRecipes.revokedThrough() &&
			b.activeRecipeRevision == p.status.Revision && b.activeRecipeDigest == p.recipeDigest
	default:
		return false
	}
}

func liveRecipeResultMatches(b *repairChannelBroker, p *repairOperationLease) bool {
	if b.recipeVersion != liveRecipeVersion {
		return false
	}
	if p.status.Operation == "activate" {
		return b.activeRecipeRevision == p.status.Revision && b.activeRecipeDigest == p.recipeDigest
	}
	return p.status.Operation == "withdraw" && b.activeRecipeRevision == 0 && b.activeRecipeDigest == ""
}
