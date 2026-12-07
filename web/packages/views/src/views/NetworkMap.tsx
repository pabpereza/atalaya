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

import { NetworkDestinations } from '../bff/types';
import { Chart, ChartOption, usePalette } from '../ui/Chart';

type Located = NetworkDestinations['items'][number] & { geo: NonNullable<NetworkDestinations['items'][number]['geo']> };

const hasGeo = (item: NetworkDestinations['items'][number]): item is Located =>
  typeof item.geo?.latitude === 'number' && typeof item.geo?.longitude === 'number';

/**
 * Option of the plot by location: destinations as points on a longitude/latitude grid, and an
 * arc from where the cluster's connections leave to each of them, colored by verdict. It
 * draws no coastlines: a base map is an asset of several hundred kilobytes (docs/bff-api.md).
 */
export function mapOption(data: NetworkDestinations, palette: ReturnType<typeof usePalette>): ChartOption {
  const located = data.items.filter(hasGeo);
  const color = (item: Located) => (item.denied > 0 ? palette.deny : palette.allow);
  const axis = {
    type: 'value' as const,
    axisLine: { show: false },
    axisTick: { show: false },
    axisLabel: { color: palette.muted },
    splitLine: { lineStyle: { color: palette.border, opacity: 0.5 } },
  };
  const origin = data.origin;
  return {
    tooltip: {
      trigger: 'item',
      backgroundColor: palette.surface,
      borderColor: palette.border,
      textStyle: { color: palette.text },
    },
    grid: { left: 8, right: 16, top: 12, bottom: 8, containLabel: true },
    xAxis: { ...axis, min: -180, max: 180, interval: 60, name: 'Longitude' },
    yAxis: { ...axis, min: -90, max: 90, interval: 30, name: 'Latitude' },
    series: [
      ...(origin
        ? [
            {
              type: 'lines' as const,
              coordinateSystem: 'cartesian2d' as const,
              silent: true,
              data: located.map(item => ({
                coords: [
                  [origin.longitude, origin.latitude],
                  [item.geo.longitude, item.geo.latitude],
                ],
                lineStyle: { color: color(item), width: 1 + Math.min(4, Math.log10(1 + item.allowed + item.denied)), opacity: 0.7, curveness: 0.25 },
              })),
            },
            {
              type: 'scatter' as const,
              symbol: 'diamond',
              symbolSize: 14,
              itemStyle: { color: palette.series[3] },
              data: [{ name: origin.label ?? 'Cluster', value: [origin.longitude, origin.latitude] }],
              label: { show: true, position: 'right' as const, formatter: '{b}', color: palette.text },
            },
          ]
        : []),
      {
        type: 'scatter' as const,
        symbolSize: 10,
        data: located.map(item => ({
          name: `${item.host}:${item.port}${item.geo.city || item.geo.country ? ` (${[item.geo.city, item.geo.country].filter(Boolean).join(', ')})` : ''} · ${item.allowed} allowed, ${item.denied} blocked`,
          value: [item.geo.longitude, item.geo.latitude],
          itemStyle: { color: color(item) },
        })),
      },
    ],
  };
}

/** Whether the backend placed any destination: it does only when it runs with a geolocation database. */
export const hasLocations = (data: NetworkDestinations | undefined) => (data?.items ?? []).some(hasGeo);

/**
 * The destinations the backend has placed, by longitude and latitude. Drawn only when the
 * backend sends locations (docs/bff-api.md, "Location of destinations"); the views never make
 * one up, and the graph of the Network view (NetworkGraph.tsx) does not need them.
 */
export function DestinationsMap(props: { data: NetworkDestinations }) {
  const palette = usePalette();
  const located = props.data.items.filter(hasGeo);
  if (located.length === 0) return null;
  const blocked = located.filter(item => item.denied > 0).length;
  return (
    <Chart
      label={`${located.length} of the ${props.data.items.length} destinations by longitude and latitude; ${blocked} of them with blocked connections. The table of destinations lists them all.`}
      height={320}
      option={mapOption(props.data, palette)}
    />
  );
}
