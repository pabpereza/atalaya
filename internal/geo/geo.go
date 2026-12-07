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

// Package geo tells where an IP address is, for the map of the Network
// view (docs/bff-api.md). The lookup is local: a database file mounted in
// the BFF and read in process. No address is ever sent to a service.
package geo

import "net/netip"

// Location is where an address is, as the database has it.
type Location struct {
	// Latitude and Longitude in degrees (WGS 84).
	Latitude, Longitude float64
	// Country is the ISO 3166-1 alpha-2 code; City a name in English. Either
	// may be empty.
	Country, City string
}

// Locator resolves an address to a location. The second result is false
// when the address is not in the database or has no coordinates there.
type Locator interface {
	Locate(addr netip.Addr) (Location, bool)
}

// notPublic are the ranges that are nowhere on a map, besides those the
// standard library already tells (private, loopback, link-local,
// multicast, unspecified).
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (RFC 6598)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

// Public tells whether an address is one of the internet's: only those are
// looked up. The addresses of the cluster and of private networks have no
// place on a map, and looking them up would only find whatever a database
// happens to say about them.
func Public(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
