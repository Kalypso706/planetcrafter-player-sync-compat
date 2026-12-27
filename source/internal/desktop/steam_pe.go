package desktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
)

const (
	steamPECoffI386       = 0x014c
	steamPECoffAMD64      = 0x8664
	steamPEMagic32        = 0x010b
	steamPEMagic64        = 0x020b
	steamPEExecutable     = 0x0002
	steamPEDLL            = 0x2000
	steamPEILOnly         = 0x0001
	steamPE32BitRequired  = 0x0002
	steamPENativeEntry    = 0x0010
	steamPEMaxHeader      = 1 << 20
	steamPEMaxFile        = 512 << 20
	steamPEMaxCLRMetadata = 32 << 20
)

var (
	errSteamPEMalformed    = errors.New("has an invalid or truncated Windows PE header")
	errSteamPEArchitecture = errors.New("must be a native Windows x64 binary (PE32+ AMD64)")
	errSteamPEFileKind     = errors.New("has the wrong executable or DLL file type")
	errSteamPENativeCLR    = errors.New("must be native code and must not declare a CLR directory")
	errSteamPEManaged      = errors.New("must be a valid Windows x64 or AnyCPU managed DLL")
	errSteamPEManagedCLR   = errors.New("has invalid CLR headers or metadata")
)

type steamPEHeader struct {
	machine, magic, characteristics uint16
	sections                        []byte
	entry                           uint32
	clrRVA, clrSize                 uint32
}

func steamPERead(r io.ReaderAt, length, offset uint64, target []byte) bool {
	if offset > length || uint64(len(target)) > length-offset {
		return false
	}
	n, err := r.ReadAt(target, int64(offset))
	return n == len(target) && err == nil
}

func readSteamPEHeader(r io.ReaderAt, length uint64) (steamPEHeader, error) {
	var header steamPEHeader
	var dos [64]byte
	if length > steamPEMaxFile || !steamPERead(r, length, 0, dos[:]) || string(dos[:2]) != "MZ" {
		return header, errSteamPEMalformed
	}
	peOffset := uint64(binary.LittleEndian.Uint32(dos[60:]))
	var coff [24]byte
	if peOffset < uint64(len(dos)) || peOffset > steamPEMaxHeader ||
		!steamPERead(r, length, peOffset, coff[:]) || string(coff[:4]) != "PE\x00\x00" {
		return header, errSteamPEMalformed
	}
	header.machine = binary.LittleEndian.Uint16(coff[4:])
	header.characteristics = binary.LittleEndian.Uint16(coff[22:])
	sections := int(binary.LittleEndian.Uint16(coff[6:]))
	optionalSize := int(binary.LittleEndian.Uint16(coff[20:]))
	if sections < 1 || sections > 96 || optionalSize < 96 || optionalSize > 512 ||
		header.characteristics&steamPEExecutable == 0 {
		return header, errSteamPEMalformed
	}
	optional := make([]byte, optionalSize)
	optionalAt := peOffset + uint64(len(coff))
	if !steamPERead(r, length, optionalAt, optional) {
		return header, errSteamPEMalformed
	}
	header.magic = binary.LittleEndian.Uint16(optional)
	header.entry = binary.LittleEndian.Uint32(optional[16:])
	dataAt := 96
	switch header.magic {
	case steamPEMagic32:
	case steamPEMagic64:
		dataAt = 112
	default:
		return header, errSteamPEMalformed
	}
	if len(optional) < dataAt {
		return header, errSteamPEMalformed
	}
	directories := binary.LittleEndian.Uint32(optional[dataAt-4:])
	if directories > 16 || directories > uint32((len(optional)-dataAt)/8) {
		return header, errSteamPEMalformed
	}
	clrAt := dataAt + 14*8
	if len(optional) >= clrAt+8 {
		header.clrRVA = binary.LittleEndian.Uint32(optional[clrAt:])
		header.clrSize = binary.LittleEndian.Uint32(optional[clrAt+4:])
		if directories < 15 && (header.clrRVA != 0 || header.clrSize != 0) {
			return header, errSteamPEMalformed
		}
	}
	sectionAt := optionalAt + uint64(optionalSize)
	header.sections = make([]byte, sections*40)
	headersSize := uint64(binary.LittleEndian.Uint32(optional[60:]))
	if headersSize < sectionAt+uint64(len(header.sections)) || headersSize > length ||
		!steamPERead(r, length, sectionAt, header.sections) {
		return header, errSteamPEMalformed
	}
	rawBacked := false
	for pos := 0; pos < len(header.sections); pos += 40 {
		section := header.sections[pos:]
		rawSize := uint64(binary.LittleEndian.Uint32(section[16:]))
		rawAt := uint64(binary.LittleEndian.Uint32(section[20:]))
		if rawSize != 0 && (rawAt < headersSize || rawAt > length || rawSize > length-rawAt) {
			return header, errSteamPEMalformed
		}
		rawBacked = rawBacked || rawSize > 0
	}
	if !rawBacked {
		return header, errSteamPEMalformed
	}
	return header, nil
}

