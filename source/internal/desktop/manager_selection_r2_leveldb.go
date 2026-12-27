package desktop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/golang/snappy"
	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/util"
)

// This reader opens ordinary files, always read-only. It does not start
// LevelDB, create a snapshot on disk, take the manager's lock, or follow
// symlinks. It reads one stable manifest and its serving WAL and tables.
// Format references: LevelDB doc/log_format.md, doc/table_format.md and
// db/version_edit.cc, and Chromium indexed_db/docs/leveldb_coding_scheme.md.
const (
	r2DBMaxFiles      = 2048
	r2DBMaxManifest   = 4 << 20
	r2DBMaxJournal    = 16 << 20
	r2DBMaxRecord     = 8 << 20
	r2DBMaxTable      = 32 << 20
	r2DBMaxTableReads = 128 << 20
	r2DBMaxBlock      = 16 << 20
	r2DBMaxEntry      = 128 << 10
)

var (
	errR2SelectionDB     = errors.New("The manager selection database is incomplete or uses an unsupported format.")
	errR2SelectionMoving = errors.New("The manager is still saving its selected profile. Try again in a moment.")
	r2DBManifestName     = regexp.MustCompile("^MANIFEST-[0-9]{6,18}$")
	r2DBDataName         = regexp.MustCompile("^[0-9]{6,18}\\.(log|ldb|sst)$")
)

type r2DBStamp struct {
	current string
	files   map[string]fs.FileInfo
}

func (s r2DBStamp) equal(other r2DBStamp) bool {
	return s.current == other.current && maps.EqualFunc(s.files, other.files, r2DBSameFile)
}

func r2DBSameFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func r2DBOpen(dir *os.Root, name string, maximum int64) (*os.File, fs.FileInfo, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || bridgeReparse(before) || before.Size() < 0 || before.Size() > maximum {
		return nil, nil, errR2SelectionDB
	}
	file, err := dir.Open(name)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil || !r2DBSameFile(before, after) {
		file.Close()
		return nil, nil, errR2SelectionMoving
	}
	return file, after, nil
}

