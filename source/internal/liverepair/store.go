package liverepair

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	databaseSchema   = 1
	journalLimit     = 512
	summaryLimit     = 64
	sessionLimit     = 64
	catalogLimit     = 16
	checkpointPeriod = 5 * 60 // seconds between summaries of a running scope
)

var (
	metaBucket        = []byte("meta")
	catalogBucket     = []byte("catalogs")
	ruleBucket        = []byte("rules")
	fingerprintBucket = []byte("fingerprints")
	kitBucket         = []byte("kits")
	buildBucket       = []byte("build-kits")
	sessionBucket     = []byte("sessions")
	historyBucket     = []byte("history")
	sequenceBucket    = []byte("session-sequences")
	kitHistoryBucket  = []byte("kit-history")
	schemaKey         = []byte("schema")
	namespaceKey      = []byte("namespace")
	totalsKey         = []byte("totals")
)

// Store is the desktop-owned local database. Callers run its I/O in a
// background worker and require an authenticated current binding for Apply.
type Store struct {
	db        *bolt.DB
	namespace []byte
}

type ApplyResult struct {
	Recorded bool   `json:"recorded"`
	Replay   bool   `json:"replay"`
	Gap      uint64 `json:"gap"`
	KitID    string `json:"kitId,omitempty"`
}

// Record is durable evidence. SessionKey is a local pseudonym rather than a
// reusable binding or Steam account identifier.
type Record struct {
	SessionKey    string     `json:"sessionKey"`
	Sequence      uint64     `json:"sequence"`
	Generation    uint64     `json:"generation"`
	At            int64      `json:"at"`
	CatalogSHA256 string     `json:"catalogSha256"`
	GameModule    string     `json:"gameModule"`
	Role          string     `json:"role"`
	Verified      bool       `json:"verified"`
	KitID         string     `json:"kitId,omitempty"`
	Kit           []Build    `json:"kit,omitempty"`
	Decisions     []Decision `json:"decisions"`
	Incidents     []Incident `json:"incidents"`
	Dropped       uint64     `json:"dropped"`
	Gap           uint64     `json:"gap,omitempty"`     // published snapshots skipped since the previous journal entry
	Summary       bool       `json:"summary,omitempty"` // accumulated activity without a new repair decision
}

type HistoryQuery struct {
	Limit       int
	KitID       string
	SessionKey  string
	RepairID    string
	Fingerprint string
}

// Totals survives history retention. An unresolved observation represents a
// reported error whose recovery cannot be verified from evidence in a receipt.
// Intervention counts remain separate from these errors.
type Totals struct {
	Receipts         uint64            `json:"receipts"`
	Journaled        uint64            `json:"journaled"`    // event and summary rows written
	Coalesced        uint64            `json:"coalesced"`    // checkpoints combined with others on arrival
	SequenceGaps     uint64            `json:"sequenceGaps"` // published sequences absent from accepted checkpoints
	Dropped          uint64            `json:"dropped"`      // observations the bridge reports discarding
	RuleFailures     uint64            `json:"ruleFailures"`
	RetiredRecords   uint64            `json:"retiredRecords"`
	Summaries        uint64            `json:"summaries"`
	RetiredSummaries uint64            `json:"retiredSummaries"`
	Unresolved       map[string]uint64 `json:"unresolved"`
}

type checkpoint struct {
	Last            Record            `json:"last"`
	Seen            map[string]uint64 `json:"seen"`
	Order           uint64            `json:"order"`
	JournalAt       int64             `json:"journalAt"`
	PendingGap      uint64            `json:"pendingGap,omitempty"`
	PendingActivity bool              `json:"pendingActivity,omitempty"`
}

type storedKit struct {
	Builds []Build `json:"builds"`
	Refs   uint64  `json:"refs"`
}

type storedCatalog struct {
	Catalog *Catalog `json:"catalog"`
	Order   uint64   `json:"order"`
}

// Open migrates the database when its schema is recognized and records the
// current embedded catalog. An unsupported schema and lock contention leave
// the database available to the original application.
func Open(path string) (*Store, error) {
	catalog, err := Load()
	if err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{
		Timeout:  200 * time.Millisecond,
		OpenFile: openRegular,
	})
	if err != nil {
		return nil, storageError(err)
	}
	store := &Store{db: db}
	err = db.Update(func(tx *bolt.Tx) error {
		if err := migrate(tx); err != nil {
			return err
		}
		meta := tx.Bucket(metaBucket)
		namespace := meta.Get(namespaceKey)
		if len(namespace) != 16 {
			return ErrStorage
		}
		store.namespace = bytes.Clone(namespace)
		return saveCatalog(tx, catalog)
	})
	if err != nil {
		_ = db.Close()
		return nil, storageError(err)
	}
	return store, nil
}

