package service

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const (
	profileVaultHistoryPath  = profileVaultPath + "/history"
	profileVaultRecordMagic  = "PSVH1\x00"
	profileVaultRecordPrefix = len(profileVaultRecordMagic) + 4
)

type openedVaultRecord struct {
	snapshot []byte
	history  profilevault.History
}

// Both parts of a record share the existing authenticated encryption and
// atomic rename. Existing files with only a snapshot remain readable.
func encodeVaultRecord(snapshot []byte, history *profilevault.History) ([]byte, error) {
	if len(history.Entries) == 0 && history.Discarded == 0 {
		return bytes.Clone(snapshot), nil
	}
	raw, err := history.Encode()
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	record := make([]byte, 0, profileVaultRecordPrefix+len(snapshot)+len(raw))
	record = append(record, profileVaultRecordMagic...)
	record = binary.BigEndian.AppendUint32(record, uint32(len(snapshot)))
	record = append(record, snapshot...)
	return append(record, raw...), nil
}

func decodeVaultRecord(plaintext []byte) (openedVaultRecord, error) {
	record := openedVaultRecord{snapshot: plaintext}
	if bytes.HasPrefix(plaintext, []byte(profileVaultRecordMagic)) {
		if len(plaintext) <= profileVaultRecordPrefix {
			return openedVaultRecord{}, errProfileVaultRecord
		}
		length := int(binary.BigEndian.Uint32(plaintext[len(profileVaultRecordMagic):profileVaultRecordPrefix]))
		if length <= 0 || length > profilevault.MaxBytes || length >= len(plaintext)-profileVaultRecordPrefix {
			return openedVaultRecord{}, errProfileVaultRecord
		}
		start := profileVaultRecordPrefix
		end := start + length
		raw := plaintext[end:]
		if len(raw) > profilevault.MaxHistoryBytes || json.Unmarshal(raw, &record.history) != nil ||
			record.history.Entries == nil || len(record.history.Entries) > profilevault.MaxHistoryEntries {
			return openedVaultRecord{}, errProfileVaultRecord
		}
		record.snapshot = plaintext[start:end:end]
		clear(plaintext[:start])
		clear(raw)
	}
	if profilevault.Validate(record.snapshot) != nil {
		return openedVaultRecord{}, errProfileVaultRecord
	}
	return record, nil
}

func (v *profileVaultStore) ownerHistory(w http.ResponseWriter, r *http.Request) {
	if v.aead == nil {
		v.reject(w, http.StatusServiceUnavailable)
		return
	}
	digest, valid := packExchangeDigest(r.Header.Values("Authorization"))
	if !valid {
		v.reject(w, http.StatusNotFound)
		return
	}
	ref := hex.EncodeToString(digest[:])
	w.Header().Set(profileVaultRefHeader, ref)
	v.getHistory(w, r, ref, false)
}

func (v *profileVaultStore) supportHistory(w http.ResponseWriter, r *http.Request) {
	if v.aead == nil {
		v.reject(w, http.StatusServiceUnavailable)
		return
	}
	ref := r.PathValue("ref")
	if !profileVaultReference.MatchString(ref) {
		v.reject(w, http.StatusNotFound)
		return
	}
	v.getHistory(w, r, ref, true)
}

func (v *profileVaultStore) getHistory(w http.ResponseWriter, r *http.Request, ref string, support bool) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		v.reject(w, http.StatusBadRequest)
		return
	}
	select {
	case v.inflight <- struct{}{}:
		defer func() { <-v.inflight }()
	default:
		v.reject(w, http.StatusTooManyRequests)
		return
	}
	now := time.Now()
	if !v.allow(r.RemoteAddr, now) {
		v.reject(w, http.StatusTooManyRequests)
		return
	}
	record, status := v.readRecord(ref, support, true, now)
	if status != http.StatusOK {
		v.reject(w, status)
		return
	}
	clear(record.snapshot)
	raw, err := record.history.Encode()
	if err != nil {
		v.reject(w, http.StatusServiceUnavailable)
		return
	}
	defer clear(raw)
	if support {
		log.Print("event=profile_vault_history_read outcome=authorized")
	}
	w.Header().Set("Content-Type", profileVaultType)
	if _, err := w.Write(raw); err != nil {
		v.mu.Lock()
		v.stats.FailedWrites++
		v.mu.Unlock()
	}
}
