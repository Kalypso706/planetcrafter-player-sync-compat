package desktop

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

const r2PlanetCrafterGame = "ThePlanetCrafter"

type r2ProfileState struct {
	Game, Profile, DataDir string
}

type r2ProfileStateCacheEntry struct {
	stamp r2DBStamp
	state r2ProfileState
}

var r2ProfileStateCache = struct {
	sync.Mutex
	entries map[string]r2ProfileStateCacheEntry
}{entries: make(map[string]r2ProfileStateCacheEntry)}

func readR2ProfileState(ctx context.Context, location string) (r2ProfileState, error) {
	dir, err := openVortexAbsoluteDirectory(location)
	if err != nil {
		return r2ProfileState{}, err
	}
	defer dir.Close()
	stamp, err := readR2DBStamp(dir)
	if err != nil {
		return r2ProfileState{}, err
	}
	r2ProfileStateCache.Lock()
	cached, exists := r2ProfileStateCache.entries[location]
	r2ProfileStateCache.Unlock()
	if exists && stamp.equal(cached.stamp) {
		return cached.state, ctx.Err()
	}
	got, err := r2ReadIDBSettings(ctx, dir, stamp)
	if err != nil {
		return r2ProfileState{}, err
	}
	after, err := readR2DBStamp(dir)
	if err != nil || !stamp.equal(after) {
		return r2ProfileState{}, errR2SelectionMoving
	}
	reopened, err := openVortexAbsoluteDirectory(location)
	if err != nil {
		return r2ProfileState{}, errR2SelectionMoving
	}
	defer reopened.Close()
	a, err1 := dir.Stat(".")
	b, err2 := reopened.Stat(".")
	if err1 != nil || err2 != nil || !os.SameFile(a, b) || ctx.Err() != nil {
		return r2ProfileState{}, errR2SelectionMoving
	}
	r2ProfileStateCache.Lock()
	if len(r2ProfileStateCache.entries) >= 4 {
		clear(r2ProfileStateCache.entries)
	}
	r2ProfileStateCache.entries[location] = r2ProfileStateCacheEntry{stamp, got}
	r2ProfileStateCache.Unlock()
	return got, nil
}

func r2DecodeUTF16(data []byte, order binary.ByteOrder) (string, bool) {
	if len(data)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = order.Uint16(data[i*2:])
	}
	for i := 0; i < len(units); i++ {
		if units[i] >= 0xd800 && units[i] <= 0xdbff {
			i++
			if i == len(units) || units[i] < 0xdc00 || units[i] > 0xdfff {
				return "", false
			}
		} else if units[i] >= 0xdc00 && units[i] <= 0xdfff {
			return "", false
		}
	}
	return string(utf16.Decode(units)), true
}

func r2ReadIDBString(b *r2DBBytes) (string, bool) {
	n, ok := b.number()
	if !ok || n > 2048 || n*2 > uint64(len(*b)) {
		return "", false
	}
	return r2DecodeUTF16(b.take(n*2), binary.BigEndian)
}

func r2IDBSettingsName(key []byte) (origin string, ok bool) {
	p, tail, parsed := r2SplitIDBKey(key)
	if !parsed || p != (r2IDBPrefix{}) || len(tail) < 3 || tail[0] != 201 {
		return "", false
	}
	rest := r2DBBytes(tail[1:])
	origin, ok = r2ReadIDBString(&rest)
	name, named := r2ReadIDBString(&rest)
	return origin, ok && named && name == "settings" && len(rest) == 0
}

func r2IDBStoreMetadata(key []byte, db uint64) (store uint64, field byte, ok bool) {
	p, tail, parsed := r2SplitIDBKey(key)
	if !parsed || p != (r2IDBPrefix{db: db}) || len(tail) < 3 || tail[0] != 50 {
		return 0, 0, false
	}
	rest := r2DBBytes(tail[1:])
	store, ok = rest.number()
	if !ok || store == 0 || len(rest) != 1 {
		return 0, 0, false
	}
	return store, rest[0], true
}

func r2UnpackIDBInt(data []byte) (uint64, bool) {
	if len(data) < 1 || len(data) > 8 {
		return 0, false
	}
	var n uint64
	for i, v := range data {
		n |= uint64(v) << (8 * i)
	}
	return n, n < 1<<63
}