func openRegular(name string, flag int, mode os.FileMode) (*os.File, error) {
	info, err := os.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		return nil, ErrStorage
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(name, flag, mode)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	directoryEntry, entryErr := os.Lstat(name)
	if statErr != nil || entryErr != nil || !directoryEntry.Mode().IsRegular() ||
		!info.Mode().IsRegular() || !os.SameFile(info, directoryEntry) {
		_ = file.Close()
		return nil, ErrStorage
	}
	return file, nil
}

func migrate(tx *bolt.Tx) error {
	meta := tx.Bucket(metaBucket)
	if meta != nil {
		if !bytes.Equal(meta.Get(schemaKey), numberKey(databaseSchema)) {
			return ErrSchema
		}
		for _, name := range databaseBuckets() {
			if tx.Bucket(name) == nil {
				return ErrStorage
			}
		}
		return nil
	}
	if key, _ := tx.Cursor().First(); key != nil {
		return ErrSchema
	}
	for _, name := range databaseBuckets() {
		if _, err := tx.CreateBucket(name); err != nil {
			return err
		}
	}
	meta = tx.Bucket(metaBucket)
	namespace := make([]byte, 16)
	if _, err := rand.Read(namespace); err != nil {
		return err
	}
	if err := meta.Put(namespaceKey, namespace); err != nil {
		return err
	}
	return meta.Put(schemaKey, numberKey(databaseSchema))
}

func databaseBuckets() [][]byte {
	return [][]byte{
		metaBucket, catalogBucket, ruleBucket, fingerprintBucket, kitBucket, buildBucket,
		sessionBucket, historyBucket, sequenceBucket, kitHistoryBucket,
	}
}

func (s *Store) Close() error {
	return storageError(s.db.Close())
}

func storageError(err error) error {
	switch {
	case err == nil, errors.Is(err, ErrSchema), errors.Is(err, ErrStale),
		errors.Is(err, ErrCatalog), errors.Is(err, ErrInvalid):
		return err
	case errors.Is(err, bolt.ErrTimeout):
		return ErrBusy
	default:
		// Storage errors may include an absolute path or library internals.
		return ErrStorage
	}
}

// Apply checks and records one checkpoint in the same database transaction.
// The binding is used for replay protection and is never written to the DB.
func (s *Store) Apply(catalog *Catalog, receipt Receipt) (ApplyResult, error) {
	if err := catalog.ValidateReceipt(receipt); err != nil {
		return ApplyResult{}, err
	}
	normalized, _ := canonicalKit(receipt.Kit)
	record := Record{
		SessionKey: digest(slices.Concat(s.namespace, []byte(receipt.Session))),
		Sequence:   receipt.Sequence, Generation: receipt.Generation, At: receipt.At,
		CatalogSHA256: receipt.CatalogSHA256, GameModule: receipt.GameModule, Role: receipt.Role,
		Verified: receipt.Verified, Decisions: slices.Clone(receipt.Decisions),
		Incidents: slices.Clone(receipt.Incidents), Dropped: receipt.Dropped,
	}
	slices.SortFunc(record.Decisions, compareDecisions)
	slices.SortFunc(record.Incidents, compareIncidents)
	if record.Verified {
		record.KitID = kitDigest(normalized)
	}

	result := ApplyResult{KitID: record.KitID}
	err := s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(catalogBucket).Get([]byte(catalog.Digest)) == nil {
			return ErrCatalog
		}
		sessions := tx.Bucket(sessionBucket)
		sessionKey := []byte(record.SessionKey)
		var previous checkpoint
		if err := readValue(sessions, sessionKey, &previous); err != nil {
			return err
		}
		if record.Sequence <= previous.Last.Sequence {
			result.Replay = true
			result.KitID = ""
			return nil
		}
		if staleCheckpoint(previous.Last, record) {
			return ErrStale
		}
		result.Gap = record.Sequence - previous.Last.Sequence - 1
		record.Gap = result.Gap
		meta := tx.Bucket(metaBucket)
		var totals Totals
		if err := readValue(meta, totalsKey, &totals); err != nil {
			return err
		}
		event := isJournalEvent(previous, record)
		if err := countChanges(&totals, &previous, record); err != nil {
			return err
		}
		recorded, err := journalCheckpoint(tx, &previous, record, normalized, event, &totals)
		if err != nil {
			return err
		}
		result.Recorded = recorded
		totals.Receipts++
		if !result.Recorded {
			totals.Coalesced++
		}
		order, err := sessions.NextSequence()
		if err != nil {
			return err
		}
		first := previous.Last.Sequence == 0
		previous.Last, previous.Order = record, order
		if err := putValue(sessions, sessionKey, previous); err != nil {
			return err
		}
		if first && countOver(sessions, sessionLimit) {
			if err := retireOldestSession(sessions); err != nil {
				return err
			}
		}
		return putValue(meta, totalsKey, totals)
	})
	if err != nil {
		return ApplyResult{}, storageError(err)
	}
	return result, nil
}

