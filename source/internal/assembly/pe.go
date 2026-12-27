package assembly

import (
	"bytes"
	"encoding/binary"
)

// HasManagedMetadata checks the PE and CLR headers for CLI metadata.
func HasManagedMetadata(data []byte) bool {
	return bytes.HasPrefix(managedMetadata(data), []byte("BSJB"))
}

func managedMetadata(data []byte) []byte {
	if len(data) < 64 || string(data[:2]) != "MZ" {
		return nil
	}
	peOffset := uint64(binary.LittleEndian.Uint32(data[60:64]))
	header := localPESpan(data, peOffset, 24)
	if len(header) != 24 || string(header[:4]) != "PE\x00\x00" {
		return nil
	}
	sectionCount := uint64(binary.LittleEndian.Uint16(header[6:8]))
	optionalSize := uint64(binary.LittleEndian.Uint16(header[20:22]))
	characteristics := binary.LittleEndian.Uint16(header[22:24])
	if sectionCount == 0 || sectionCount > 96 || characteristics&0x2000 == 0 {
		return nil
	}
	optional := localPESpan(data, peOffset+24, optionalSize)
	if len(optional) < 2 {
		return nil
	}
	var tableOffset int
	switch binary.LittleEndian.Uint16(optional[:2]) {
	case 0x10b: // PE32
		tableOffset = 96
	case 0x20b: // PE32+
		tableOffset = 112
	default:
		return nil
	}
	clrEntry := tableOffset + 14*8
	if len(optional) < clrEntry+8 || binary.LittleEndian.Uint32(optional[tableOffset-4:]) < 15 {
		return nil
	}
	sections := localPESpan(data, peOffset+24+optionalSize, sectionCount*40)
	if len(sections) == 0 || binary.LittleEndian.Uint32(optional[clrEntry+4:]) < 72 {
		return nil
	}
	clr := localPEResolve(data, sections, binary.LittleEndian.Uint32(optional[clrEntry:]), 72)
	if len(clr) != 72 || binary.LittleEndian.Uint32(clr) < 72 {
		return nil
	}
	metadataSize := binary.LittleEndian.Uint32(clr[12:16])
	if metadataSize < 16 {
		return nil
	}
	return localPEResolve(data, sections, binary.LittleEndian.Uint32(clr[8:12]), metadataSize)
}

func localPESpan(data []byte, start, size uint64) []byte {
	if start > uint64(len(data)) || size > uint64(len(data))-start {
		return nil
	}
	return data[start : start+size]
}

func localPEResolve(data, sections []byte, address, size uint32) []byte {
	if address == 0 {
		return nil
	}
	for len(sections) >= 40 {
		base := binary.LittleEndian.Uint32(sections[12:16])
		rawSize := binary.LittleEndian.Uint32(sections[16:20])
		rawOffset := binary.LittleEndian.Uint32(sections[20:24])
		if address >= base {
			offset := address - base
			if offset <= rawSize && size <= rawSize-offset {
				return localPESpan(data, uint64(rawOffset)+uint64(offset), uint64(size))
			}
		}
		sections = sections[40:]
	}
	return nil
}