func readR2DBStamp(dir *os.Root) (r2DBStamp, error) {
	file, currentInfo, err := r2DBOpen(dir, "CURRENT", 64)
	if err != nil {
		return r2DBStamp{}, r2IDBStageError("database CURRENT file", err)
	}
	current, err := io.ReadAll(io.LimitReader(file, 65))
	file.Close()
	manifest, newline := strings.CutSuffix(string(current), "\n")
	manifest = strings.TrimSuffix(manifest, "\r")
	if err != nil || !newline || !r2DBManifestName.MatchString(manifest) {
		return r2DBStamp{}, r2IDBStageError("database CURRENT record", errR2SelectionDB)
	}
	stamp := r2DBStamp{current: manifest, files: map[string]fs.FileInfo{"CURRENT": currentInfo}}
	manifestInfo, err := dir.Lstat(manifest)
	if err != nil {
		return r2DBStamp{}, err
	}
	stamp.files[manifest] = manifestInfo
	base, err := dir.Open(".")
	if err != nil {
		return r2DBStamp{}, err
	}
	defer base.Close()
	entries, err := base.ReadDir(r2DBMaxFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > r2DBMaxFiles {
		return r2DBStamp{}, r2IDBStageError("database directory bounds", errR2SelectionDB)
	}
	for _, entry := range entries {
		if !r2DBDataName.MatchString(entry.Name()) {
			continue
		}
		info, err := dir.Lstat(entry.Name())
		if err != nil {
			return r2DBStamp{}, err
		}
		if !info.Mode().IsRegular() || bridgeReparse(info) {
			return r2DBStamp{}, r2IDBStageError("database directory entry", errR2SelectionDB)
		}
		stamp.files[entry.Name()] = info
	}
	return stamp, nil
}

type r2DBBytes []byte

func (b *r2DBBytes) take(n uint64) []byte {
	if n > uint64(len(*b)) {
		*b = nil
		return nil
	}
	out := (*b)[:n]
	*b = (*b)[n:]
	return out
}

func (b *r2DBBytes) number() (uint64, bool) {
	v, n := binary.Uvarint(*b)
	if n <= 0 {
		return 0, false
	}
	*b = (*b)[n:]
	return v, true
}

func (b *r2DBBytes) field() ([]byte, bool) {
	n, ok := b.number()
	if !ok || n > uint64(len(*b)) {
		return nil, false
	}
	return b.take(n), true
}

// Chromium sorts its keys first on this numerical prefix. Using only this
// prefix to skip tables is conservative. We never binary search on the
// rest of the key with a comparator of our own.
type r2IDBPrefix struct{ db, store, index uint64 }

func r2SplitIDBKey(key []byte) (r2IDBPrefix, []byte, bool) {
	if len(key) < 4 {
		return r2IDBPrefix{}, nil, false
	}
	b := r2DBBytes(key[1:])
	lens := []uint64{uint64(key[0]>>5) + 1, uint64((key[0]>>2)&7) + 1, uint64(key[0]&3) + 1}
	var p [3]uint64
	for i, n := range lens {
		d := b.take(n)
		if d == nil {
			return r2IDBPrefix{}, nil, false
		}
		for j, x := range d {
			p[i] |= uint64(x) << (8 * j)
		}
	}
	return r2IDBPrefix{p[0], p[1], p[2]}, b, true
}

func (p r2IDBPrefix) compare(q r2IDBPrefix) int {
	if p.db != q.db {
		return cmp.Compare(p.db, q.db)
	}
	if p.store != q.store {
		return cmp.Compare(p.store, q.store)
	}
	return cmp.Compare(p.index, q.index)
}

type r2DBTable struct {
	size        int64
	first, last r2IDBPrefix
}

type r2DBManifest struct {
	log, prev, seq          uint64
	comparator              bool
	hasLog, hasNext, hasSeq bool
	tables                  map[uint64]r2DBTable
}

func (m *r2DBManifest) apply(record r2DBBytes) error {
	for len(record) != 0 {
		tag, ok := record.number()
		if !ok {
			return errR2SelectionDB
		}
		switch tag {
		case 1:
			comparator, ok := record.field()
			if !ok || !bytes.Equal(comparator, []byte("idb_cmp1")) {
				return errR2SelectionDB
			}
			m.comparator = true
		case 2, 3, 4, 9:
			n, ok := record.number()
			if !ok {
				return errR2SelectionDB
			}
			switch tag {
			case 2:
				m.log = n
				m.hasLog = true
			case 3:
				m.hasNext = n != 0
			case 4:
				if n >= 1<<56 || n < m.seq {
					return errR2SelectionDB
				}
				m.seq = n
				m.hasSeq = true
			case 9:
				m.prev = n
			}
		case 5, 6, 7:
			level, ok := record.number()
			if !ok || level > 6 {
				return errR2SelectionDB
			}
			if tag == 5 {
				if _, ok := record.field(); !ok {
					return errR2SelectionDB
				}
				continue
			}
			num, ok := record.number()
			if !ok || num == 0 {
				return errR2SelectionDB
			}
			if tag == 6 {
				delete(m.tables, num)
				continue
			}
			size, sized := record.number()
			first, hasFirst := record.field()
			last, hasLast := record.field()
			if !sized || size < 48 || !hasFirst || !hasLast || len(first) < 12 || len(last) < 12 {
				return errR2SelectionDB
			}
			p, _, ok1 := r2SplitIDBKey(first[:len(first)-8])
			q, _, ok2 := r2SplitIDBKey(last[:len(last)-8])
			if !ok1 || !ok2 || p.compare(q) > 0 || size > 1<<62 || len(m.tables) >= r2DBMaxFiles {
				return errR2SelectionDB
			}
			m.tables[num] = r2DBTable{int64(size), p, q}
		default:
			return errR2SelectionDB
		}
	}
	return nil
}

type r2DBDroppedRecord struct{ dropped bool }

func (d *r2DBDroppedRecord) Drop(error) { d.dropped = true }

func r2ReadDBJournal(ctx context.Context, dir *os.Root, stamp r2DBStamp, name string, limit int64, apply func(r2DBBytes) error) error {
	file, info, err := r2DBOpen(dir, name, limit)
	if err != nil {
		return err
	}
	defer file.Close()
	if expected := stamp.files[name]; expected == nil || !r2DBSameFile(info, expected) {
		return errR2SelectionMoving
	}
	var dropped r2DBDroppedRecord
	reader := journal.NewReader(io.NewSectionReader(file, 0, info.Size()), &dropped, true, true)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := reader.Next()
		if dropped.dropped {
			return errR2SelectionDB
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errR2SelectionDB
		}
		b, err := io.ReadAll(io.LimitReader(chunk, r2DBMaxRecord+1))
		if err != nil || len(b) > r2DBMaxRecord {
			return errR2SelectionDB
		}
		if err := apply(b); err != nil {
			return err
		}
	}
}

