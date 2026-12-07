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

package bff

import (
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"

	"github.com/pabpereza/atalaya/internal/geo"
)

// GeoPoint is where a destination is (docs/bff-api.md).
type GeoPoint struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Country   string  `json:"country,omitempty"`
	City      string  `json:"city,omitempty"`
}

// GeoOrigin is where the cluster's connections leave from.
type GeoOrigin struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Label     string  `json:"label,omitempty"`
}

// Geo places the destinations of the Network view on its map. Both parts
// are optional: without a Locator no destination carries a location, and
// without an Origin the map draws the points and no arcs.
type Geo struct {
	Locator geo.Locator
	Origin  *GeoOrigin
}

// locate adds what is known about where each destination is. Only the
// address the data plane itself used is looked up (the one the egress
// proxy resolved, or the one of the flow); a destination without one, such
// as a host that was refused before it was resolved, has no location.
func (g *Geo) locate(out *NetworkDestinations) {
	if g == nil {
		return
	}
	out.Origin = g.Origin
	if g.Locator == nil {
		return
	}
	for i := range out.Items {
		item := &out.Items[i]
		addr, err := netip.ParseAddr(item.Address)
		if err != nil {
			// A destination that was asked for by address is its own address.
			if addr, err = netip.ParseAddr(item.Host); err != nil {
				continue
			}
		}
		if l, ok := g.Locator.Locate(addr); ok {
			item.Geo = &GeoPoint{Latitude: round4(l.Latitude), Longitude: round4(l.Longitude), Country: l.Country, City: l.City}
		}
	}
}

// round4 keeps four decimals, about ten metres: more than any such database knows.
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// ParseGeoOrigin reads the origin as the BFF's flag takes it:
// "<latitude>,<longitude>[,<label>]", for example "40.42,-3.70,lab (Madrid)".
// Empty: no origin.
func ParseGeoOrigin(text string) (*GeoOrigin, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	parts := strings.SplitN(text, ",", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("origin %q: want <latitude>,<longitude>[,<label>]", text)
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lon, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil || math.IsNaN(lat) || math.IsNaN(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return nil, fmt.Errorf("origin %q: latitude must be between -90 and 90 and longitude between -180 and 180", text)
	}
	origin := &GeoOrigin{Latitude: lat, Longitude: lon}
	if len(parts) == 3 {
		origin.Label = strings.TrimSpace(parts[2])
	}
	return origin, nil
}