func r2ReadIDBSettings(ctx context.Context, dir *os.Root, stamp r2DBStamp) (r2ProfileState, error) {
	manifest := r2DBManifest{tables: make(map[uint64]r2DBTable)}
	if err := r2ReadDBJournal(ctx, dir, stamp, stamp.current, r2DBMaxManifest, manifest.apply); err != nil {
		return r2ProfileState{}, r2IDBStageError("database manifest", err)
	}
	// A fresh or reused manifest can record log number zero. As with
	// LevelDB's recovery path, any later numbered log belongs to the read
	// view. The zero field itself must still be present in the manifest.
	if !manifest.hasLog || !manifest.hasNext || !manifest.hasSeq || !manifest.comparator {
		detail := fmt.Sprintf("database manifest fields (log=%t, next=%t, sequence=%t, comparator=%t)",
			manifest.hasLog, manifest.hasNext, manifest.hasSeq, manifest.comparator)
		return r2ProfileState{}, r2IDBStageError(detail, errR2SelectionDB)
	}
	dbList, err := r2ReadDBRows(ctx, dir, stamp, manifest, []r2IDBPrefix{{}}, func(key []byte) bool {
		_, ok := r2IDBSettingsName(key)
		return ok
	})
	if err != nil {
		return r2ProfileState{}, r2IDBStageError("database name lookup", err)
	}
	var db uint64
	for _, row := range dbList {
		if row.deleted {
			continue
		}
		id, ok := r2UnpackIDBInt(row.data)
		if !ok || id == 0 || db != 0 {
			return r2ProfileState{}, r2IDBStageError("settings database identity", errR2SelectionDB)
		}
		db = id
	}
	if db == 0 {
		return r2ProfileState{}, r2IDBStageError("settings database absent", errR2SelectionDB)
	}
	stores, err := r2ReadDBRows(ctx, dir, stamp, manifest, []r2IDBPrefix{{db: db}}, func(key []byte) bool {
		_, field, ok := r2IDBStoreMetadata(key, db)
		return ok && (field == 0 || field == 1)
	})
	if err != nil {
		return r2ProfileState{}, r2IDBStageError("object store lookup", err)
	}
	var globalStore, gameStore uint64
	keyPaths := make(map[uint64][]byte)
	for key, row := range stores {
		if row.deleted {
			continue
		}
		id, field, _ := r2IDBStoreMetadata([]byte(key), db)
		if field == 1 {
			keyPaths[id] = row.data
			continue
		}
		name, ok := r2DecodeUTF16(row.data, binary.BigEndian)
		if !ok {
			return r2ProfileState{}, r2IDBStageError("settings object store name", errR2SelectionDB)
		}
		switch name {
		case "value":
			if globalStore != 0 {
				return r2ProfileState{}, r2IDBStageError("ambiguous global settings object store", errR2SelectionDB)
			}
			globalStore = id
		case "games":
			if gameStore != 0 {
				return r2ProfileState{}, r2IDBStageError("ambiguous game settings object store", errR2SelectionDB)
			}
			gameStore = id
		}
	}
	if globalStore == 0 || gameStore == 0 || !r2IDBHasKeyPath(keyPaths[globalStore], "id") ||
		!r2IDBHasKeyPath(keyPaths[gameStore], "identifier") {
		return r2ProfileState{}, r2IDBStageError("settings object store schema", errR2SelectionDB)
	}
	globalPrefix := r2IDBPrefix{db, globalStore, 1}
	gamePrefix := r2IDBPrefix{db, gameStore, 1}
	isGlobal := func(key []byte) bool {
		return len(key) == 9 && key[0] == 3 && binary.LittleEndian.Uint64(key[1:]) == math.Float64bits(1)
	}
	isGame := func(key []byte) bool {
		if len(key) < 2 || key[0] != 1 {
			return false
		}
		rest := r2DBBytes(key[1:])
		got, ok := r2ReadIDBString(&rest)
		return ok && got == r2PlanetCrafterGame && len(rest) == 0
	}
	rows, err := r2ReadDBRows(ctx, dir, stamp, manifest, []r2IDBPrefix{globalPrefix, gamePrefix}, func(key []byte) bool {
		p, tail, ok := r2SplitIDBKey(key)
		return ok && (p == globalPrefix && isGlobal(tail) || p == gamePrefix && isGame(tail))
	})
	if err != nil {
		return r2ProfileState{}, r2IDBStageError("settings record lookup", err)
	}
	var global, game []byte
	for key, row := range rows {
		if row.deleted {
			continue
		}
		prefix, _, _ := r2SplitIDBKey([]byte(key))
		if prefix == globalPrefix {
			if global != nil {
				return r2ProfileState{}, r2IDBStageError("ambiguous global settings entry", errR2SelectionDB)
			}
			global = row.data
		} else {
			if game != nil {
				return r2ProfileState{}, r2IDBStageError("ambiguous game settings entry", errR2SelectionDB)
			}
			game = row.data
		}
	}
	state, err := r2DecodeSelectionRows(global, game)
	return state, r2IDBStageError("settings record decoding", err)
}

func r2IDBStageError(stage string, err error) error {
	if errors.Is(err, errR2SelectionDB) {
		return fmt.Errorf("%s: %w", stage, err)
	}
	return err
}

func r2IDBHasKeyPath(data []byte, expected string) bool {
	if !bytes.HasPrefix(data, []byte{0, 0, 1}) {
		return false
	}
	b := r2DBBytes(data[3:])
	value, ok := r2ReadIDBString(&b)
	return ok && len(b) == 0 && value == expected
}

