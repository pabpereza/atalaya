/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package geo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
)

// A reader of the MaxMind DB file format, version 2.0
// (https://maxmind.github.io/MaxMind-DB/), which is how GeoLite2, DB-IP and
// others publish their databases. Only what a lookup needs: the metadata,
// the search tree and the decoding of the data section. The file is mapped
// read-only and never written.
//
// Why not a library: the format is small, public and frozen (2.0 since
// 2013), a lookup is a walk of at most 128 steps over a byte slice, and
// the alternative is one more dependency in the binary that every user of
// the consoles reaches. It costs these two hundred lines and their tests.

var metadataMarker = []byte("\xab\xcd\xefMaxMind.com")

// Types of the data section.
const (
	typeExtended = 0
	typePointer  = 1
	typeString   = 2
	typeDouble   = 3
	typeBytes    = 4
	typeUint16   = 5
	typeUint32   = 6
	typeMap      = 7
	typeInt32    = 8
	typeUint64   = 9
	typeUint128  = 10
	typeArray    = 11
	typeBoolean  = 14
	typeFloat    = 15
)

// maxDepth bounds the nesting of a record: a file that points at itself
// must not hang or exhaust the stack.
const maxDepth = 32

// ErrFormat: the file is not a MaxMind DB this reader understands.
var ErrFormat = errors.New("not a valid MaxMind DB file")

// MMDB is an open database.
type MMDB struct {
	data       []byte
	nodeCount  uint32
	recordSize uint
	ipVersion  uint
	// treeSize is the length of the search tree; the data section starts 16 bytes after it.
	treeSize int
	// Type is the database's own name for what it holds ("GeoLite2-City",
	// "DBIP-City-Lite"...); Build, when it was built (Unix seconds).
	Type  string
	Build uint64
	close func() error
}

// Parse reads a database held in memory.
func Parse(data []byte) (*MMDB, error) {
	at := bytes.LastIndex(data, metadataMarker)
	if at < 0 {
		return nil, fmt.Errorf("%w: no metadata", ErrFormat)
	}
	start := at + len(metadataMarker)
	db := &MMDB{data: data}
	meta, _, err := db.decode(start, start, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: metadata: %v", ErrFormat, err)
	}
	fields, ok := meta.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: metadata is not a map", ErrFormat)
	}
	number := func(key string) uint64 { n, _ := fields[key].(uint64); return n }
	db.nodeCount, db.recordSize, db.ipVersion = uint32(number("node_count")), uint(number("record_size")), uint(number("ip_version"))
	db.Type, _ = fields["database_type"].(string)
	db.Build = number("build_epoch")
	if major := number("binary_format_major_version"); major != 2 {
		return nil, fmt.Errorf("%w: format version %d, want 2", ErrFormat, major)
	}
	if db.recordSize != 24 && db.recordSize != 28 && db.recordSize != 32 {
		return nil, fmt.Errorf("%w: record size %d", ErrFormat, db.recordSize)
	}
	if db.ipVersion != 4 && db.ipVersion != 6 {
		return nil, fmt.Errorf("%w: IP version %d", ErrFormat, db.ipVersion)
	}
	if db.nodeCount == 0 || number("node_count") > math.MaxUint32/2 {
		return nil, fmt.Errorf("%w: node count %d", ErrFormat, number("node_count"))
	}
	db.treeSize = int(db.nodeCount) * int(db.recordSize) / 4
	if db.treeSize+16 > at {
		return nil, fmt.Errorf("%w: the search tree does not fit in the file", ErrFormat)
	}
	// The data section ends where the metadata starts.
	db.data = data[:at]
	return db, nil
}

// Close releases the file.
func (db *MMDB) Close() error {
	if db.close != nil {
		return db.close()
	}
	return nil
}

// record reads one of the two records of a node.
func (db *MMDB) record(node uint32, right bool) uint32 {
	d := db.data[int(node)*int(db.recordSize)/4:]
	switch db.recordSize {
	case 24:
		if right {
			d = d[3:]
		}
		return uint32(d[0])<<16 | uint32(d[1])<<8 | uint32(d[2])
	case 28:
		if right {
			return uint32(d[3]&0x0f)<<24 | uint32(d[4])<<16 | uint32(d[5])<<8 | uint32(d[6])
		}
		return uint32(d[3]>>4)<<24 | uint32(d[0])<<16 | uint32(d[1])<<8 | uint32(d[2])
	default:
		if right {
			d = d[4:]
		}
		return binary.BigEndian.Uint32(d)
	}
}

// Lookup returns the record of an address, decoded: maps are
// map[string]any, arrays []any, numbers uint64, int64 or float64. The
// second result is false when the database has nothing for the address.
func (db *MMDB) Lookup(addr netip.Addr) (any, bool, error) {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return nil, false, nil
	}
	var bits []byte
	switch {
	case addr.Is4() && db.ipVersion == 6:
		// IPv4 addresses live under ::/96 in an IPv6 tree.
		a := addr.As4()
		bits = append(make([]byte, 12), a[:]...)
	case addr.Is4():
		a := addr.As4()
		bits = a[:]
	case db.ipVersion == 4:
		return nil, false, nil // an IPv6 address in an IPv4 database
	default:
		a := addr.As16()
		bits = a[:]
	}
	node := uint32(0)
	for i := 0; i < len(bits)*8 && node < db.nodeCount; i++ {
		node = db.record(node, bits[i/8]>>(7-uint(i%8))&1 == 1)
	}
	if node <= db.nodeCount {
		// The address is not in the tree (or the tree goes deeper than an
		// address is long, which a valid file does not do).
		return nil, false, nil
	}
	dataStart := db.treeSize + 16
	offset := int(node-db.nodeCount) + db.treeSize
	if offset < dataStart || offset >= len(db.data) {
		return nil, false, fmt.Errorf("%w: a record points outside the data section", ErrFormat)
	}
	value, _, err := db.decode(offset, dataStart, 0)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	return value, true, nil
}