type r2DBRecord struct {
	sequence uint64
	deleted  bool
	data     []byte
}

type r2DBScan func(key []byte, record r2DBRecord) error

func r2ScanDBWriteBatch(record r2DBBytes, visit r2DBScan) error {
	header := record.take(12)
	if header == nil {
		return errR2SelectionDB
	}
	seq := binary.LittleEndian.Uint64(header)
	count := binary.LittleEndian.Uint32(header[8:])
	if count > 1<<19 || seq >= 1<<56 || seq+uint64(count) >= 1<<56 {
		return errR2SelectionDB
	}
	for i := uint32(0); i < count; i++ {
		code := record.take(1)
		key, ok := record.field()
		if code == nil || !ok || code[0] > 1 || len(key) < 4 {
			return errR2SelectionDB
		}
		var data []byte
		if code[0] == 1 {
			data, ok = record.field()
			if !ok {
				return errR2SelectionDB
			}
		}
		if err := visit(key, r2DBRecord{seq + uint64(i), code[0] == 0, data}); err != nil {
			return err
		}
	}
	if len(record) != 0 {
		return errR2SelectionDB
	}
	return nil
}

type r2DBBlock struct{ offset, size uint64 }

func r2DecodeBlockHandle(b *r2DBBytes, fileLimit uint64) (r2DBBlock, bool) {
	offset, a := b.number()
	size, c := b.number()
	ok := a && c && size > 0 && size <= r2DBMaxBlock && offset <= fileLimit &&
		fileLimit-offset >= 5 && size <= fileLimit-offset-5
	return r2DBBlock{offset, size}, ok
}

func (h r2DBBlock) read(file *os.File) ([]byte, error) {
	block := make([]byte, int(h.size)+5)
	if _, err := file.ReadAt(block, int64(h.offset)); err != nil {
		return nil, err
	}
	if util.NewCRC(block[:len(block)-4]).Value() != binary.LittleEndian.Uint32(block[len(block)-4:]) {
		return nil, errR2SelectionDB
	}
	data := block[:h.size]
	switch block[h.size] {
	case 0:
		return data, nil
	case 1:
		size, err := snappy.DecodedLen(data)
		if err != nil || size > r2DBMaxBlock {
			return nil, errR2SelectionDB
		}
		return snappy.Decode(nil, data)
	default:
		return nil, errR2SelectionDB
	}
}

func r2ScanBlock(block []byte, visit func(key, value []byte) error) error {
	if len(block) < 8 {
		return errR2SelectionDB
	}
	n := uint64(binary.LittleEndian.Uint32(block[len(block)-4:]))
	if n == 0 || n*4+4 > uint64(len(block)) {
		return errR2SelectionDB
	}
	end := len(block) - int(n*4) - 4
	restarts := block[end : len(block)-4]
	entries := r2DBBytes(block[:end])
	var key []byte
	for offset := 0; len(entries) > 0; offset = end - len(entries) {
		shared, a := entries.number()
		length, b := entries.number()
		size, c := entries.number()
		if !a || !b || !c || shared > uint64(len(key)) || length > r2DBMaxEntry ||
			shared+length > r2DBMaxEntry || length+size < size || length+size > uint64(len(entries)) {
			return errR2SelectionDB
		}
		if len(restarts) > 0 {
			restart := int(binary.LittleEndian.Uint32(restarts))
			if restart < offset || restart == offset && shared != 0 {
				return errR2SelectionDB
			}
			if restart == offset {
				restarts = restarts[4:]
			}
		}
		key = append(key[:shared], entries.take(length)...)
		if err := visit(key, entries.take(size)); err != nil {
			return err
		}
	}
	if len(restarts) != 0 && !(end == 0 && len(restarts) == 4 && binary.LittleEndian.Uint32(restarts) == 0) {
		return errR2SelectionDB
	}
	return nil
}