// Decode only the flat structured-clone objects and scalar fields used by the
// two reviewed Dexie settings rows. Do not deserialize general objects, blobs,
// or arbitrary JavaScript. Only the allowlisted settings are returned.
func r2ParseV8Settings(data r2DBBytes, global bool) (string, error) {
	if _, ok := data.number(); !ok || len(data) < 4 || data[0] != 0xff {
		return "", errR2SelectionDB
	}
	data = data[1:]
	blink, ok := data.number()
	if !ok || blink < 16 || blink > 21 {
		return "", errR2SelectionDB
	}
	if blink >= 21 {
		trailer := data.take(13)
		if trailer == nil || trailer[0] != 0xfe || !bytes.Equal(trailer[1:], make([]byte, 12)) {
			return "", errR2SelectionDB
		}
	}
	if len(data) == 0 || data[0] != 0xff {
		return "", errR2SelectionDB
	}
	data = data[1:]
	version, ok := data.number()
	if !ok || version < 13 || version > 16 || !r2SkipPadding(&data, 'o') {
		return "", errR2SelectionDB
	}
	fields := make(map[string]bool)
	var settings, identifier string
	var idOK bool
	for len(data) != 0 {
		if r2SkipPadding(&data, '{') {
			count, ok := data.number()
			if !ok || count != uint64(len(fields)) || len(data) != 0 || !fields["settings"] ||
				global && !idOK || !global && identifier != r2PlanetCrafterGame {
				return "", errR2SelectionDB
			}
			return settings, nil
		}
		name, ok := r2V8String(&data)
		if !ok || len(name) > 32 || fields[name] || len(fields) >= 2 {
			return "", errR2SelectionDB
		}
		fields[name] = true
		switch name {
		case "settings":
			settings, ok = r2V8String(&data)
		case "identifier":
			identifier, ok = r2V8String(&data)
		case "id":
			if r2SkipPadding(&data, 'I') {
				num, valid := data.number()
				idOK = valid && num == 2
			} else if r2SkipPadding(&data, 'U') {
				num, valid := data.number()
				idOK = valid && num == 1
			} else if r2SkipPadding(&data, 'N') {
				num := data.take(8)
				idOK = num != nil && binary.LittleEndian.Uint64(num) == math.Float64bits(1)
			}
			ok = global && idOK
		default:
			ok = false
		}
		if !ok {
			return "", errR2SelectionDB
		}
	}
	return "", errR2SelectionDB
}

func r2SkipPadding(data *r2DBBytes, tag byte) bool {
	for len(*data) != 0 && (*data)[0] == 0 {
		*data = (*data)[1:]
	}
	if len(*data) == 0 || (*data)[0] != tag {
		return false
	}
	*data = (*data)[1:]
	return true
}

func r2V8String(data *r2DBBytes) (string, bool) {
	var tag byte
	for _, choice := range []byte{'"', 'S', 'c'} {
		if r2SkipPadding(data, choice) {
			tag = choice
			break
		}
	}
	if tag == 0 {
		return "", false
	}
	length, ok := data.number()
	if !ok || length > r2DBMaxEntry || length > uint64(len(*data)) {
		return "", false
	}
	chunk := data.take(length)
	switch tag {
	case '"':
		return r2Latin1(chunk), true
	case 'S':
		return string(chunk), utf8.Valid(chunk)
	default:
		return r2DecodeUTF16(chunk, binary.LittleEndian)
	}
}

func r2Latin1(raw []byte) string {
	if bytes.IndexFunc(raw, func(r rune) bool { return r >= 0x80 }) < 0 {
		return string(raw)
	}
	runes := make([]rune, len(raw))
	for i, b := range raw {
		runes[i] = rune(b)
	}
	return string(runes)
}

func r2DecodeSelectionRows(global, game []byte) (r2ProfileState, error) {
	g, err := r2ParseV8Settings(global, true)
	if err != nil {
		return r2ProfileState{}, err
	}
	var globalSettings struct {
		DataDir *string `json:"dataDirectory"`
		Game    *string `json:"lastSelectedGame"`
	}
	if err := json.Unmarshal([]byte(g), &globalSettings); err != nil ||
		globalSettings.DataDir == nil || globalSettings.Game == nil {
		return r2ProfileState{}, errR2SelectionDB
	}
	state := r2ProfileState{DataDir: *globalSettings.DataDir, Game: *globalSettings.Game}
	if len(state.Game) > 128 || len(state.DataDir) > 4096 ||
		state.DataDir != "" && (!filepath.IsAbs(state.DataDir) || !safeSteamLaunchArgument(state.DataDir)) {
		return r2ProfileState{}, errR2SelectionDB
	}
	if game == nil {
		return state, nil
	}
	p, err := r2ParseV8Settings(game, false)
	if err != nil {
		return r2ProfileState{}, err
	}
	var gameSettings struct {
		Version int     `json:"version"`
		Profile *string `json:"lastSelectedProfile"`
	}
	if err := json.Unmarshal([]byte(p), &gameSettings); err != nil ||
		gameSettings.Version != 2 || gameSettings.Profile == nil {
		return r2ProfileState{}, errR2SelectionDB
	}
	state.Profile = *gameSettings.Profile
	return state, nil
}
