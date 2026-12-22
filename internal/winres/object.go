package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// Resource types (RT_*).
const (
	rtIcon      = 3
	rtGroupIcon = 14
	rtVersion   = 16
	rtManifest  = 24
)

const langEnglishUS = 0x0409

// resource is one entry of the resource tree.
type resource struct {
	typ, id uint32
	data    []byte
}

// object encodes res, sorted by type and then id as Windows requires, as a COFF object with one
// .rsrc section.
func object(goarch string, res []resource) ([]byte, error) {
	var machine, rva32 uint16 // the machine and its "address relative to the image" relocation
	switch goarch {
	case "amd64":
		machine, rva32 = 0x8664, 3 // IMAGE_REL_AMD64_ADDR32NB
	case "arm64":
		machine, rva32 = 0xAA64, 2 // IMAGE_REL_ARM64_ADDR32NB
	default:
		return nil, fmt.Errorf("no Windows resources for GOARCH %s", goarch)
	}
	sec, relocs, err := section(res)
	if err != nil {
		return nil, err
	}
	const headers = 20 + 40 // file header, one section header
	le := binary.LittleEndian
	relocAt := uint32(headers + len(sec))
	symAt := relocAt + uint32(10*len(relocs))

	var b []byte
	b = le.AppendUint16(b, machine)
	b = le.AppendUint16(b, 1) // sections
	b = le.AppendUint32(b, 0) // no timestamp: the same input gives the same bytes
	b = le.AppendUint32(b, symAt)
	b = le.AppendUint32(b, 1) // symbols
	b = le.AppendUint32(b, 0) // no optional header, no characteristics

	b = append(b, ".rsrc\x00\x00\x00"...)
	b = le.AppendUint32(b, 0) // virtual size and address: unused in an object
	b = le.AppendUint32(b, 0)
	b = le.AppendUint32(b, uint32(len(sec)))
	b = le.AppendUint32(b, headers)
	b = le.AppendUint32(b, relocAt)
	b = le.AppendUint32(b, 0) // line numbers
	b = le.AppendUint16(b, uint16(len(relocs)))
	b = le.AppendUint16(b, 0)
	b = le.AppendUint32(b, 0x40000040) // initialized data, readable

	b = append(b, sec...)
	for _, at := range relocs {
		b = le.AppendUint32(b, at)
		b = le.AppendUint32(b, 0) // the section's symbol
		b = le.AppendUint16(b, rva32)
	}
	b = append(b, ".rsrc\x00\x00\x00"...)
	b = le.AppendUint32(b, 0)         // value
	b = le.AppendUint16(b, 1)         // section number
	b = le.AppendUint16(b, 0)         // type
	b = append(b, 3, 0)               // static, no auxiliary records
	return le.AppendUint32(b, 4), nil // an empty string table holds only its own size
}

// section lays out the tree (type, id, language), the data entries and the data. relocs are the
// offsets of the data addresses, which the linker turns into image addresses.
func section(res []resource) (sec []byte, relocs []uint32, err error) {
	type group struct {
		typ   uint32
		items []resource
	}
	var types []group
	for i, r := range res {
		if i > 0 {
			p := res[i-1]
			if r.typ < p.typ || r.typ == p.typ && r.id <= p.id {
				return nil, nil, fmt.Errorf("resource %d/%d is out of order", r.typ, r.id)
			}
		}
		if n := len(types); n == 0 || types[n-1].typ != r.typ {
			types = append(types, group{typ: r.typ})
		}
		g := &types[len(types)-1]
		g.items = append(g.items, r)
	}

	const dirSize, entrySize, dataSize, subdir = 16, 8, 16, 1 << 31
	le := binary.LittleEndian
	directory := func(b []byte, n int) []byte {
		b = append(b, make([]byte, 14)...) // characteristics, time, version, no named entries
		return le.AppendUint16(b, uint16(n))
	}
	idsAt := uint32(dirSize + entrySize*len(types))
	langsAt := idsAt + uint32(dirSize*len(types)+entrySize*len(res))
	entriesAt := langsAt + uint32((dirSize+entrySize)*len(res))
	dataAt := entriesAt + uint32(dataSize*len(res))

	sec = directory(nil, len(types))
	at := idsAt
	for _, g := range types {
		sec = le.AppendUint32(sec, g.typ)
		sec = le.AppendUint32(sec, at|subdir)
		at += uint32(dirSize + entrySize*len(g.items))
	}
	at = langsAt
	for _, g := range types {
		sec = directory(sec, len(g.items))
		for _, r := range g.items {
			sec = le.AppendUint32(sec, r.id)
			sec = le.AppendUint32(sec, at|subdir)
			at += dirSize + entrySize
		}
	}
	for i := range res {
		sec = directory(sec, 1)
		sec = le.AppendUint32(sec, langEnglishUS)
		sec = le.AppendUint32(sec, entriesAt+uint32(i*dataSize))
	}
	var data bytes.Buffer
	for _, r := range res {
		relocs = append(relocs, uint32(len(sec)))
		sec = le.AppendUint32(sec, dataAt+uint32(data.Len()))
		sec = le.AppendUint32(sec, uint32(len(r.data)))
		sec = append(sec, make([]byte, 8)...) // code page, reserved
		data.Write(r.data)
		data.Write(make([]byte, -data.Len()&7))
	}
	return append(sec, data.Bytes()...), relocs, nil
}
