package liverepair

import "slices"

const counterLimit = 1_000_000_000_000

// Decision describes current probe and intervention results for a reviewed rule.
type Decision struct {
	ID            string `json:"id"`
	Revision      int    `json:"revision"`
	State         string `json:"state"`
	Reason        string `json:"reason"`
	Checks        uint64 `json:"checks"`
	Interventions uint64 `json:"interventions"`
	Errors        uint64 `json:"errors"`
}

// Incident counts observations of a fixed fingerprint for the current binding.
// No free text or events with player data may cross this boundary.
type Incident struct {
	Fingerprint string `json:"fingerprint"`
	Count       uint64 `json:"count"`
}

// Receipt is a checkpoint from the running bridge. The desktop must authorize
// its current binding, runtime root and time before recording it in the store.
type Receipt struct {
	Schema        int        `json:"schema"`
	Session       string     `json:"session"`
	Sequence      uint64     `json:"sequence"`
	Generation    uint64     `json:"generation"`
	At            int64      `json:"at"`
	CatalogSHA256 string     `json:"catalogSha256"`
	GameModule    string     `json:"gameModule"`
	Role          string     `json:"role"`
	Verified      bool       `json:"verified"`
	Kit           []Build    `json:"kit"`
	Decisions     []Decision `json:"decisions"`
	Incidents     []Incident `json:"incidents"`
	Dropped       uint64     `json:"dropped"`
}

func (c *Catalog) DecodeReceipt(data []byte) (Receipt, error) {
	var receipt Receipt
	if err := decodeObject(data, &receipt); err != nil {
		return Receipt{}, err
	}
	if err := c.ValidateReceipt(receipt); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func (c *Catalog) ValidateReceipt(receipt Receipt) error {
	if receipt.Schema != SchemaVersion {
		return ErrSchema
	}
	if c.Digest == "" || receipt.CatalogSHA256 != c.Digest {
		return ErrCatalog
	}
	if !validHex(receipt.Session, 32) || !validRole(receipt.Role) ||
		receipt.Sequence == 0 || receipt.Sequence > counterLimit ||
		receipt.Generation == 0 || receipt.Generation > counterLimit ||
		receipt.At < 1 || receipt.At > 1<<40 ||
		receipt.Dropped > counterLimit ||
		(receipt.GameModule != "" && !validModule(receipt.GameModule)) ||
		(receipt.Verified && receipt.GameModule == "") ||
		(!receipt.Verified && len(receipt.Kit) != 0) ||
		len(receipt.Decisions) > decisionLimit || len(receipt.Incidents) > 16 {
		return ErrInvalid
	}
	if _, ok := canonicalKit(receipt.Kit); !ok {
		return ErrInvalid
	}

	var eligible []Decision
	if receipt.Verified && receipt.GameModule == c.GameModule {
		eligible = c.Match(receipt.Kit, receipt.Role)
	}
	for i, decision := range receipt.Decisions {
		if c.ValidateDecision(decision) != nil ||
			slices.ContainsFunc(receipt.Decisions[:i], func(previous Decision) bool { return previous.ID == decision.ID }) {
			return ErrInvalid
		}
		if needsMatch(decision) {
			if !slices.ContainsFunc(eligible, func(candidate Decision) bool {
				return candidate.ID == decision.ID && candidate.State == "eligible"
			}) {
				return ErrInvalid
			}
		}
	}
	for i, incident := range receipt.Incidents {
		if !validFingerprint(incident.Fingerprint) || incident.Count == 0 || incident.Count > counterLimit ||
			slices.ContainsFunc(receipt.Incidents[:i], func(previous Incident) bool {
				return previous.Fingerprint == incident.Fingerprint
			}) {
			return ErrInvalid
		}
	}
	return nil
}

func needsMatch(decision Decision) bool {
	switch decision.State {
	case "eligible", "armed", "intervened":
		return true
	case "withdrawn":
		// This specific withdrawal reason allows a local restore request.
		return decision.Reason == "operator-disabled"
	}
	return false
}

// ValidateDecision checks the scope-independent status shape. A caller that
// trusts an active claim also needs the authorized binding and exact kit check.
func (c *Catalog) ValidateDecision(decision Decision) error {
	rule, found := c.Lookup(decision.ID)
	if !found || rule.Revision != decision.Revision ||
		decision.Checks > counterLimit || decision.Interventions > decision.Checks || decision.Errors > counterLimit ||
		!validReason(decision.Reason) {
		return ErrInvalid
	}
	switch decision.State {
	case "eligible", "armed", "blocked", "failed", "withdrawn":
		return nil
	case "intervened":
		if decision.Interventions > 0 {
			return nil
		}
	}
	return ErrInvalid
}

func validReason(reason string) bool {
	switch reason {
	case "matched", "active", "handled", "preference-off", "role-mismatch", "unknown-kit",
		"build-mismatch", "game-mismatch", "missing-mod", "conflict", "probe-failed",
		"hook-failed", "verification-lost", "session-ended", "operator-disabled",
		"condition-inactive", "recurred", "revoked":
		return true
	}
	return false
}
