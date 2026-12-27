package desktop

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const (
	packRolePrefix   = "PCSMP2."
	packSourcePrefix = "PCSMP3."
)

type packItem struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Role      string `json:"role"`
	SourceRef string `json:"source_ref,omitempty"`
	Label     string `json:"label,omitempty"`
}

// Source-aware codes include both source fields on every row. The library and
// older codes can still omit these fields when an item has no source.
type packSourceWireItem struct {
	packItem
	SourceRef string `json:"source_ref"`
	Label     string `json:"label"`
}

func normalizePackItems(items []packItem) ([]packItem, error) {
	if len(items) > modpackMaxEntries {
		return nil, errors.New("a modpack profile can contain at most 256 entries")
	}
	out := append([]packItem{}, items...)
	slices.SortFunc(out, func(a, b packItem) int { return strings.Compare(a.ID, b.ID) })
	if err := validatePackItems(out); err != nil {
		return nil, err
	}
	return out, nil
}

func validatePackItems(items []packItem) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) > modpackMaxEntries {
		return errors.New("a modpack profile can contain at most 256 entries")
	}
	records := make([]modpackRecord, 0, len(items))
	sources := make(map[string]bool)
	for i, item := range items {
		switch item.Role {
		case "required", "optional", "host-only", "excluded":
		default:
			return errors.New("a modpack entry has an unsupported role")
		}
		if i > 0 && item.ID <= items[i-1].ID {
			return errors.New("modpack entry IDs must be unique and sorted")
		}
		if item.SourceRef != "" {
			id, ref, err := canonicalPackSource(item.SourceRef)
			if err != nil || ref != item.SourceRef || !validPackSourceLabel(item.Label) {
				return errors.New("a modpack entry has an invalid source link or mod name")
			}
			if sources[id] {
				return errors.New("a modpack can include each source listing only once")
			}
			sources[id] = true
			if item.SHA256 == "" {
				if item.ID != id || item.Version != "" {
					return errors.New("a link without a verified build must use its source ID")
				}
				continue
			}
		} else if item.Label != "" {
			return errors.New("a source mod name requires a source link")
		}
		records = append(records, modpackRecord{ID: item.ID, Version: item.Version, SHA256: item.SHA256})
	}
	if len(records) == 0 {
		return nil
	}
	return validateModpackRecords(records)
}

func encodePackCode(items []packItem) (string, error) {
	items, err := normalizePackItems(items)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", errors.New("add at least one mod before exporting a profile")
	}
	if slices.ContainsFunc(items, func(item packItem) bool { return item.SourceRef != "" }) {
		wireItems := make([]packSourceWireItem, len(items))
		for i, item := range items {
			wireItems[i] = packSourceWireItem{packItem: item, SourceRef: item.SourceRef, Label: item.Label}
		}
		return encodeModpackEnvelope(packSourcePrefix, wireItems)
	}
	return encodeModpackEnvelope(packRolePrefix, items)
}

func decodePackCode(code string) ([]packItem, error) {
	if len(code) > modpackMaxCode {
		return nil, errors.New("the modpack code exceeds its size limit")
	}
	code = strings.TrimSpace(code)
	if strings.HasPrefix(code, modpackPrefix) {
		legacy, err := decodeModpackCode(code)
		if err != nil {
			return nil, err
		}
		items := make([]packItem, len(legacy))
		for i, record := range legacy {
			items[i] = packItem{ID: record.ID, Version: record.Version, SHA256: record.SHA256, Role: "required"}
		}
		return items, nil
	}
	prefix := packRolePrefix
	if strings.HasPrefix(code, packSourcePrefix) {
		prefix = packSourcePrefix
	}
	raw, err := decodeModpackEnvelope(code, prefix)
	if err != nil {
		return nil, err
	}
	items, err := parseModpackList(raw, func(decoder *json.Decoder) (packItem, error) {
		return parsePackItem(decoder, prefix == packSourcePrefix)
	})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("the modpack code must contain at least one entry")
	}
	if err := validatePackItems(items); err != nil {
		return nil, err
	}
	return items, nil
}

func parsePackItem(decoder *json.Decoder, allowSource bool) (packItem, error) {
	required := []string{"id", "version", "sha256", "role"}
	if allowSource {
		required = append(required, "source_ref", "label")
	}
	fields, err := parseModpackFields(decoder, required...)
	if err != nil {
		return packItem{}, err
	}
	return packItem{
		ID: fields["id"], Version: fields["version"], SHA256: fields["sha256"], Role: fields["role"],
		SourceRef: fields["source_ref"], Label: fields["label"],
	}, nil
}