func compareDecisions(a, b Decision) int {
	return strings.Compare(a.ID, b.ID)
}

func compareIncidents(a, b Incident) int {
	return strings.Compare(a.Fingerprint, b.Fingerprint)
}

func staleCheckpoint(last, next Record) bool {
	if next.Generation < last.Generation || next.Dropped < last.Dropped {
		return true
	}
	if next.Generation != last.Generation {
		return false
	}
	if next.CatalogSHA256 != last.CatalogSHA256 || next.GameModule != last.GameModule ||
		next.KitID != last.KitID || next.Role != last.Role || next.Verified != last.Verified {
		return true
	}
	for _, decision := range next.Decisions {
		for _, previous := range last.Decisions {
			if previous.ID == decision.ID && (decision.Checks < previous.Checks ||
				decision.Interventions < previous.Interventions || decision.Errors < previous.Errors) {
				return true
			}
		}
	}
	return false
}

func countChanges(totals *Totals, previous *checkpoint, record Record) error {
	if previous.Seen == nil {
		previous.Seen = make(map[string]uint64)
	}
	if totals.Unresolved == nil {
		totals.Unresolved = make(map[string]uint64)
	}
	for _, incident := range record.Incidents {
		old := previous.Seen[incident.Fingerprint]
		if incident.Count < old {
			return ErrStale
		}
		totals.Unresolved[incident.Fingerprint] += incident.Count - old
		previous.Seen[incident.Fingerprint] = incident.Count
	}
	for _, decision := range record.Decisions {
		if decision.State == "failed" && !slices.ContainsFunc(previous.Last.Decisions, func(old Decision) bool {
			return old.ID == decision.ID && old.State == decision.State && old.Reason == decision.Reason
		}) {
			totals.RuleFailures++
		}
	}
	totals.SequenceGaps += record.Gap
	totals.Dropped += record.Dropped - previous.Last.Dropped
	return nil
}

func isJournalEvent(previous checkpoint, current Record) bool {
	last := previous.Last
	if last.Sequence == 0 || last.Generation != current.Generation ||
		(last.Dropped == 0 && current.Dropped != 0) || len(last.Decisions) != len(current.Decisions) {
		return true
	}
	for _, incident := range current.Incidents {
		if previous.Seen[incident.Fingerprint] == 0 {
			return true
		}
	}
	for i, next := range current.Decisions {
		old := last.Decisions[i]
		if old.ID != next.ID || old.Revision != next.Revision || old.State != next.State || old.Reason != next.Reason ||
			(old.Interventions == 0 && next.Interventions != 0) || (old.Errors == 0 && next.Errors != 0) {
			return true
		}
	}
	return false
}

func journalCheckpoint(tx *bolt.Tx, previous *checkpoint, record Record, builds []Build, event bool, totals *Totals) (bool, error) {
	last := previous.Last
	if last.Sequence != 0 && last.Generation != record.Generation && previous.PendingActivity && canJournalSummary(totals) {
		// Preserve the last old-scope counters before the bridge resets them.
		if err := closeScopeSummary(tx, previous, totals); err != nil {
			return false, err
		}
	}
	previous.PendingGap += record.Gap
	previous.PendingActivity = previous.PendingActivity || last.Dropped != record.Dropped ||
		!slices.Equal(last.Decisions, record.Decisions) || !slices.Equal(last.Incidents, record.Incidents)
	if !event && (!previous.PendingActivity || record.At-previous.JournalAt < checkpointPeriod || !canJournalSummary(totals)) {
		return false, nil
	}
	record.Gap, record.Summary = previous.PendingGap, !event
	if err := journalRecord(tx, record, builds, totals); err != nil {
		return false, err
	}
	previous.JournalAt = record.At
	previous.PendingActivity, previous.PendingGap = false, 0
	return true, nil
}

