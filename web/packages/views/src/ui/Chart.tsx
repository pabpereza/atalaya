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

// Apache ECharts wrapper. Only the chart types the views use are registered, so
// the bundle carries just those. The SVG renderer keeps text sharp and needs no
// canvas.
//
// There is one chart theme, and it is derived from the same tokens as the rest
// of the views (styles.css, `--at-*`): whatever colors the shell gives the
// views, the charts follow.

import { BarChart, GraphChart, LineChart, LinesChart, SankeyChart, ScatterChart } from 'echarts/charts';
import { GridComponent, LegendComponent, TooltipComponent } from 'echarts/components';
import * as echarts from 'echarts/core';
import { SVGRenderer } from 'echarts/renderers';
import React from 'react';
import { TimeRange, TimeSeries } from '../bff/types';
import { useHost } from '../host';

echarts.use([BarChart, GraphChart, LineChart, LinesChart, SankeyChart, ScatterChart, GridComponent, LegendComponent, TooltipComponent, SVGRenderer]);

export type ChartOption = Parameters<echarts.ECharts['setOption']>[0];

export interface Palette {
  text: string;
  muted: string;
  border: string;
  surface: string;
  /** Raised surface: tooltips. */
  raised: string;
  series: string[];
  allow: string;
  deny: string;
  approval: string;
  /** Font of identifiers (hosts, rules) on an axis. */
  mono: string;
}

// What the tokens are when no stylesheet says otherwise (the defaults of styles.css): colors
// that keep their contrast on both themes and stay apart for the common forms of color
// blindness (blue, orange, purple, teal).
const DEFAULTS: Record<'light' | 'dark', Palette> = {
  light: {
    text: '#1b1f24',
    muted: '#57606a',
    border: '#d0d7de',
    surface: '#ffffff',
    raised: '#ffffff',
    series: ['#0b5cad', '#c2410c', '#7c3aed', '#0f766e', '#a16207', '#be185d'],
    allow: '#0b5cad',
    deny: '#c2410c',
    approval: '#7c3aed',
    mono: 'monospace',
  },
  dark: {
    text: '#e6edf3',
    muted: '#a3adb8',
    border: '#444c56',
    surface: '#1c2128',
    raised: '#262c36',
    series: ['#6cb6ff', '#fb923c', '#c4b5fd', '#5eead4', '#fcd34d', '#f9a8d4'],
    allow: '#6cb6ff',
    deny: '#fb923c',
    approval: '#c4b5fd',
    mono: 'monospace',
  },
};

/** The palette as the tokens in force on `root` give it. */
function readPalette(root: Element | null, theme: 'light' | 'dark'): Palette {
  const defaults = DEFAULTS[theme];
  if (!root || typeof getComputedStyle === 'undefined') return defaults;
  const style = getComputedStyle(root);
  const token = (name: string, fallback: string) => style.getPropertyValue(name).trim() || fallback;
  return {
    text: token('--at-text', defaults.text),
    muted: token('--at-muted', defaults.muted),
    border: token('--at-border', defaults.border),
    surface: token('--at-surface', defaults.surface),
    raised: token('--at-surface-2', defaults.raised),
    series: defaults.series.map((fallback, index) => token(`--at-chart-${index + 1}`, fallback)),
    allow: token('--at-allow', defaults.allow),
    deny: token('--at-deny', defaults.deny),
    approval: token('--at-hold', defaults.approval),
    mono: token('--at-mono', defaults.mono),
  };
}

const PaletteContext = React.createContext<Palette | null>(null);

/**
 * Reads the chart palette from the tokens on the views' root element, again whenever the
 * shell changes its theme. It is read after the change is on the page, not while rendering.
 */
export function PaletteProvider(props: { root: Element | null; children: React.ReactNode }) {
  const { theme, themeTokens } = useHost();
  const [palette, setPalette] = React.useState<Palette>(DEFAULTS[theme]);
  React.useEffect(() => {
    const next = readPalette(props.root, theme);
    setPalette(previous => (JSON.stringify(previous) === JSON.stringify(next) ? previous : next));
  }, [props.root, theme, themeTokens]);
  return <PaletteContext.Provider value={palette}>{props.children}</PaletteContext.Provider>;
}

