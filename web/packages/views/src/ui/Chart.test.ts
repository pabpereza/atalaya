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

import { describe, expect, it } from 'vitest';
import { Palette, timeSeriesOption } from './Chart';

const palette: Palette = {
  text: '#000', muted: '#666', border: '#ccc', surface: '#fff', raised: '#fff',
  series: ['#00f'], allow: '#0a0', deny: '#a00', approval: '#aa0', mono: 'monospace',
};
const now = Date.UTC(2026, 10, 30, 12);
const one = { series: [{ name: 'team-sre/agent', points: [[now - 60_000, 22]] as [number, number][] }] };

describe('timeSeriesOption', () => {
  it('spans the period it shows, ending now, however few the points', () => {
    const axis = (timeSeriesOption(one, palette, 'line', '24h', now) as { xAxis: { min?: number; max?: number } }).xAxis;
    expect(axis.max).toBe(now);
    expect(axis.min).toBe(now - 86_400_000);
  });

  it('leaves the axis to ECharts without a period', () => {
    const axis = (timeSeriesOption(one, palette, 'line') as { xAxis: { min?: number; max?: number } }).xAxis;
    expect(axis.min).toBeUndefined();
    expect(axis.max).toBeUndefined();
  });
});
