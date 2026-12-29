//go:build ignore

// make_rsrc Windows .syso (COFF object) banata hai jisme ek .rsrc
// section hai: RT_MANIFEST (24), RT_ICON (3) + RT_GROUP_ICON (14)
// aur RT_VERSION (16). Go linker .syso ko exe ke resource section
// mein jod deta hai — koi external tool download nahi, sirf stdlib.
//
// Version-info + icon isliye (2026-12-28): bina inke exe bilkul
// pehchan-hin lagta tha (no company, no product, no icon) aur
// Avast/360 jaise antivirus unsigned installer ko threat block kar
// rahe the. Metadata pehchan deta hai; asal ilaaj code-signing hai.
//
// Istemaal:
//   go run scripts/make_rsrc.go <app.manifest> <icon.ico> <version>
//       <description> <internal-name> <original-filename> <out.syso>
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

type resource struct {
	typ  uint32
	id   uint32
	lang uint32
	data []byte
}

func main() {
	if len(os.Args) != 8 {
		fmt.Fprintln(os.Stderr, "usage: make_rsrc <manifest> <icon.ico> <version> <description> <internal-name> <original-filename> <out.syso>")
		os.Exit(2)
	}
	manifest, err := os.ReadFile(os.Args[1])
	if err != nil {
		fatal(err)
	}
	if len(manifest) == 0 || len(manifest) > 1<<20 {
		fatal(fmt.Errorf("manifest size %d theek nahi", len(manifest)))
	}
	ico, err := os.ReadFile(os.Args[2])
	if err != nil {
		fatal(err)
	}
	version := os.Args[3]
	resources := []resource{{typ: 24, id: 1, lang: 1033, data: manifest}}
	resources = append(resources, iconResources(ico)...)
	resources = append(resources, resource{
		typ: 16, id: 1, lang: 1033,
		data: versionInfo(version, os.Args[4], os.Args[5], os.Args[6]),
	})
	out := buildSyso(resources)
	if err := os.WriteFile(os.Args[7], out, 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("%s: manifest+icon+version(%s) -> syso %d bytes\n", os.Args[7], version, len(out))
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "make_rsrc:", err)
	os.Exit(1)
}

// iconResources .ico ko RT_ICON entries + ek RT_GROUP_ICON mein todta hai.
func iconResources(ico []byte) []resource {
	if len(ico) < 6 {
		fatal(fmt.Errorf("icon file chhoti hai"))
	}
	typ := binary.LittleEndian.Uint16(ico[2:])
	count := int(binary.LittleEndian.Uint16(ico[4:]))
	if typ != 1 || count == 0 || len(ico) < 6+count*16 {
		fatal(fmt.Errorf("icon file sahi .ico nahi hai"))
	}
	var out []resource
	var group bytes.Buffer
	_ = binary.Write(&group, binary.LittleEndian, [3]uint16{0, 1, uint16(count)})
	for i := 0; i < count; i++ {
		e := ico[6+i*16:]
		size := binary.LittleEndian.Uint32(e[8:])
		off := binary.LittleEndian.Uint32(e[12:])
		if int(off+size) > len(ico) {
			fatal(fmt.Errorf("icon entry %d file se bahar hai", i))
		}
		id := uint32(i + 1)
		out = append(out, resource{typ: 3, id: id, lang: 1033, data: ico[off : off+size]})
		// GRPICONDIRENTRY: width,height,colors,reserved,planes,
		// bitcount,bytesInRes,id — .ico entry jaisa, bas aakhri
		// offset ki jagah resource id (2 byte).
		group.Write(e[:12])
		_ = binary.Write(&group, binary.LittleEndian, uint16(id))
	}
	out = append(out, resource{typ: 14, id: 1, lang: 1033, data: group.Bytes()})
	return out
}

// ---- VERSIONINFO ----