export function usePalette(): Palette {
  const { theme } = useHost();
  return React.useContext(PaletteContext) ?? DEFAULTS[theme];
}

/** Color of a series named after a verdict; other names take the palette in order. */
export function verdictColor(palette: Palette, name: string): string | undefined {
  if (name === 'allow' || name === 'allowed') return palette.allow;
  if (name === 'deny' || name === 'denied') return palette.deny;
  if (name === 'approval') return palette.approval;
  return undefined;
}

const SERIES_LABEL: Record<string, string> = {
  allow: 'Allowed',
  allowed: 'Allowed',
  deny: 'Denied',
  denied: 'Blocked',
  approval: 'Held for approval',
};

/** The same color with another opacity. Understands what the tokens hold: #rgb, #rrggbb and rgb()/rgba(). */
export function withAlpha(color: string, alpha: number): string {
  const hex = color.match(/^#([0-9a-f]{3}|[0-9a-f]{6})$/i);
  if (hex) {
    const digits = hex[1].length === 3 ? [...hex[1]].map(d => d + d).join('') : hex[1];
    const [r, g, b] = [0, 2, 4].map(index => parseInt(digits.slice(index, index + 2), 16));
    return `rgba(${r}, ${g}, ${b}, ${alpha})`;
  }
  const rgb = color.match(/^rgba?\(\s*([\d.]+)[\s,]+([\d.]+)[\s,]+([\d.]+)/i);
  return rgb ? `rgba(${rgb[1]}, ${rgb[2]}, ${rgb[3]}, ${alpha})` : color;
}

const fade = (color: string, from: number, to: number) => ({
  type: 'linear' as const,
  x: 0,
  y: 0,
  x2: 0,
  y2: 1,
  colorStops: [
    { offset: 0, color: withAlpha(color, from) },
    { offset: 1, color: withAlpha(color, to) },
  ],
});

/** Hatching over what was denied: told apart from what was allowed by more than its color. */
const hatch = (palette: Palette) => ({
  symbol: 'rect',
  color: withAlpha(palette.surface, 0.42),
  dashArrayX: [1, 0],
  dashArrayY: [2, 4],
  rotation: -Math.PI / 4,
});

/** The parts every chart shares: tooltip, axes and legend, in the colors of the palette. */
export function chartTheme(palette: Palette) {
  return {
    tooltip: {
      backgroundColor: palette.raised,
      borderColor: palette.border,
      borderWidth: 1,
      padding: [8, 10],
      textStyle: { color: palette.text, fontSize: 12.5 },
      extraCssText: 'border-radius: 8px; box-shadow: 0 8px 24px rgba(0, 0, 0, 0.28);',
    },
    axis: {
      axisLine: { lineStyle: { color: palette.border } },
      axisTick: { show: false },
      axisLabel: { color: palette.muted, fontSize: 11.5 },
    },
    splitLine: { lineStyle: { color: palette.border, opacity: 0.45, type: [2, 4] as number[] } },
    legend: {
      bottom: 0,
      itemGap: 18,
      itemWidth: 10,
      itemHeight: 10,
      icon: 'roundRect',
      textStyle: { color: palette.muted, fontSize: 12.5 },
    },
  };
}

// The grid keeps the axis labels inside the chart, whatever their length.
const grid = (box: { left: number; right: number; top: number; bottom: number }) => ({
  ...box,
  outerBoundsMode: 'same' as const,
  outerBoundsContain: 'axisLabel' as const,
});

/** The width a chart is taken to have until it is measured. */
export const DEFAULT_WIDTH = 720;

/** What a click on a chart landed on. */
export interface ChartPick {
  /** `node` or `edge` in a graph; absent in the other charts. */
  dataType?: string;
  /** The `id` of the item, when the option gave it one. */
  id?: string;
  name?: string;
}

export function Chart(props: {
  /** The option, or a function that gives it for the width the chart has: how much of a name fits depends on it. */
  option: ChartOption | ((width: number) => ChartOption);
  /** What the chart shows, for assistive technology. */
  label: string;
  /** In pixels; a function gives it for the width the chart has. */
  height?: number | ((width: number) => number);
  /**
   * Called with what was clicked. An extra for the pointer only: whatever it does must also be
   * within reach of a control next to the chart, because the drawing itself takes no focus.
   */
  onPick?(picked: ChartPick): void;
}) {
  const ref = React.useRef<HTMLDivElement>(null);
  const chart = React.useRef<echarts.ECharts | null>(null);
  const palette = usePalette();
  const onPick = React.useRef(props.onPick);
  onPick.current = props.onPick;
  // Without layout (tests) the chart is taken to be as wide as a section on a desktop.
  const [width, setWidth] = React.useState(DEFAULT_WIDTH);

  React.useEffect(() => {
    if (!ref.current) return;
    const instance = echarts.init(ref.current, undefined, { renderer: 'svg' });
    chart.current = instance;
    instance.on('click', event => {
      const data = event.data as { id?: unknown } | undefined;
      onPick.current?.({ dataType: event.dataType, id: typeof data?.id === 'string' ? data.id : undefined, name: event.name });
    });
    const element = ref.current;
    const measure = () => {
      const measured = element.clientWidth;
      if (measured > 0) setWidth(previous => (Math.abs(previous - measured) < 1 ? previous : measured));
    };
    measure();
    const observer =
      typeof ResizeObserver === 'undefined'
        ? undefined
        : new ResizeObserver(() => {
            instance.resize();
            measure();
          });
    observer?.observe(element);
    return () => {
      observer?.disconnect();
      instance.dispose();
      chart.current = null;
    };
  }, []);

  const { option } = props;
  React.useEffect(() => {
    // ECharts measures labels on a canvas, which cannot resolve "inherit": give it the actual font.
    const fontFamily = (ref.current && getComputedStyle(ref.current).fontFamily) || 'sans-serif';
    chart.current?.setOption(
      {
        color: palette.series,
        textStyle: { color: palette.text, fontFamily },
        animation: false,
        ...(typeof option === 'function' ? option(width) : option),
      },
      true
    );
  }, [option, palette, width]);

  return (
    <div
      ref={ref}
      className="at-chart"
      role="img"
      aria-label={props.label}
      style={{ height: typeof props.height === 'function' ? props.height(width) : props.height ?? 260 }}
    />
  );
}

const RANGE_MS: Record<TimeRange, number> = { '1h': 3_600_000, '6h': 21_600_000, '24h': 86_400_000, '7d': 604_800_000 };

/**
 * Option for a time series chart: stacked bars, or lines over a fading area. With the period it shows,
 * the time axis spans that period, ending now: with few points ECharts would otherwise centre the axis
 * on them and draw hours that have not come yet.
 */
export function timeSeriesOption(data: TimeSeries, palette: Palette, kind: 'bar' | 'line' = 'bar', range?: TimeRange, now = Date.now()): ChartOption {
  const theme = chartTheme(palette);
  const all = data.series ?? [];
  const span = range ? { min: now - RANGE_MS[range], max: now } : {};
  return {
    tooltip: { trigger: 'axis', axisPointer: { type: kind === 'bar' ? 'shadow' : 'line', lineStyle: { color: palette.muted }, shadowStyle: { color: withAlpha(palette.muted, 0.12) } }, ...theme.tooltip },
    // Many series: the legend stays on one line and pages, instead of growing over the chart.
    legend: { ...theme.legend, type: all.length > 4 ? ('scroll' as const) : ('plain' as const), pageIconColor: palette.muted, pageTextStyle: { color: palette.muted } },
    grid: grid({ left: 8, right: 16, top: 16, bottom: 36 }),
    xAxis: { type: 'time', ...span, ...theme.axis, splitLine: { show: false } },
    yAxis: { type: 'value', minInterval: 1, ...theme.axis, axisLine: { show: false }, splitLine: theme.splitLine },
    series: all.map((series, index) => {
      const color = verdictColor(palette, series.name) ?? palette.series[index % palette.series.length];
      const denied = series.name === 'deny' || series.name === 'denied';
      return {
        name: SERIES_LABEL[series.name] ?? series.name,
        type: kind,
        stack: kind === 'bar' ? 'total' : undefined,
        // A few points are drawn as points too: the line between them is only a guide.
        showSymbol: kind === 'line' && series.points.length <= 12,
        symbolSize: 6,
        smooth: kind === 'line' ? 0.3 : undefined,
        smoothMonotone: kind === 'line' ? ('x' as const) : undefined,
        barMaxWidth: 18,
        // Series whose intervals do not line up would otherwise leave bars a pixel wide.
        barMinWidth: 4,
        data: series.points,
        itemStyle: kind === 'bar' ? { color: fade(color, 1, 0.72), decal: denied ? hatch(palette) : undefined } : { color },
        lineStyle: { color, width: 2 },
        areaStyle: kind === 'line' ? { color: fade(color, all.length > 3 ? 0.16 : 0.32, 0) } : undefined,
        emphasis: { focus: 'series' as const },
      };
    }),
  };
}

/** The largest `limit` items of a breakdown, and how many there are in all. */
export function largest<T extends { value: number }>(items: T[], limit: number): { items: T[]; total: number } {
  return { items: [...items].sort((a, b) => b.value - a.value).slice(0, limit), total: items.length };
}

/** Height of a horizontal bar chart with that many bars. */
export const barsHeight = (bars: number) => 34 + 26 * Math.max(bars, 2);

/** Option for a horizontal bar chart of a breakdown, largest first. */
export function breakdownOption(items: { key: string; value: number }[], palette: Palette, color?: string): ChartOption {
  const theme = chartTheme(palette);
  const sorted = [...items].sort((a, b) => a.value - b.value);
  const fill = color ?? palette.deny;
  return {
    tooltip: { trigger: 'axis', axisPointer: { type: 'shadow', shadowStyle: { color: withAlpha(palette.muted, 0.12) } }, ...theme.tooltip },
    grid: grid({ left: 8, right: 40, top: 8, bottom: 8 }),
    xAxis: { type: 'value', minInterval: 1, ...theme.axis, axisLine: { show: false }, splitLine: theme.splitLine },
    yAxis: {
      type: 'category',
      data: sorted.map(item => item.key),
      ...theme.axis,
      axisLabel: { color: palette.text, fontFamily: palette.mono, fontSize: 11.5, width: 210, overflow: 'truncate' },
    },
    series: [
      {
        type: 'bar',
        barMaxWidth: 16,
        data: sorted.map(item => item.value),
        itemStyle: {
          color: { type: 'linear', x: 0, y: 0, x2: 1, y2: 0, colorStops: [{ offset: 0, color: withAlpha(fill, 0.55) }, { offset: 1, color: fill }] },
          borderRadius: [0, 3, 3, 0],
        },
        label: { show: true, position: 'right', color: palette.text, fontSize: 11.5 },
      },
    ],
  };
}

/**
 * A figure's recent course, drawn small next to it. Decoration: the figure itself says the
 * number, so the line is hidden from assistive technology. It takes the color of its context.
 */
export function Sparkline(props: { points: number[] }) {
  const id = React.useId().replace(/[^a-zA-Z0-9]/g, '');
  const { points } = props;
  if (points.length < 2) return null;
  const width = 84;
  const height = 30;
  const max = Math.max(...points, 0);
  const min = Math.min(...points, 0);
  const span = max - min || 1;
  const x = (index: number) => (index / (points.length - 1)) * width;
  const y = (value: number) => height - 2 - ((value - min) / span) * (height - 5);
  const line = points.map((value, index) => `${index === 0 ? 'M' : 'L'}${x(index).toFixed(1)} ${y(value).toFixed(1)}`).join(' ');
  return (
    <svg className="at-spark" viewBox={`0 0 ${width} ${height}`} aria-hidden="true" focusable="false" preserveAspectRatio="none">
      <defs>
        <linearGradient id={`spark-${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="currentColor" stopOpacity="0.38" />
          <stop offset="1" stopColor="currentColor" stopOpacity="0" />
        </linearGradient>
      </defs>
      <path d={`${line} L${width} ${height} L0 ${height} Z`} fill={`url(#spark-${id})`} />
      <path d={line} fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" strokeLinecap="round" vectorEffect="non-scaling-stroke" />
    </svg>
  );
}