func closeScopeSummary(tx *bolt.Tx, previous *checkpoint, totals *Totals) error {
	old := previous.Last
	var kit storedKit
	if old.KitID != "" {
		if err := readValue(tx.Bucket(kitBucket), []byte(old.KitID), &kit); err != nil {
			return err
		}
		if kit.Refs == 0 {
			// The prior kit has already aged out of the journal.
			return nil
		}
	}
	old.Gap, old.Summary = previous.PendingGap, true
	if err := journalRecord(tx, old, kit.Builds, totals); err != nil {
		return err
	}
	previous.PendingActivity, previous.PendingGap = false, 0
	return nil
}

func canJournalSummary(totals *Totals) bool {
	return totals.Journaled-totals.RetiredRecords < journalLimit || totals.Summaries > totals.RetiredSummaries
}

func journalRecord(tx *bolt.Tx, record Record, normalized []Build, totals *Totals) error {
	history := tx.Bucket(historyBucket)
	order, err := history.NextSequence()
	if err != nil {
		return err
	}
	key := numberKey(order)
	if err := putValue(history, key, record); err != nil {
		return err
	}
	if err := tx.Bucket(sequenceBucket).Put(indexKey(record.SessionKey, record.Sequence), key); err != nil {
		return err
	}
	if record.KitID != "" {
		if err := addKit(tx, record.KitID, normalized); err != nil {
			return err
		}
		if err := tx.Bucket(kitHistoryBucket).Put(indexKey(record.KitID, order), key); err != nil {
			return err
		}
	}
	totals.Journaled++
	if record.Summary {
		totals.Summaries++
	}
	summaries := totals.Summaries - totals.RetiredSummaries
	if summaries > summaryLimit || totals.Journaled-totals.RetiredRecords > journalLimit {
		// A poll summary can never retire a decision or the first error.
		if err := retireOldestRecord(tx, summaries != 0); err != nil {
			return err
		}
		totals.RetiredRecords++
		if summaries != 0 {
			totals.RetiredSummaries++
		}
	}
	return nil
}

func retireOldestRecord(tx *bolt.Tx, summaryOnly bool) error {
	history := tx.Bucket(historyBucket)
	cursor := history.Cursor()
	for key, data := cursor.First(); key != nil; key, data = cursor.Next() {
		var record Record
		if len(key) != 8 || json.Unmarshal(data, &record) != nil {
			return ErrStorage
		}
		if !summaryOnly || record.Summary {
			return deleteRecord(tx, key, record)
		}
	}
	return ErrStorage
}

func deleteRecord(tx *bolt.Tx, key []byte, record Record) error {
	if err := tx.Bucket(sequenceBucket).Delete(indexKey(record.SessionKey, record.Sequence)); err != nil {
		return err
	}
	if record.KitID != "" {
		if err := tx.Bucket(kitHistoryBucket).Delete(indexKey(record.KitID, binary.BigEndian.Uint64(key))); err != nil {
			return err
		}
		if err := removeKitRef(tx, record.KitID); err != nil {
			return err
		}
	}
	return tx.Bucket(historyBucket).Delete(key)
}

func retireOldestSession(sessions *bolt.Bucket) error {
	var oldest []byte
	order := uint64(0)
	if err := sessions.ForEach(func(key, data []byte) error {
		var session checkpoint
		if err := json.Unmarshal(data, &session); err != nil || session.Order == 0 {
			return ErrStorage
		}
		if oldest == nil || session.Order < order {
			oldest = bytes.Clone(key)
			order = session.Order
		}
		return nil
	}); err != nil {
		return err
	}
	return sessions.Delete(oldest)
}

func readValue(bucket *bolt.Bucket, key []byte, value any) error {
	data := bucket.Get(key)
	if data != nil && json.Unmarshal(data, value) != nil {
		return ErrStorage
	}
	return nil
}

func putValue(bucket *bolt.Bucket, key []byte, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return bucket.Put(key, data)
}

func numberKey(n uint64) []byte {
	return binary.BigEndian.AppendUint64(nil, n)
}

func countOver(bucket *bolt.Bucket, limit int) bool {
	cursor := bucket.Cursor()
	count := 0
	for key, _ := cursor.First(); key != nil; key, _ = cursor.Next() {
		count++
		if count > limit {
			return true
		}
	}
	return false
}

func indexKey(prefix string, n uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte(prefix), n)
}
