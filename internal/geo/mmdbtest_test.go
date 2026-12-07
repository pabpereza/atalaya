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
	"encoding/binary"
	"math"
	"net/netip"
	"sort"
)

// A writer of MaxMind DB files for the tests, written from the format's
// specification and independent of the reader's code paths where it can
// be: no database is shipped with the repository (their licences ask for
// attribution and they are tens of megabytes), so the fixtures are built
// here. It is not a general writer: prefixes must not overlap.

type pointerTo int // a pointer to an offset of the data section

type testWriter struct {
	data []byte
}

func (w *testWriter) control(kind, size int) {
	head := byte(0)
	ext := -1
	if kind > 7 {
		ext = kind - 7
	} else {
		head = byte(kind) << 5
	}
	var tail []byte
	switch {
	case size < 29:
		head |= byte(size)
	case size < 285:
		head |= 29
		tail = []byte{byte(size - 29)}
	case size < 65821:
		head |= 30
		tail = binary.BigEndian.AppendUint16(nil, uint16(size-285))
	default:
		head |= 31
		n := size - 65821
		tail = []byte{byte(n >> 16), byte(n >> 8), byte(n)}
	}
	w.data = append(w.data, head)
	if ext >= 0 {
		w.data = append(w.data, byte(ext))
	}
	w.data = append(w.data, tail...)
}

// put appends a value and returns where it starts.
func (w *testWriter) put(v any) int {
	at := len(w.data)
	switch v := v.(type) {
	case string:
		w.control(typeString, len(v))
		w.data = append(w.data, v...)
	case float64:
		w.control(typeDouble, 8)
		w.data = binary.BigEndian.AppendUint64(w.data, math.Float64bits(v))
	case float32:
		w.control(typeFloat, 4)
		w.data = binary.BigEndian.AppendUint32(w.data, math.Float32bits(v))
	case uint16:
		w.control(typeUint16, 2)
		w.data = binary.BigEndian.AppendUint16(w.data, v)
	case uint32:
		w.control(typeUint32, 4)
		w.data = binary.BigEndian.AppendUint32(w.data, v)
	case uint64:
		w.control(typeUint64, 8)
		w.data = binary.BigEndian.AppendUint64(w.data, v)
	case int32:
		w.control(typeInt32, 4)
		w.data = binary.BigEndian.AppendUint32(w.data, uint32(v))
	case bool:
		size := 0
		if v {
			size = 1
		}
		w.control(typeBoolean, size)
	case []byte:
		w.control(typeBytes, len(v))
		w.data = append(w.data, v...)
	case pointerTo:
		p := int(v)
		switch {
		case p < 2048:
			w.data = append(w.data, byte(typePointer<<5)|byte(p>>8), byte(p))
		case p < 526336:
			p -= 2048
			w.data = append(w.data, byte(typePointer<<5)|1<<3|byte(p>>16), byte(p>>8), byte(p))
		default:
			w.data = append(w.data, byte(typePointer<<5)|3<<3)
			w.data = binary.BigEndian.AppendUint32(w.data, uint32(p))
		}
	case []any:
		w.control(typeArray, len(v))
		for _, item := range v {
			w.put(item)
		}
	case map[string]any:
		w.control(typeMap, len(v))
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			w.put(k)
			w.put(v[k])
		}
	case [][2]any: // a map whose keys may be pointers, in the given order
		w.control(typeMap, len(v))
		for _, pair := range v {
			w.put(pair[0])
			w.put(pair[1])
		}
	default:
		panic("testWriter: unsupported value")
	}
	return at
}

const (
	recEmpty = 0
	recNode  = 1
	recData  = 2
)

type testRecord struct {
	kind, value int
}

// buildMMDB writes a database: the tree for the prefixes (each leading to an
// offset of the data section), the data and the metadata.
func buildMMDB(ipVersion, recordSize int, prefixes map[netip.Prefix]int, data []byte) []byte {
	nodes := [][2]testRecord{{}}
	for prefix, offset := range prefixes {
		var bits []byte
		length := prefix.Bits()
		if prefix.Addr().Is4() {
			a := prefix.Addr().As4()
			bits = a[:]
			if ipVersion == 6 {
				bits = append(make([]byte, 12), bits...)
				length += 96
			}
		} else {
			a := prefix.Addr().As16()
			bits = a[:]
		}
		node := 0
		for i := 0; i < length; i++ {
			bit := int(bits[i/8] >> (7 - uint(i%8)) & 1)
			if i == length-1 {
				nodes[node][bit] = testRecord{recData, offset}
				break
			}
			if nodes[node][bit].kind == recEmpty {
				nodes = append(nodes, [2]testRecord{})
				nodes[node][bit] = testRecord{recNode, len(nodes) - 1}
			}
			node = nodes[node][bit].value
		}
	}
	count := len(nodes)
	value := func(r testRecord) uint32 {
		switch r.kind {
		case recNode:
			return uint32(r.value)
		case recData:
			return uint32(count + 16 + r.value)
		}
		return uint32(count)
	}
	var out []byte
	for _, n := range nodes {
		l, r := value(n[0]), value(n[1])
		switch recordSize {
		case 24:
			out = append(out, byte(l>>16), byte(l>>8), byte(l), byte(r>>16), byte(r>>8), byte(r))
		case 28:
			out = append(out, byte(l>>16), byte(l>>8), byte(l), byte(l>>24)<<4|byte(r>>24)&0x0f, byte(r>>16), byte(r>>8), byte(r))
		default:
			out = binary.BigEndian.AppendUint32(out, l)
			out = binary.BigEndian.AppendUint32(out, r)
		}
	}
	out = append(out, make([]byte, 16)...)
	out = append(out, data...)
	out = append(out, metadataMarker...)
	meta := &testWriter{}
	meta.put(map[string]any{
		"binary_format_major_version": uint16(2), "binary_format_minor_version": uint16(0),
		"build_epoch": uint64(1794355200), "database_type": "Test-City", "ip_version": uint16(ipVersion),
		"node_count": uint32(count), "record_size": uint16(recordSize),
		"languages": []any{"en"}, "description": map[string]any{"en": "fixture"},
	})
	return append(out, meta.data...)
}