func (h steamPEHeader) sectionSpan(rva, size uint32) (uint64, bool) {
	if rva == 0 || size == 0 {
		return 0, false
	}
	var offset uint64
	found := false
	for pos := 0; pos < len(h.sections); pos += 40 {
		section := h.sections[pos:]
		virtualSize := uint64(binary.LittleEndian.Uint32(section[8:]))
		virtualAt := uint64(binary.LittleEndian.Uint32(section[12:]))
		rawSize := uint64(binary.LittleEndian.Uint32(section[16:]))
		rawAt := uint64(binary.LittleEndian.Uint32(section[20:]))
		if uint64(rva) < virtualAt {
			continue
		}
		start := uint64(rva) - virtualAt
		end := start + uint64(size)
		if end > rawSize || virtualSize != 0 && end > virtualSize {
			continue
		}
		if found {
			return 0, false
		}
		offset, found = rawAt+start, true
	}
	return offset, found
}

func validateSteamNativePE(data []byte, dll bool) error {
	return validateSteamNativeReader(bytes.NewReader(data), uint64(len(data)), dll)
}

func validateSteamNativeReader(r io.ReaderAt, length uint64, dll bool) error {
	header, err := readSteamPEHeader(r, length)
	if err != nil {
		return err
	}
	if header.machine != steamPECoffAMD64 || header.magic != steamPEMagic64 {
		return errSteamPEArchitecture
	}
	if (header.characteristics&steamPEDLL != 0) != dll {
		return errSteamPEFileKind
	}
	if header.clrRVA != 0 || header.clrSize != 0 {
		return errSteamPENativeCLR
	}
	if header.entry != 0 || !dll {
		if _, ok := header.sectionSpan(header.entry, 1); !ok {
			return errSteamPEMalformed
		}
	}
	return nil
}

func validateSteamManagedPE(data []byte) error {
	return validateSteamManagedReader(bytes.NewReader(data), uint64(len(data)))
}

func validateSteamManagedReader(r io.ReaderAt, length uint64) error {
	header, err := readSteamPEHeader(r, length)
	if err != nil {
		return err
	}
	machineOK := header.machine == steamPECoffI386 && header.magic == steamPEMagic32 ||
		header.machine == steamPECoffAMD64 && header.magic == steamPEMagic64
	if !machineOK || header.characteristics&steamPEDLL == 0 {
		return errSteamPEManaged
	}
	var cor [72]byte
	corAt, ok := header.sectionSpan(header.clrRVA, header.clrSize)
	if !ok || header.clrSize < uint32(len(cor)) || !steamPERead(r, length, corAt, cor[:]) {
		return errSteamPEManagedCLR
	}
	size := binary.LittleEndian.Uint32(cor[:])
	if size < uint32(len(cor)) || size > header.clrSize {
		return errSteamPEManagedCLR
	}
	flags := binary.LittleEndian.Uint32(cor[16:])
	if flags&steamPEILOnly == 0 || flags&(steamPE32BitRequired|steamPENativeEntry) != 0 {
		return errSteamPEManaged
	}
	metadataRVA := binary.LittleEndian.Uint32(cor[8:])
	metadataSize := binary.LittleEndian.Uint32(cor[12:])
	if metadataSize < 16 || metadataSize > steamPEMaxCLRMetadata {
		return errSteamPEManagedCLR
	}
	metadataAt, ok := header.sectionSpan(metadataRVA, metadataSize)
	var signature [4]byte
	if !ok || !steamPERead(r, length, metadataAt, signature[:]) || string(signature[:]) != "BSJB" {
		return errSteamPEManagedCLR
	}
	return nil
}

func verifySteamNativeFile(root *os.Root, name string, dll bool) error {
	return verifySteamNativeFileScoped(root, name, dll, false)
}

func verifySteamNativeFileScoped(root *os.Root, name string, dll, allowVortex bool) error {
	if allowVortex {
		if info, err := root.Lstat(name); err == nil && vortexFileSymlink(info) {
			return verifySteamVortexPE(root, name, func(data []byte) error { return validateSteamNativePE(data, dll) })
		}
	}
	return verifySteamPEFile(root, name, func(r io.ReaderAt, size uint64) error {
		return validateSteamNativeReader(r, size, dll)
	})
}

func verifySteamManagedFile(root *os.Root, name string) error {
	return verifySteamManagedFileScoped(root, name, true)
}

func verifySteamManagedFileScoped(root *os.Root, name string, allowVortex bool) error {
	if allowVortex {
		if info, err := root.Lstat(name); err == nil && vortexFileSymlink(info) {
			return verifySteamVortexPE(root, name, validateSteamManagedPE)
		}
	}
	return verifySteamPEFile(root, name, validateSteamManagedReader)
}

func verifySteamVortexPE(root *os.Root, name string, validate func([]byte) error) error {
	raw, err := readVerifiedVortexBootstrap(root, name, addonDLLLimit)
	if err != nil {
		return fmt.Errorf("%s has an unverified Vortex link; deploy the mod again in Vortex: %w", path.Base(name), errVortexLink)
	}
	if err := validate(raw); err != nil {
		return fmt.Errorf("%s %w", path.Base(name), err)
	}
	return nil
}

func verifySteamPEFile(root *os.Root, name string, validate func(io.ReaderAt, uint64) error) error {
	label := path.Base(name)
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > steamPEMaxFile {
		return fmt.Errorf("%s is missing, redirected or unreadable", label)
	}
	file, err := setupOpenDLL(root, name, info)
	if err != nil {
		return fmt.Errorf("%s could not be opened for binary verification", label)
	}
	defer file.Close()
	if err := validate(file, uint64(info.Size())); err != nil {
		return fmt.Errorf("%s %w", label, err)
	}
	after, err := root.Lstat(name)
	if err != nil || bridgeReparse(after) || !sameVortexFile(info, after) {
		return fmt.Errorf("%s changed during binary verification", label)
	}
	return nil
}