func r2ScanDBTable(ctx context.Context, dir *os.Root, stamp r2DBStamp, num uint64, size int64, visit r2DBScan) error {
	name := fmt.Sprintf("%06d.ldb", num)
	if stamp.files[name] == nil {
		name = fmt.Sprintf("%06d.sst", num)
	} else if stamp.files[fmt.Sprintf("%06d.sst", num)] != nil {
		return errR2SelectionDB
	}
	file, info, err := r2DBOpen(dir, name, r2DBMaxTable)
	if err != nil {
		return err
	}
	defer file.Close()
	if size != info.Size() || stamp.files[name] == nil || !r2DBSameFile(info, stamp.files[name]) {
		return errR2SelectionMoving
	}
	var footer [48]byte
	limit := size - int64(len(footer))
	if _, err := file.ReadAt(footer[:], limit); err != nil ||
		binary.LittleEndian.Uint64(footer[40:]) != 0xdb4775248b80fb57 {
		return errR2SelectionDB
	}
	fields := r2DBBytes(footer[:40])
	meta, ok := r2DecodeBlockHandle(&fields, uint64(limit))
	index, ok2 := r2DecodeBlockHandle(&fields, uint64(limit))
	if !ok || !ok2 || meta.offset+meta.size+5 > index.offset {
		return errR2SelectionDB
	}
	blocks, err := index.read(file)
	if err != nil {
		return err
	}
	var before uint64
	return r2ScanBlock(blocks, func(_, data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := r2DBBytes(data)
		handle, ok := r2DecodeBlockHandle(&entry, meta.offset)
		if !ok || len(entry) != 0 || handle.offset < before {
			return errR2SelectionDB
		}
		before = handle.offset + handle.size + 5
		block, err := handle.read(file)
		if err != nil {
			return err
		}
		return r2ScanBlock(block, func(ikey, value []byte) error {
			if len(ikey) < 12 {
				return errR2SelectionDB
			}
			keySize := len(ikey) - 8
			footer := binary.LittleEndian.Uint64(ikey[keySize:])
			kind := byte(footer)
			if kind > 1 {
				return errR2SelectionDB
			}
			return visit(ikey[:keySize], r2DBRecord{footer >> 8, kind == 0, value})
		})
	})
}

func r2ReadDBRows(ctx context.Context, dir *os.Root, stamp r2DBStamp, manifest r2DBManifest, prefixes []r2IDBPrefix, want func([]byte) bool) (map[string]r2DBRecord, error) {
	selected := make(map[string]r2DBRecord)
	visit := func(key []byte, row r2DBRecord) error {
		if !want(key) {
			return nil
		}
		current, ok := selected[string(key)]
		if ok && current.sequence > row.sequence {
			return nil
		}
		if ok && current.sequence == row.sequence {
			if current.deleted != row.deleted || !bytes.Equal(current.data, row.data) {
				return errR2SelectionDB
			}
			return nil
		}
		if len(row.data) > r2DBMaxEntry || len(selected) >= 256 && !ok {
			return errR2SelectionDB
		}
		row.data = bytes.Clone(row.data)
		selected[string(key)] = row
		return nil
	}
	var budget int64 = r2DBMaxTableReads
	for num, t := range manifest.tables {
		for _, prefix := range prefixes {
			if t.first.compare(prefix) > 0 || t.last.compare(prefix) < 0 {
				continue
			}
			budget -= t.size
			if budget < 0 {
				return nil, errR2SelectionDB
			}
			if err := r2ScanDBTable(ctx, dir, stamp, num, t.size, visit); err != nil {
				return nil, err
			}
			break
		}
	}
	// A new journal can receive writes before the manifest advances its log
	// number. Replay it too. The final stamp check catches concurrent rotation.
	var journalBytes int64
	var haveLog bool
	for name, info := range stamp.files {
		numString, ok := strings.CutSuffix(name, ".log")
		if !ok {
			continue
		}
		num, err := strconv.ParseUint(numString, 10, 64)
		if err != nil || num == 0 {
			return nil, errR2SelectionDB
		}
		if num < manifest.log && num != manifest.prev {
			continue
		}
		haveLog = haveLog || num == manifest.log || manifest.log == 0
		journalBytes += info.Size()
		if journalBytes > r2DBMaxJournal {
			return nil, errR2SelectionDB
		}
		err = r2ReadDBJournal(ctx, dir, stamp, name, r2DBMaxJournal, func(record r2DBBytes) error {
			return r2ScanDBWriteBatch(record, visit)
		})
		if err != nil {
			return nil, err
		}
	}
	if !haveLog {
		return nil, errR2SelectionMoving
	}
	return selected, nil
}
