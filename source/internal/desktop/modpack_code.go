package desktop

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
)

const (
	modpackPrefix     = "PCSMP1."
	modpackMaxCode    = 48 << 10
	modpackMaxJSON    = 64 << 10
	modpackMaxEntries = 256
)

var (
	modpackIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,95}$`)
	modpackVersionPattern = regexp.MustCompile(`^[0-9][A-Za-z0-9._+-]{0,31}$`)
	modpackSHA256Pattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	modpackPayloadPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

type modpackRecord struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type modpackEntry struct {
	ID              string `json:"id"`
	Version         string `json:"version"`
	SHA256          string `json:"sha256"`
	Status          string `json:"status"`
	InstalledSHA256 string `json:"installed_sha256"`
	Source          string `json:"source"`
	ReleaseURL      string `json:"release_url"`
	ManagerURL      string `json:"manager_url"`
}

type modpackPlan struct {
	Entries  []modpackEntry `json:"entries"`
	Warnings []string       `json:"warnings"`
}

func modpackID(dll string) string {
	if len(dll) <= len(".dll") || !strings.EqualFold(dll[len(dll)-len(".dll"):], ".dll") {
		return ""
	}
	id := dll[:len(dll)-len(".dll")]
	if !modpackIDPattern.MatchString(id) || strings.TrimRight(id, " .") != id {
		return ""
	}
	id = strings.ToLower(id)
	stem, _, _ := strings.Cut(id, ".")
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "con", "prn", "aux", "nul":
		return ""
	}
	if len(stem) == 4 && stem[3] >= '0' && stem[3] <= '9' &&
		(strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt")) {
		return ""
	}
	return id
}

func validateModpackRecords(records []modpackRecord) error {
	if len(records) == 0 || len(records) > modpackMaxEntries {
		return errors.New("the modpack code must contain between 1 and 256 entries")
	}
	for i, row := range records {
		if row.ID == "" || row.ID != modpackID(row.ID+".dll") ||
			(row.Version != "" && !modpackVersionPattern.MatchString(row.Version)) ||
			!modpackSHA256Pattern.MatchString(row.SHA256) {
			return errors.New("a modpack entry has an invalid ID, version or checksum")
		}
		if i > 0 && row.ID <= records[i-1].ID {
			return errors.New("modpack entry IDs must be unique and sorted")
		}
	}
	return nil
}

func encodeModpackCode(records []modpackRecord) (string, error) {
	if err := validateModpackRecords(records); err != nil {
		return "", err
	}
	return encodeModpackEnvelope(modpackPrefix, records)
}

func encodeModpackEnvelope(prefix string, records any) (string, error) {
	raw, err := json.Marshal(records)
	if err != nil || len(raw) > modpackMaxJSON {
		return "", errors.New("the modpack entries could not be encoded within the size limit")
	}
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	_, writeErr := w.Write(raw)
	if err := w.Close(); writeErr != nil || err != nil {
		return "", errors.New("the modpack entries could not be compressed")
	}
	code := prefix + base64.RawURLEncoding.EncodeToString(compressed.Bytes())
	if len(code) > modpackMaxCode {
		return "", errors.New("the modpack code exceeds its size limit")
	}
	return code, nil
}

func decodeModpackCode(code string) ([]modpackRecord, error) {
	raw, err := decodeModpackEnvelope(code, modpackPrefix)
	if err != nil {
		return nil, err
	}
	return parseModpackRecords(raw)
}

func decodeModpackEnvelope(code, prefix string) ([]byte, error) {
	if len(code) > modpackMaxCode {
		return nil, errors.New("the modpack code exceeds its size limit")
	}
	payload, found := strings.CutPrefix(strings.TrimSpace(code), prefix)
	if !found || !modpackPayloadPattern.MatchString(payload) {
		return nil, errors.New("enter a Player Sync code that starts with " + prefix)
	}
	compressed, err := base64.RawURLEncoding.Strict().DecodeString(payload)
	if err != nil {
		return nil, errors.New("the modpack code is not valid base64url")
	}
	source := bytes.NewReader(compressed)
	r, err := gzip.NewReader(source)
	if err != nil {
		return nil, errors.New("the modpack code could not be decompressed")
	}
	defer r.Close()
	r.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(r, modpackMaxJSON+1))
	if err != nil || len(raw) > modpackMaxJSON || source.Len() != 0 {
		return nil, errors.New("the modpack code is damaged or exceeds its decompressed size limit")
	}
	return raw, nil
}

func parseModpackRecords(raw []byte) ([]modpackRecord, error) {
	records, err := parseModpackList(raw, parseModpackRecord)
	if err == nil {
		err = validateModpackRecords(records)
	}
	if err != nil {
		return nil, err
	}
	return records, nil
}

func parseModpackList[T any](raw []byte, parseRecord func(*json.Decoder) (T, error)) ([]T, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('[') {
		return nil, errors.New("the modpack code must contain an entry list")
	}
	var records []T
	for decoder.More() {
		if len(records) >= modpackMaxEntries {
			return nil, errors.New("the modpack code exceeds its entry count limit")
		}
		record, err := parseRecord(decoder)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if tok, err := decoder.Token(); err != nil || tok != json.Delim(']') {
		return nil, errors.New("the modpack entry list is incomplete")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the modpack code contains data after its entry list")
	}
	return records, nil
}

func parseModpackRecord(decoder *json.Decoder) (modpackRecord, error) {
	values, err := parseModpackFields(decoder, "id", "version", "sha256")
	if err != nil {
		return modpackRecord{}, err
	}
	return modpackRecord{ID: values["id"], Version: values["version"], SHA256: values["sha256"]}, nil
}

func parseModpackFields(decoder *json.Decoder, fields ...string) (map[string]string, error) {
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("the modpack entry must be a JSON object")
	}
	values := make(map[string]string, len(fields))
	for decoder.More() {
		tok, err := decoder.Token()
		key, ok := tok.(string)
		if err != nil || !ok || !slices.Contains(fields, key) {
			return nil, errors.New("the modpack entry contains an unsupported field")
		}
		if _, exists := values[key]; exists {
			return nil, errors.New("the modpack entry contains a duplicate field")
		}
		tok, err = decoder.Token()
		value, ok := tok.(string)
		if err != nil || !ok {
			return nil, errors.New("the modpack entry fields must be strings")
		}
		values[key] = value
	}
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('}') || len(values) != len(fields) {
		return nil, errors.New("the modpack entry is incomplete")
	}
	return values, nil
}
