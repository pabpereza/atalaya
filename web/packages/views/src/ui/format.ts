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

/** "3m", "2h", "5d": how long ago `time` was, compact as in kubectl. */
export function age(time: string | undefined, now = Date.now()): string {
  if (!time) return '—';
  return duration(now - new Date(time).getTime());
}

export function duration(ms: number): string {
  const seconds = Math.max(0, Math.round(ms / 1000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `${hours}h`;
  return `${Math.floor(hours / 24)}d`;
}

export function dateTime(time: string | undefined): string {
  if (!time) return '—';
  const date = new Date(time);
  return Number.isNaN(date.getTime()) ? time : date.toLocaleString('en-GB', { hour12: false });
}

export function clock(time: string | undefined): string {
  if (!time) return '';
  const date = new Date(time);
  return Number.isNaN(date.getTime()) ? time : date.toLocaleTimeString('en-GB', { hour12: false });
}

export function number(value: number | undefined): string {
  return value === undefined ? '—' : value.toLocaleString('en-GB');
}

export function bytes(value: number | undefined): string {
  if (value === undefined) return '—';
  const units = ['B', 'kB', 'MB', 'GB', 'TB'];
  let amount = value;
  let unit = 0;
  while (amount >= 1000 && unit < units.length - 1) {
    amount /= 1000;
    unit++;
  }
  return `${amount >= 10 || unit === 0 ? Math.round(amount) : amount.toFixed(1)} ${units[unit]}`;
}

export function euros(value: string | number | undefined): string {
  if (value === undefined || value === '') return '—';
  const amount = Number(value);
  return Number.isNaN(amount) ? String(value) : `${amount.toFixed(2)} €`;
}

/** "94 ms", "16.7 s", "2m 5s": how long something took. */
export function elapsed(ms: number | undefined): string {
  if (ms === undefined) return '';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  const seconds = Math.round(ms / 1000);
  return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
}

/**
 * A count as the metrics backend gives it over a period: a whole number, although the
 * backend works it out from rates and may answer with a fraction.
 */
export function whole(value: number | undefined): string {
  return value === undefined ? '—' : Math.round(value).toLocaleString('en-GB');
}

/** Pretty-prints a JSON object carried in a string; returns the text as is if it is not JSON. */
export function prettyJson(text: string | undefined): string {
  if (!text) return '';
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

/** "1 agent", "3 agents". */
export function count(amount: number, noun: string): string {
  return `${amount} ${noun}${amount === 1 ? '' : 's'}`;
}
