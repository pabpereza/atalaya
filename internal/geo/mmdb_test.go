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
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func city(w *testWriter, country, name string, lat, lon float64) int {
	return w.put(map[string]any{
		"city":     map[string]any{"geoname_id": uint32(1), "names": map[string]any{"en": name, "es": name + " (es)"}},
		"country":  map[string]any{"iso_code": country, "names": map[string]any{"en": country}},
		"location": map[string]any{"accuracy_radius": uint16(20), "latitude": lat, "longitude": lon, "time_zone": "Etc/UTC"},
	})
}

// fixture is a small "city" database with every size of record.
func fixture(t *testing.T, ipVersion, recordSize int) *MMDB {
	t.Helper()
	w := &testWriter{}
	prefixes := map[netip.Prefix]int{}
	prefixes[netip.MustParsePrefix("93.184.216.0/24")] = city(w, "US", "San Francisco", 37.77, -122.42)
	prefixes[netip.MustParsePrefix("185.60.0.0/16")] = city(w, "ES", "Madrid", 40.42, -3.70)
	// A record that shares its parts through pointers, as real databases do,
	// with a pointer as a key and a string long enough for the two-byte size.
	names := w.put(map[string]any{"en": "Tokyo"})
	iso := w.put("iso_code")
	prefixes[netip.MustParsePrefix("203.104.0.0/14")] = w.put([][2]any{
		{"city", [][2]any{{"names", pointerTo(names)}}},
		{"country", [][2]any{{pointerTo(iso), "JP"}}},
		{"location", map[string]any{"latitude": 35.68, "longitude": 139.69}},
		{"traits", map[string]any{"is_anycast": true, "note": strings.Repeat("x", 300), "weight": float32(0.5), "signed": int32(-7), "list": []any{uint32(1), "two"}, "raw": []byte{1, 2}}},
	})
	// A country-only record: no coordinates.
	prefixes[netip.MustParsePrefix("8.8.8.0/24")] = w.put(map[string]any{"country": map[string]any{"iso_code": "US"}})
	// A private range that a careless database has an entry for.
	prefixes[netip.MustParsePrefix("10.0.0.0/8")] = city(w, "ZZ", "Nowhere", 1, 1)
	if ipVersion == 6 {
		prefixes[netip.MustParsePrefix("2a00:1450::/32")] = city(w, "IE", "Dublin", 53.35, -6.26)
	}
	db, err := Parse(buildMMDB(ipVersion, recordSize, prefixes, w.data))
	if err != nil {
		t.Fatalf("ip version %d, record size %d: %v", ipVersion, recordSize, err)
	}
	return db
}

func TestLocate(t *testing.T) {
	for _, ipVersion := range []int{4, 6} {
		for _, recordSize := range []int{24, 28, 32} {
			db := fixture(t, ipVersion, recordSize)
			if db.Type != "Test-City" || db.Build != 1794355200 {
				t.Fatalf("metadata: %q %d", db.Type, db.Build)
			}
			cases := []struct {
				addr  string
				found bool
				want  Location
			}{
				{"93.184.216.34", true, Location{37.77, -122.42, "US", "San Francisco"}},
				{"93.184.216.255", true, Location{37.77, -122.42, "US", "San Francisco"}},
				{"185.60.218.35", true, Location{40.42, -3.70, "ES", "Madrid"}},
				{"203.104.153.1", true, Location{35.68, 139.69, "JP", "Tokyo"}},
				{"::ffff:185.60.218.35", true, Location{40.42, -3.70, "ES", "Madrid"}}, // IPv4-mapped
				{"93.184.217.1", false, Location{}},                                    // next to a prefix, not in it
				{"1.1.1.1", false, Location{}},                                         // not in the database
				{"8.8.8.8", false, Location{}},                                         // in it, without coordinates
				{"10.1.2.3", false, Location{}},                                        // private: never looked up
				{"127.0.0.1", false, Location{}},
				{"169.254.169.254", false, Location{}},
				{"100.64.0.1", false, Location{}},
				{"fd00::1", false, Location{}},
			}
			if ipVersion == 6 {
				cases = append(cases, struct {
					addr  string
					found bool
					want  Location
				}{"2a00:1450:4003::1", true, Location{53.35, -6.26, "IE", "Dublin"}})
			} else {
				cases = append(cases, struct {
					addr  string
					found bool
					want  Location
				}{"2a00:1450:4003::1", false, Location{}})
			}
			for _, c := range cases {
				got, ok := db.Locate(netip.MustParseAddr(c.addr))
				if ok != c.found || got != c.want {
					t.Errorf("v%d/%d bits, %s: got %+v %v, want %+v %v", ipVersion, recordSize, c.addr, got, ok, c.want, c.found)
				}
			}
		}
	}
}

