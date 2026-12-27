package liverepair

import (
	"bytes"
	"encoding/json"
	"slices"

	bolt "go.etcd.io/bbolt"
)

func saveCatalog(tx *bolt.Tx, catalog *Catalog) error {
	catalogs := tx.Bucket(catalogBucket)
	prefix := []byte(catalog.Digest)
	if catalogs.Get(prefix) != nil {
		return nil
	}
	order, err := catalogs.NextSequence()
	if err != nil {
		return err
	}
	if err := putValue(catalogs, prefix, storedCatalog{Catalog: catalog, Order: order}); err != nil {
		return err
	}
	rules := tx.Bucket(ruleBucket)
	fingerprints := tx.Bucket(fingerprintBucket)
	for _, rule := range catalog.Repairs {
		ruleKey := indexKey(catalog.Digest+rule.ID, uint64(rule.Revision))
		if err := putValue(rules, ruleKey, rule); err != nil {
			return err
		}
		for _, fingerprint := range rule.Fingerprints {
			if err := fingerprints.Put([]byte(catalog.Digest+fingerprint), ruleKey); err != nil {
				return err
			}
		}
	}
	if !countOver(catalogs, catalogLimit) {
		return nil
	}
	var oldestKey []byte
	var oldestOrder uint64
	if err := catalogs.ForEach(func(key, data []byte) error {
		var stored storedCatalog
		if err := json.Unmarshal(data, &stored); err != nil || stored.Order == 0 {
			return ErrStorage
		}
		if oldestKey == nil || stored.Order < oldestOrder {
			oldestKey = bytes.Clone(key)
			oldestOrder = stored.Order
		}
		return nil
	}); err != nil {
		return err
	}
	if err := deletePrefix(rules, oldestKey); err != nil {
		return err
	}
	if err := deletePrefix(fingerprints, oldestKey); err != nil {
		return err
	}
	return catalogs.Delete(oldestKey)
}

func deletePrefix(bucket *bolt.Bucket, prefix []byte) error {
	cursor := bucket.Cursor()
	for key, _ := cursor.Seek(prefix); bytes.HasPrefix(key, prefix); key, _ = cursor.Seek(prefix) {
		if err := cursor.Delete(); err != nil {
			return err
		}
	}
	return nil
}

func addKit(tx *bolt.Tx, id string, builds []Build) error {
	kits := tx.Bucket(kitBucket)
	key := []byte(id)
	var kit storedKit
	if err := readValue(kits, key, &kit); err != nil {
		return err
	}
	if kit.Refs == 0 {
		kit.Builds = builds
		for _, build := range builds {
			if err := tx.Bucket(buildBucket).Put(buildKitKey(build, id), key); err != nil {
				return err
			}
		}
	} else if !slices.Equal(kit.Builds, builds) {
		return ErrStorage
	}
	kit.Refs++
	return putValue(kits, key, kit)
}

func removeKitRef(tx *bolt.Tx, id string) error {
	kits := tx.Bucket(kitBucket)
	key := []byte(id)
	var kit storedKit
	if err := readValue(kits, key, &kit); err != nil {
		return err
	}
	if kit.Refs == 0 {
		return ErrStorage
	}
	if kit.Refs > 1 {
		kit.Refs--
		return putValue(kits, key, kit)
	}
	for _, build := range kit.Builds {
		if err := tx.Bucket(buildBucket).Delete(buildKitKey(build, id)); err != nil {
			return err
		}
	}
	return kits.Delete(key)
}

func buildKitKey(build Build, id string) []byte {
	return []byte(kitDigest([]Build{build}) + id)
}

// KitsForBuild returns the retained kits indexed by an exact plugin build.
func (s *Store) KitsForBuild(build Build, limit int) ([]string, error) {
	hash := KitSHA256([]Build{build})
	if hash == "" {
		return nil, ErrInvalid
	}
	var kits []string
	err := s.db.View(func(tx *bolt.Tx) error {
		cursor := tx.Bucket(buildBucket).Cursor()
		prefix := []byte(hash)
		for key, value := cursor.Seek(prefix); bytes.HasPrefix(key, prefix); key, value = cursor.Next() {
			kits = append(kits, string(value))
			if len(kits) == historyLimit(limit) {
				break
			}
		}
		return nil
	})
	return kits, storageError(err)
}

func (s *Store) Recent(limit int) ([]Record, error) {
	return s.History(HistoryQuery{Limit: limit})
}

// History returns recent typed decisions, optionally filtered by kit, local
// session pseudonym, review rule and observed error fingerprint.
func (s *Store) History(query HistoryQuery) ([]Record, error) {
	if (query.KitID != "" && !validHex(query.KitID, 64)) ||
		(query.SessionKey != "" && !validHex(query.SessionKey, 64)) ||
		(query.RepairID != "" && !validToken(query.RepairID, 64, "-")) ||
		(query.Fingerprint != "" && !validFingerprint(query.Fingerprint)) {
		return nil, ErrInvalid
	}
	var records []Record
	limit := historyLimit(query.Limit)
	err := s.db.View(func(tx *bolt.Tx) error {
		history := tx.Bucket(historyBucket)
		index := history
		var prefix []byte
		if query.KitID != "" {
			index = tx.Bucket(kitHistoryBucket)
			prefix = []byte(query.KitID)
		} else if query.SessionKey != "" {
			index = tx.Bucket(sequenceBucket)
			prefix = []byte(query.SessionKey)
		}
		cursor := index.Cursor()
		key, value := seekLast(cursor, prefix)
		for ; key != nil && bytes.HasPrefix(key, prefix); key, value = cursor.Prev() {
			data := value
			if index != history {
				data = history.Get(value)
			}
			var record Record
			if err := json.Unmarshal(data, &record); err != nil {
				return ErrStorage
			}
			if !matchesHistory(record, query) {
				continue
			}
			if record.KitID != "" {
				var kit storedKit
				if err := readValue(tx.Bucket(kitBucket), []byte(record.KitID), &kit); err != nil {
					return err
				}
				if kit.Refs == 0 {
					return ErrStorage
				}
				record.Kit = kit.Builds
			}
			records = append(records, record)
			if len(records) == limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, storageError(err)
	}
	return records, nil
}

func seekLast(cursor *bolt.Cursor, prefix []byte) (key, value []byte) {
	if prefix == nil {
		return cursor.Last()
	}
	// Appending nine 0xff bytes sorts after every eight-byte ordinal for
	// this fixed-length prefix and before any entry for a different prefix.
	upper := append(bytes.Clone(prefix), bytes.Repeat([]byte{0xff}, 9)...)
	if found, _ := cursor.Seek(upper); found == nil {
		return cursor.Last()
	}
	return cursor.Prev()
}

func matchesHistory(record Record, query HistoryQuery) bool {
	if query.SessionKey != "" && record.SessionKey != query.SessionKey {
		return false
	}
	if query.RepairID != "" && !slices.ContainsFunc(record.Decisions, func(decision Decision) bool {
		return decision.ID == query.RepairID
	}) {
		return false
	}
	if query.Fingerprint != "" && !slices.ContainsFunc(record.Incidents, func(incident Incident) bool {
		return incident.Fingerprint == query.Fingerprint
	}) {
		return false
	}
	return true
}

func historyLimit(limit int) int {
	if limit <= 0 {
		return 20
	}
	return min(limit, 100)
}

func (s *Store) Stats() (Totals, error) {
	var totals Totals
	err := s.db.View(func(tx *bolt.Tx) error {
		return readValue(tx.Bucket(metaBucket), totalsKey, &totals)
	})
	return totals, storageError(err)
}
