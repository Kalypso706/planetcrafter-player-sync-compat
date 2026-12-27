package desktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

const (
	steamTestPEOffset       = 64
	steamTestOptionalOffset = steamTestPEOffset + 24
	steamTestSectionOffset  = 512
)

func steamPEFixture(machine, magic uint16, dll bool, clrFlags uint32) []byte {
	data := make([]byte, 1024)
	copy(data, "MZ")
	binary.LittleEndian.PutUint32(data[60:], steamTestPEOffset)
	copy(data[steamTestPEOffset:], "PE\x00\x00")
	coff := data[steamTestPEOffset:]
	binary.LittleEndian.PutUint16(coff[4:], machine)
	binary.LittleEndian.PutUint16(coff[6:], 1)
	flags := uint16(steamPEExecutable)
	if dll {
		flags |= steamPEDLL
	}
	binary.LittleEndian.PutUint16(coff[22:], flags)
	optional := data[steamTestOptionalOffset:]
	binary.LittleEndian.PutUint16(optional, magic)
	binary.LittleEndian.PutUint32(optional[16:], 0x2000)
	binary.LittleEndian.PutUint32(optional[56:], 0x3000)
	binary.LittleEndian.PutUint32(optional[60:], steamTestSectionOffset)
	directory := 96
	if magic == steamPEMagic64 {
		directory = 112
	}
	binary.LittleEndian.PutUint32(optional[directory-4:], 16)
	optionalSize := directory + 16*8
	binary.LittleEndian.PutUint16(coff[20:], uint16(optionalSize))
	section := optional[optionalSize:]
	binary.LittleEndian.PutUint32(section[8:], 512)
	binary.LittleEndian.PutUint32(section[12:], 0x2000)
	binary.LittleEndian.PutUint32(section[16:], 512)
	binary.LittleEndian.PutUint32(section[20:], steamTestSectionOffset)
	if clrFlags != 0 {
		clrEntry := optional[directory+14*8:]
		binary.LittleEndian.PutUint32(clrEntry, 0x2000)
		binary.LittleEndian.PutUint32(clrEntry[4:], 72)
		clr := data[steamTestSectionOffset:]
		binary.LittleEndian.PutUint32(clr, 72)
		binary.LittleEndian.PutUint32(clr[8:], 0x2048)
		binary.LittleEndian.PutUint32(clr[12:], 16)
		binary.LittleEndian.PutUint32(clr[16:], clrFlags)
		copy(clr[72:], "BSJB")
	}
	return data
}

func steamNativePEFixture(dll bool) []byte {
	return steamPEFixture(steamPECoffAMD64, steamPEMagic64, dll, 0)
}

func steamManagedPEFixture() []byte {
	return steamPEFixture(steamPECoffI386, steamPEMagic32, true, steamPEILOnly)
}

func TestSteamNativeBinaryCompatibility(t *testing.T) {
	for _, dll := range []bool{false, true} {
		fixture := steamNativePEFixture(dll)
		if err := validateSteamNativePE(fixture, dll); err != nil {
			t.Fatal(err)
		}
		if err := validateSteamNativePE(fixture, !dll); !errors.Is(err, errSteamPEFileKind) {
			t.Fatalf("executable/DLL mismatch = %v", err)
		}
		for _, tc := range []struct {
			machine, magic uint16
		}{
			{steamPECoffI386, steamPEMagic32},
			{0xaa64, steamPEMagic64},
			{steamPECoffAMD64, steamPEMagic32},
		} {
			bad := steamPEFixture(tc.machine, tc.magic, dll, 0)
			if err := validateSteamNativePE(bad, dll); !errors.Is(err, errSteamPEArchitecture) {
				t.Fatalf("machine/magic %x/%x = %v", tc.machine, tc.magic, err)
			}
		}
		if err := validateSteamNativePE(steamPEFixture(steamPECoffAMD64, steamPEMagic64, dll, steamPEILOnly), dll); !errors.Is(err, errSteamPENativeCLR) {
			t.Fatalf("native binary accepted CLR data = %v", err)
		}
		for _, data := range [][]byte{fixture[:511], fixture[:700], []byte("\x7fELF")} {
			if err := validateSteamNativePE(data, dll); !errors.Is(err, errSteamPEMalformed) {
				t.Fatalf("truncated or ELF binary = %v", err)
			}
		}
		unmapped := bytes.Clone(fixture)
		binary.LittleEndian.PutUint32(unmapped[steamTestOptionalOffset+16:], 0xffffffff)
		if err := validateSteamNativePE(unmapped, dll); !errors.Is(err, errSteamPEMalformed) {
			t.Fatalf("native entry point outside file data = %v", err)
		}
	}
}

func TestSteamManagedBinaryCompatibility(t *testing.T) {
	anyCPU := steamManagedPEFixture()
	amd64 := steamPEFixture(steamPECoffAMD64, steamPEMagic64, true, steamPEILOnly)
	for _, data := range [][]byte{anyCPU, amd64} {
		if err := validateSteamManagedPE(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range [][]byte{
		steamPEFixture(steamPECoffI386, steamPEMagic32, true, steamPEILOnly|steamPE32BitRequired),
		steamPEFixture(steamPECoffI386, steamPEMagic32, true, steamPENativeEntry),
		steamPEFixture(steamPECoffI386, steamPEMagic32, false, steamPEILOnly),
		steamPEFixture(steamPECoffAMD64, steamPEMagic32, true, steamPEILOnly),
		steamPEFixture(0xaa64, steamPEMagic64, true, steamPEILOnly),
	} {
		if err := validateSteamManagedPE(data); !errors.Is(err, errSteamPEManaged) {
			t.Fatalf("unsupported managed machine or flags = %v", err)
		}
	}
	for _, location := range []int{steamTestSectionOffset + 8, steamTestSectionOffset + 12, steamTestSectionOffset + 72} {
		bad := bytes.Clone(anyCPU)
		binary.LittleEndian.PutUint32(bad[location:], 0xffffffff)
		if err := validateSteamManagedPE(bad); !errors.Is(err, errSteamPEManagedCLR) {
			t.Fatalf("managed metadata mutation at %d = %v", location, err)
		}
	}
	if err := validateSteamManagedPE(steamNativePEFixture(true)); !errors.Is(err, errSteamPEManagedCLR) {
		t.Fatalf("native DLL passed as a managed loader = %v", err)
	}
	// Ordinary third-party plugin checks retain their existing PE/CLR rules.
	if !managedLocalDLL(localArchiveTestDLL()) {
		t.Fatal("generic plugin format validation changed")
	}
}