var errTruncated = errors.New("the data ends in the middle of a value")

// decode reads the value at an offset and returns it with the offset that
// follows it. base is what pointers are relative to.
func (db *MMDB) decode(at, base, depth int) (any, int, error) {
	if depth > maxDepth {
		return nil, 0, errors.New("a value is nested too deep")
	}
	d := db.data
	if at < 0 || at >= len(d) {
		return nil, 0, errTruncated
	}
	control := d[at]
	at++
	kind := int(control >> 5)
	if kind == typePointer {
		size := int(control>>3) & 3
		if at+size+1 > len(d) {
			return nil, 0, errTruncated
		}
		var pointer int
		switch size {
		case 0:
			pointer = int(control&7)<<8 | int(d[at])
		case 1:
			pointer = (int(control&7)<<16 | int(d[at])<<8 | int(d[at+1])) + 2048
		case 2:
			pointer = (int(control&7)<<24 | int(d[at])<<16 | int(d[at+1])<<8 | int(d[at+2])) + 526336
		default:
			pointer = int(binary.BigEndian.Uint32(d[at:]))
		}
		// What follows a pointer is what follows the pointer itself, not
		// what it points at.
		value, _, err := db.decode(base+pointer, base, depth+1)
		return value, at + size + 1, err
	}
	if kind == typeExtended {
		if at >= len(d) {
			return nil, 0, errTruncated
		}
		kind = 7 + int(d[at])
		at++
	}
	size := int(control & 0x1f)
	switch {
	case size == 29:
		if at+1 > len(d) {
			return nil, 0, errTruncated
		}
		size, at = 29+int(d[at]), at+1
	case size == 30:
		if at+2 > len(d) {
			return nil, 0, errTruncated
		}
		size, at = 285+int(binary.BigEndian.Uint16(d[at:])), at+2
	case size == 31:
		if at+3 > len(d) {
			return nil, 0, errTruncated
		}
		size, at = 65821+(int(d[at])<<16|int(d[at+1])<<8|int(d[at+2])), at+3
	}
	// For maps and arrays the size counts entries; for a boolean it is the value.
	switch kind {
	case typeMap:
		out := make(map[string]any, min(size, 64))
		for i := 0; i < size; i++ {
			var k, v any
			var err error
			if k, at, err = db.decode(at, base, depth+1); err != nil {
				return nil, 0, err
			}
			name, ok := k.(string)
			if !ok {
				return nil, 0, errors.New("a map key is not a string")
			}
			if v, at, err = db.decode(at, base, depth+1); err != nil {
				return nil, 0, err
			}
			out[name] = v
		}
		return out, at, nil
	case typeArray:
		out := make([]any, 0, min(size, 64))
		for i := 0; i < size; i++ {
			v, next, err := db.decode(at, base, depth+1)
			if err != nil {
				return nil, 0, err
			}
			out, at = append(out, v), next
		}
		return out, at, nil
	case typeBoolean:
		return size != 0, at, nil
	}
	if at+size > len(d) {
		return nil, 0, errTruncated
	}
	raw := d[at : at+size]
	at += size
	switch kind {
	case typeString:
		return string(raw), at, nil
	case typeBytes:
		return append([]byte(nil), raw...), at, nil
	case typeDouble:
		if size != 8 {
			return nil, 0, errors.New("a double is not 8 bytes long")
		}
		return math.Float64frombits(binary.BigEndian.Uint64(raw)), at, nil
	case typeFloat:
		if size != 4 {
			return nil, 0, errors.New("a float is not 4 bytes long")
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(raw))), at, nil
	case typeUint16, typeUint32, typeUint64:
		if size > 8 {
			return nil, 0, errors.New("an integer is too long")
		}
		var n uint64
		for _, b := range raw {
			n = n<<8 | uint64(b)
		}
		return n, at, nil
	case typeInt32:
		if size > 4 {
			return nil, 0, errors.New("an integer is too long")
		}
		var n uint32
		for _, b := range raw {
			n = n<<8 | uint32(b)
		}
		return int64(int32(n)), at, nil
	case typeUint128:
		// Nothing a location needs: kept as its bytes.
		return append([]byte(nil), raw...), at, nil
	}
	return nil, 0, fmt.Errorf("unknown data type %d", kind)
}

// Locate implements Locator on a database with the layout of the "city"
// databases (GeoLite2-City, GeoIP2-City, DBIP-City-Lite): location.latitude,
// location.longitude, country.iso_code and city.names.en. An address that
// is not public is never looked up; one without coordinates is not found.
func (db *MMDB) Locate(addr netip.Addr) (Location, bool) {
	if !Public(addr) {
		return Location{}, false
	}
	value, ok, err := db.Lookup(addr)
	if err != nil || !ok {
		return Location{}, false
	}
	record, _ := value.(map[string]any)
	child := func(m map[string]any, key string) map[string]any { c, _ := m[key].(map[string]any); return c }
	location := child(record, "location")
	lat, okLat := location["latitude"].(float64)
	lon, okLon := location["longitude"].(float64)
	if !okLat || !okLon || lat < -90 || lat > 90 || lon < -180 || lon > 180 || math.IsNaN(lat) || math.IsNaN(lon) {
		return Location{}, false
	}
	out := Location{Latitude: lat, Longitude: lon}
	out.Country, _ = child(record, "country")["iso_code"].(string)
	if out.Country == "" {
		out.Country, _ = child(record, "registered_country")["iso_code"].(string)
	}
	out.City, _ = child(child(record, "city"), "names")["en"].(string)
	return out, true
}