func TestLookupDecodesEveryType(t *testing.T) {
	db := fixture(t, 6, 28)
	value, ok, err := db.Lookup(netip.MustParseAddr("203.104.153.1"))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	traits := value.(map[string]any)["traits"].(map[string]any)
	if traits["is_anycast"] != true || len(traits["note"].(string)) != 300 || traits["weight"] != 0.5 || traits["signed"] != int64(-7) ||
		len(traits["list"].([]any)) != 2 || traits["list"].([]any)[0] != uint64(1) || string(traits["raw"].([]byte)) != "\x01\x02" {
		t.Fatalf("traits: %#v", traits)
	}
	// The private range is in the file; Lookup finds it, Locate refuses to ask.
	if _, ok, _ := db.Lookup(netip.MustParseAddr("10.1.2.3")); !ok {
		t.Fatal("the fixture's private range is not in the tree")
	}
}

func TestParseRejectsWhatIsNotADatabase(t *testing.T) {
	w := &testWriter{}
	good := buildMMDB(6, 24, map[netip.Prefix]int{netip.MustParsePrefix("93.184.216.0/24"): city(w, "US", "X", 1, 2)}, w.data)
	if _, err := Parse(good); err != nil {
		t.Fatal(err)
	}
	bad := map[string][]byte{
		"empty":           nil,
		"not a database":  []byte("PK\x03\x04 this is something else"),
		"marker and junk": append(append([]byte{}, metadataMarker...), 0xff, 0xff),
		"truncated tree":  append(append([]byte{1, 2, 3}, metadataMarker...), good[len(good)-200:]...),
	}
	for name, data := range bad {
		if _, err := Parse(data); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCorruptDataDoesNotHang(t *testing.T) {
	// A record that points at itself: the depth limit stops it.
	w := &testWriter{}
	w.put(pointerTo(0))
	db, err := Parse(buildMMDB(4, 24, map[netip.Prefix]int{netip.MustParsePrefix("93.184.216.0/24"): 0}, w.data))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Lookup(netip.MustParseAddr("93.184.216.1")); !errors.Is(err, ErrFormat) {
		t.Fatalf("self-pointing record: %v", err)
	}
	if _, ok := db.Locate(netip.MustParseAddr("93.184.216.1")); ok {
		t.Fatal("a corrupt record was located")
	}
	// A record that points past the end of the data.
	db, _ = Parse(buildMMDB(4, 24, map[netip.Prefix]int{netip.MustParsePrefix("93.184.216.0/24"): 5000}, nil))
	if _, _, err := db.Lookup(netip.MustParseAddr("93.184.216.1")); !errors.Is(err, ErrFormat) {
		t.Fatalf("record outside the data: %v", err)
	}
}

func TestOpenMapsAFile(t *testing.T) {
	w := &testWriter{}
	data := buildMMDB(6, 28, map[netip.Prefix]int{netip.MustParsePrefix("185.60.0.0/16"): city(w, "ES", "Madrid", 40.42, -3.70)}, w.data)
	path := filepath.Join(t.TempDir(), "city.mmdb")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := db.Locate(netip.MustParseAddr("185.60.218.35")); !ok || got.City != "Madrid" {
		t.Fatalf("%+v %v", got, ok)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing.mmdb")); err == nil {
		t.Fatal("no error for a missing file")
	}
	empty := filepath.Join(t.TempDir(), "empty.mmdb")
	_ = os.WriteFile(empty, nil, 0o600)
	if _, err := Open(empty); !errors.Is(err, ErrFormat) {
		t.Fatalf("empty file: %v", err)
	}
}

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.216.34": true, "2a00:1450::1": true, "10.0.0.1": false, "172.16.5.4": false, "192.168.1.1": false,
		"127.0.0.1": false, "169.254.169.254": false, "100.64.1.1": false, "224.0.0.1": false, "0.0.0.0": false,
		"::1": false, "fe80::1": false, "fd12::1": false, "::ffff:10.0.0.1": false, "::ffff:93.184.216.34": true, "192.0.2.1": false,
	} {
		if got := Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}