func utf16z(s string) []byte {
	var buf bytes.Buffer
	for _, c := range utf16.Encode([]rune(s)) {
		_ = binary.Write(&buf, binary.LittleEndian, c)
	}
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	return buf.Bytes()
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

// block ek VERSIONINFO node: wLength, wValueLength, wType, szKey,
// padding, Value, padding, Children.
func block(key string, value []byte, valueLenWords int, typ uint16, children ...[]byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // wLength baad mein
	_ = binary.Write(&buf, binary.LittleEndian, uint16(valueLenWords))
	_ = binary.Write(&buf, binary.LittleEndian, typ)
	buf.Write(utf16z(key))
	pad4(&buf)
	buf.Write(value)
	for _, c := range children {
		pad4(&buf)
		buf.Write(c)
	}
	b := buf.Bytes()
	binary.LittleEndian.PutUint16(b, uint16(len(b)))
	return b
}

func versionInfo(version, description, internalName, originalFilename string) []byte {
	parts := []uint16{0, 0, 0, 0}
	for i, p := range strings.Split(version, ".") {
		if i > 3 {
			break
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			fatal(fmt.Errorf("version %q sahi nahi", version))
		}
		parts[i] = uint16(n)
	}
	fileVer := version + ".0"
	if strings.Count(version, ".") >= 3 {
		fileVer = version
	}
	var fixed bytes.Buffer
	for _, v := range []uint32{
		0xFEEF04BD, // dwSignature
		0x00010000, // dwStrucVersion
		uint32(parts[0])<<16 | uint32(parts[1]),
		uint32(parts[2])<<16 | uint32(parts[3]),
		uint32(parts[0])<<16 | uint32(parts[1]),
		uint32(parts[2])<<16 | uint32(parts[3]),
		0x3F,    // dwFileFlagsMask
		0,       // dwFileFlags
		0x40004, // dwFileOS: NT/Win32
		1,       // dwFileType: application
		0, 0, 0, // subtype, date MS, date LS
	} {
		_ = binary.Write(&fixed, binary.LittleEndian, v)
	}
	strs := [][2]string{
		{"CompanyName", "EaseMyPrints"},
		{"FileDescription", description},
		{"FileVersion", fileVer},
		{"InternalName", internalName},
		{"LegalCopyright", "Copyright (c) EaseMyPrints"},
		{"OriginalFilename", originalFilename},
		{"ProductName", "EaseMyPrints Print Agent"},
		{"ProductVersion", fileVer},
	}
	var stringChildren [][]byte
	for _, s := range strs {
		val := utf16z(s[1])
		stringChildren = append(stringChildren,
			block(s[0], val, len(utf16.Encode([]rune(s[1])))+1, 1))
	}
	stringTable := block("040904B0", nil, 0, 1, stringChildren...)
	stringFileInfo := block("StringFileInfo", nil, 0, 1, stringTable)
	var translation bytes.Buffer
	_ = binary.Write(&translation, binary.LittleEndian, uint16(0x0409))
	_ = binary.Write(&translation, binary.LittleEndian, uint16(0x04B0))
	varFileInfo := block("VarFileInfo", nil, 0, 1,
		block("Translation", translation.Bytes(), 4, 0))
	return block("VS_VERSION_INFO", fixed.Bytes(), 52, 0, stringFileInfo, varFileInfo)
}

// ---- .rsrc section + COFF ----

// buildSyso resources ko 3-level directory (type -> id -> language)
// ke saath .rsrc section mein rakhta hai. Har data entry ke DataRVA
// par IMAGE_REL_AMD64_ADDR32NB relocation hai; addend data ka
// section-ke-andar offset hai, linker .rsrc ka RVA jod deta hai.
func buildSyso(resources []resource) []byte {
	sort.Slice(resources, func(i, j int) bool {
		if resources[i].typ != resources[j].typ {
			return resources[i].typ < resources[j].typ
		}
		if resources[i].id != resources[j].id {
			return resources[i].id < resources[j].id
		}
		return resources[i].lang < resources[j].lang
	})
	// Tree: type -> id -> []resource (language level)
	type idNode struct {
		id   uint32
		ress []resource
	}
	type typeNode struct {
		typ uint32
		ids []idNode
	}
	var types []typeNode
	for _, r := range resources {
		if len(types) == 0 || types[len(types)-1].typ != r.typ {
			types = append(types, typeNode{typ: r.typ})
		}
		t := &types[len(types)-1]
		if len(t.ids) == 0 || t.ids[len(t.ids)-1].id != r.id {
			t.ids = append(t.ids, idNode{id: r.id})
		}
		n := &t.ids[len(t.ids)-1]
		n.ress = append(n.ress, r)
	}

	// Layout pehle gin lo: root dir, phir har type ki id dir, phir
	// har id ki language dir, phir data entries, phir data.
	dirSize := func(n int) int { return 16 + 8*n }
	offset := dirSize(len(types))
	typeDirOff := make([]int, len(types))
	for i, t := range types {
		typeDirOff[i] = offset
		offset += dirSize(len(t.ids))
	}
	langDirOff := map[[2]int]int{}
	for i, t := range types {
		for j, n := range t.ids {
			langDirOff[[2]int{i, j}] = offset
			offset += dirSize(len(n.ress))
		}
	}
	dataEntryOff := make([]int, len(resources))
	for i := range resources {
		dataEntryOff[i] = offset
		offset += 16
	}
	dataOff := make([]int, len(resources))
	for i, r := range resources {
		if offset%8 != 0 {
			offset += 8 - offset%8
		}
		dataOff[i] = offset
		offset += len(r.data)
	}

	var sec bytes.Buffer
	w32 := func(v uint32) { _ = binary.Write(&sec, binary.LittleEndian, v) }
	dir := func(n int) {
		w32(0)
		w32(0)
		_ = binary.Write(&sec, binary.LittleEndian, [4]uint16{0, 0, 0, uint16(n)})
	}
	entry := func(name, off uint32) { w32(name); w32(off) }

	dir(len(types))
	for i, t := range types {
		entry(t.typ, 0x80000000|uint32(typeDirOff[i]))
	}
	resIndex := 0
	langEntryOff := map[int]int{} // resource index -> uski language entry ka offset (baad ke liye nahi chahiye)
	_ = langEntryOff
	for i, t := range types {
		dir(len(t.ids))
		for j, n := range t.ids {
			entry(n.id, 0x80000000|uint32(langDirOff[[2]int{i, j}]))
		}
	}
	for _, t := range types {
		for _, n := range t.ids {
			dir(len(n.ress))
			for range n.ress {
				entry(resources[resIndex].lang, uint32(dataEntryOff[resIndex]))
				resIndex++
			}
		}
	}
	for i, r := range resources {
		w32(uint32(dataOff[i])) // DataRVA — relocation addend
		w32(uint32(len(r.data)))
		w32(0) // code page
		w32(0) // reserved
	}
	for i, r := range resources {
		for sec.Len() < dataOff[i] {
			sec.WriteByte(0)
		}
		sec.Write(r.data)
	}
	for sec.Len()%8 != 0 {
		sec.WriteByte(0)
	}
	secData := sec.Bytes()

	const (
		coffHeaderSize    = 20
		sectionHeaderSize = 40
		relocSize         = 10
		symbolSize        = 18
	)
	dataPtr := coffHeaderSize + sectionHeaderSize
	relocPtr := dataPtr + len(secData)
	symPtr := relocPtr + relocSize*len(resources)

	var buf bytes.Buffer
	w16 := func(v uint16) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	bw32 := func(v uint32) { _ = binary.Write(&buf, binary.LittleEndian, v) }

	w16(0x8664) // AMD64
	w16(1)      // 1 section
	bw32(0)     // timestamp
	bw32(uint32(symPtr))
	bw32(1) // 1 symbol
	w16(0)
	w16(0)

	name := [8]byte{'.', 'r', 's', 'r', 'c'}
	buf.Write(name[:])
	bw32(0)
	bw32(0)
	bw32(uint32(len(secData)))
	bw32(uint32(dataPtr))
	bw32(uint32(relocPtr))
	bw32(0)
	w16(uint16(len(resources))) // relocations
	w16(0)
	bw32(0x40000040) // initialized data + read

	buf.Write(secData)
	for i := range resources {
		bw32(uint32(dataEntryOff[i])) // DataRVA field ka offset
		bw32(0)                       // symbol 0 (.rsrc)
		w16(3)                        // IMAGE_REL_AMD64_ADDR32NB
	}
	buf.Write(name[:])
	bw32(0)
	w16(1)
	w16(0)
	buf.WriteByte(3) // STATIC
	buf.WriteByte(0)
	bw32(4) // string table size
	return buf.Bytes()
}
