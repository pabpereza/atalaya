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

// Five-field cron expressions, as the operator reads them for AgentSchedule
// (robfig/cron's standard parser): minute, hour, day of month, month
// and day of week, with lists, ranges, steps and names, plus the @hourly,
// @daily, @weekly, @monthly (and @yearly) shortcuts. @every is not accepted.
// Here they are checked, described in words and evaluated to show the next
// runs before anything is applied. The operator's status.nextScheduleTime has
// the last word.

export const MACROS: Record<string, string> = {
  '@yearly': '0 0 1 1 *',
  '@annually': '0 0 1 1 *',
  '@monthly': '0 0 1 * *',
  '@weekly': '0 0 * * 0',
  '@daily': '0 0 * * *',
  '@midnight': '0 0 * * *',
  '@hourly': '0 * * * *',
};

interface Bounds {
  name: string;
  min: number;
  max: number;
  names?: Record<string, number>;
}

const MONTH_NAMES = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
export const DAY_NAMES = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];

const BOUNDS: Bounds[] = [
  { name: 'minute', min: 0, max: 59 },
  { name: 'hour', min: 0, max: 23 },
  { name: 'day of month', min: 1, max: 31 },
  {
    name: 'month',
    min: 1,
    max: 12,
    names: Object.fromEntries(MONTH_NAMES.map((month, index) => [month.slice(0, 3).toLowerCase(), index + 1])),
  },
  {
    name: 'day of week',
    min: 0,
    max: 6,
    names: Object.fromEntries(DAY_NAMES.map((day, index) => [day.slice(0, 3).toLowerCase(), index])),
  },
];

export interface CronFields {
  minute: Set<number>;
  hour: Set<number>;
  dom: Set<number>;
  month: Set<number>;
  dow: Set<number>;
  /** The day fields were `*` or `?`: cron joins the two day fields with AND only then, with OR otherwise. */
  domStar: boolean;
  dowStar: boolean;
}

// Both shapes name every field, so that the union narrows also where strictNullChecks is off (the
// Headlamp plugin's type check).
export type Parsed =
  | { ok: true; fields: CronFields; expression: string; error?: undefined }
  | { ok: false; error: string; fields?: undefined; expression?: undefined };

function parseValue(text: string, bounds: Bounds): number {
  const named = bounds.names?.[text.toLowerCase()];
  if (named !== undefined) return named;
  if (!/^\d+$/.test(text)) throw new Error(`“${text}” is not a valid ${bounds.name}`);
  const value = Number(text);
  if (value < bounds.min || value > bounds.max) {
    const hint = bounds.name === 'day of week' ? ' (0 is Sunday)' : '';
    throw new Error(`The ${bounds.name} must be between ${bounds.min} and ${bounds.max}${hint}; got ${value}`);
  }
  return value;
}

function parseField(text: string, bounds: Bounds): { values: Set<number>; star: boolean } {
  const values = new Set<number>();
  let star = false;
  for (const part of text.split(',')) {
    if (part === '') throw new Error(`Empty item in the ${bounds.name} field`);
    const [range, stepText, extra] = part.split('/');
    if (extra !== undefined) throw new Error(`“${part}” has more than one step`);
    let low: number;
    let high: number;
    if (range === '*' || range === '?') {
      low = bounds.min;
      high = bounds.max;
      if (stepText === undefined) star = true;
    } else if (range.includes('-')) {
      const [from, to, more] = range.split('-');
      if (more !== undefined) throw new Error(`“${range}” is not a valid range`);
      low = parseValue(from, bounds);
      high = parseValue(to, bounds);
      if (low > high) throw new Error(`The range “${range}” goes backwards`);
    } else {
      low = parseValue(range, bounds);
      // "5/15" means from 5 to the end, every 15.
      high = stepText === undefined ? low : bounds.max;
    }
    let step = 1;
    if (stepText !== undefined) {
      if (!/^\d+$/.test(stepText) || Number(stepText) === 0) throw new Error(`“${stepText}” is not a valid step`);
      step = Number(stepText);
    }
    for (let value = low; value <= high; value += step) values.add(value);
  }
  return { values, star };
}

/** Checks an expression; on success, the sets of values each field allows. */
export function parseCron(input: string): Parsed {
  const expression = input.trim();
  if (expression === '') return { ok: false, error: 'Write a cron expression' };
  if (expression.startsWith('@every')) {
    return { ok: false, error: '@every is not supported: use a cron expression (one minute at the finest)' };
  }
  if (/^(CRON_)?TZ=/.test(expression)) return { ok: false, error: 'Set the time zone in its own field, not in the expression' };
  let text = expression;
  if (expression.startsWith('@')) {
    const macro = MACROS[expression.toLowerCase()];
    if (!macro) return { ok: false, error: `Unknown shortcut “${expression}”: use @hourly, @daily, @weekly or @monthly` };
    text = macro;
  }
  const parts = text.split(/\s+/);
  if (parts.length !== 5) {
    return {
      ok: false,
      error: `A cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has ${parts.length}`,
    };
  }
  try {
    const [minute, hour, dom, month, dow] = parts.map((part, index) => parseField(part, BOUNDS[index]));
    return {
      ok: true,
      expression,
      fields: {
        minute: minute.values,
        hour: hour.values,
        dom: dom.values,
        month: month.values,
        dow: dow.values,
        domStar: dom.star,
        dowStar: dow.star,
      },
    };
  } catch (error) {
    return { ok: false, error: (error as Error).message };
  }
}

// --- Words ---------------------------------------------------------------------------

const two = (value: number) => String(value).padStart(2, '0');
const time = (hour: number, minute: number) => `${two(hour)}:${two(minute)}`;

function listing(items: string[]): string {
  if (items.length <= 1) return items.join('');
  return `${items.slice(0, -1).join(', ')} and ${items[items.length - 1]}`;
}

const sorted = (values: Set<number>) => [...values].sort((a, b) => a - b);

/** Consecutive values gathered in runs: [1,2,3,5] -> [[1,3],[5,5]]. */
function runs(values: number[]): [number, number][] {
  const out: [number, number][] = [];
  for (const value of values) {
    const last = out[out.length - 1];
    if (last && value === last[1] + 1) last[1] = value;
    else out.push([value, value]);
  }
  return out;
}

/** "Monday to Friday", "Monday, Wednesday and Friday", "Saturday and Sunday" (weeks start on Monday). */
export function describeDays(days: Set<number>): string {
  const ordered = [...new Set([...days].map(day => (day === 0 ? 7 : day)))].sort((a, b) => a - b);
  const name = (day: number) => DAY_NAMES[day % 7];
  const words = runs(ordered).flatMap(([from, to]) =>
    to - from >= 2 ? [`${name(from)} to ${name(to)}`] : from === to ? [name(from)] : [name(from), name(to)]
  );
  return listing(words);
}

const ordinalDays = (days: Set<number>) => {
  const values = sorted(days);
  return values.length === 1 ? `day ${values[0]}` : `days ${listing(values.map(String))}`;
};

interface Shape {
  any: boolean;
  /** `*\/n`: every n from the start. */
  every?: number;
  values: number[];
}

function shape(text: string, bounds: Bounds, set: Set<number>): Shape {
  if (text === '*' || text === '?') return { any: true, values: sorted(set) };
  const step = text.match(/^\*\/(\d+)$/);
  if (step) return { any: false, every: Number(step[1]), values: sorted(set) };
  return { any: set.size === bounds.max - bounds.min + 1, values: sorted(set) };
}

/** The expression in words: "Every Monday to Friday at 08:00". Undefined if it is not valid. */
export function describeCron(input: string): string | undefined {
  const parsed = parseCron(input);
  if (!parsed.ok) return undefined;
  const expression = parsed.expression.startsWith('@') ? MACROS[parsed.expression.toLowerCase()] : parsed.expression;
  const parts = expression.split(/\s+/);
  const { fields } = parsed;
  const minute = shape(parts[0], BOUNDS[0], fields.minute);
  const hour = shape(parts[1], BOUNDS[1], fields.hour);
  const allDom = fields.domStar || fields.dom.size === 31;
  const allDow = fields.dowStar || fields.dow.size === 7;
  const allMonths = fields.month.size === 12;
  const months = allMonths ? '' : listing(sorted(fields.month).map(month => MONTH_NAMES[month - 1]));

  // When in the day: a frequency ("Every 15 minutes") or times of day ("08:00 and 17:30").
  let frequency: string | undefined;
  let times: string | undefined;
  if (minute.any && hour.any) frequency = 'Every minute';
  else if (minute.every && hour.any) frequency = `Every ${minute.every} minutes`;
  else if (minute.values.length === 1 && hour.any) {
    frequency = minute.values[0] === 0 ? 'Every hour, on the hour' : `Every hour at minute ${minute.values[0]}`;
  } else if (minute.values.length === 1 && hour.every) {
    frequency = `Every ${hour.every} hours at minute ${minute.values[0]}`;
  } else if (!minute.any && !hour.any && minute.values.length * hour.values.length <= 6) {
    times = listing(hour.values.flatMap(h => minute.values.map(m => time(h, m))));
  } else {
    const minutes = minute.any ? 'every minute' : minute.every ? `every ${minute.every} minutes` : `minute ${listing(minute.values.map(String))}`;
    const hours = hour.any ? 'of every hour' : hour.every ? `of every ${hour.every} hours` : `past hour ${listing(hour.values.map(String))}`;
    frequency = `At ${minutes} ${hours}`;
  }

  const dows = allDow ? '' : describeDays(fields.dow);
  const doms = allDom ? '' : ordinalDays(fields.dom);

  if (frequency) {
    let days = '';
    if (doms && dows) days = `, on ${doms} of the month and every ${dows}`;
    else if (dows) days = `, ${dows}`;
    else if (doms) days = `, on ${doms} of the month`;
    return `${frequency}${days}${months ? `, in ${months}` : ''}`;
  }
  const at = `at ${times}`;
  const inMonths = months ? ` in ${months}` : '';
  if (doms && dows) return `On ${doms} of ${months || 'every month'} and every ${dows}, ${at}`;
  if (doms) return `On ${doms} of ${months || 'every month'} ${at}`;
  if (dows) return `Every ${dows}${inMonths} ${at}`;
  return `Every day${inMonths} ${at}`;
}

// --- Next runs -----------------------------------------------------------------------

const formatters = new Map<string, Intl.DateTimeFormat>();

function formatter(timeZone: string): Intl.DateTimeFormat {
  let found = formatters.get(timeZone);
  if (!found) {
    found = new Intl.DateTimeFormat('en-US', {
      timeZone,
      hourCycle: 'h23',
      year: 'numeric',
      month: 'numeric',
      day: 'numeric',
      hour: 'numeric',
      minute: 'numeric',
    });
    formatters.set(timeZone, found);
  }
  return found;
}

/** Whether the browser knows the IANA time zone. */
export function validTimeZone(timeZone: string): boolean {
  try {
    formatter(timeZone);
    return true;
  } catch {
    return false;
  }
}

/** The wall-clock time of an instant in a time zone, as milliseconds of a UTC date with those fields. */
function wallClock(instant: number, timeZone: string): number {
  const parts: Record<string, number> = {};
  for (const part of formatter(timeZone).formatToParts(new Date(instant))) {
    if (part.type !== 'literal') parts[part.type] = Number(part.value);
  }
  return Date.UTC(parts.year, parts.month - 1, parts.day, parts.hour % 24, parts.minute);
}

/** The instant a wall-clock time happens in a time zone; undefined if the clock skips it (a DST jump). */
function instantOf(wall: number, timeZone: string): number | undefined {
  let guess = wall - (wallClock(wall, timeZone) - wall);
  guess = wall - (wallClock(guess, timeZone) - guess);
  return wallClock(guess, timeZone) === wall ? guess : undefined;
}

function dayMatches(fields: CronFields, date: Date): boolean {
  const dom = fields.dom.has(date.getUTCDate());
  const dow = fields.dow.has(date.getUTCDay());
  return fields.domStar || fields.dowStar ? dom && dow : dom || dow;
}

/**
 * The next `count` times the expression is due after `from`, in `timeZone`
 * (UTC by default). Throws when the expression or the time zone are not valid.
 */
export function nextRuns(input: string, options: { from?: Date; timeZone?: string; count?: number } = {}): Date[] {
  const parsed = parseCron(input);
  if (!parsed.ok) throw new Error(parsed.error);
  const timeZone = options.timeZone || 'UTC';
  if (!validTimeZone(timeZone)) throw new Error(`Unknown time zone “${timeZone}”`);
  const { fields } = parsed;
  const from = (options.from ?? new Date()).getTime();
  const count = options.count ?? 3;
  const out: Date[] = [];
  let wall = wallClock(from, timeZone) + 60_000;
  // Five years is enough for anything that runs at all (29 February on a Monday, say).
  const end = wall + 5 * 366 * 86400e3;
  while (out.length < count && wall < end) {
    const date = new Date(wall);
    const [year, month, day, hour] = [date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate(), date.getUTCHours()];
    if (!fields.month.has(month + 1)) wall = Date.UTC(year, month + 1, 1);
    else if (!dayMatches(fields, date)) wall = Date.UTC(year, month, day + 1);
    else if (!fields.hour.has(hour)) wall = Date.UTC(year, month, day, hour + 1);
    else if (!fields.minute.has(date.getUTCMinutes())) wall += 60_000;
    else {
      const instant = instantOf(wall, timeZone);
      if (instant !== undefined && instant > from) out.push(new Date(instant));
      wall += 60_000;
    }
  }
  return out;
}

/** "Mon 2 Dec, 08:00" in the given time zone. */
export function formatRun(date: Date, timeZone = 'UTC'): string {
  return new Intl.DateTimeFormat('en-GB', {
    timeZone,
    weekday: 'short',
    day: 'numeric',
    month: 'short',
    year: date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }).format(date);
}

// --- The friendly picker -------------------------------------------------------------

/** How often, as the schedule form asks it. Anything else is a custom expression. */
export type Periodicity =
  | { kind: 'minutes'; every: number }
  | { kind: 'hours'; every: number; minute: number }
  | { kind: 'daily'; hour: number; minute: number }
  | { kind: 'weekly'; days: number[]; hour: number; minute: number }
  | { kind: 'monthly'; day: number; hour: number; minute: number }
  | { kind: 'custom'; expression: string };

/** Steps that divide the hour and the day evenly: other steps would leave an odd gap at the turn. */
export const MINUTE_STEPS = [1, 2, 3, 4, 5, 6, 10, 12, 15, 20, 30];
export const HOUR_STEPS = [1, 2, 3, 4, 6, 8, 12];

function daysField(days: number[]): string {
  const values = [...new Set(days)].sort((a, b) => a - b);
  if (values.length === 0) return '*';
  return runs(values)
    .map(([from, to]) => (to - from >= 2 ? `${from}-${to}` : from === to ? `${from}` : `${from},${to}`))
    .join(',');
}

export function toCron(periodicity: Periodicity): string {
  switch (periodicity.kind) {
    case 'minutes':
      return periodicity.every <= 1 ? '* * * * *' : `*/${periodicity.every} * * * *`;
    case 'hours':
      return `${periodicity.minute} ${periodicity.every <= 1 ? '*' : `*/${periodicity.every}`} * * *`;
    case 'daily':
      return `${periodicity.minute} ${periodicity.hour} * * *`;
    case 'weekly':
      return `${periodicity.minute} ${periodicity.hour} * * ${daysField(periodicity.days)}`;
    case 'monthly':
      return `${periodicity.minute} ${periodicity.hour} ${periodicity.day} * *`;
    case 'custom':
      return periodicity.expression.trim();
  }
}

const single = (text: string, min: number, max: number) => {
  if (!/^\d+$/.test(text)) return undefined;
  const value = Number(text);
  return value >= min && value <= max ? value : undefined;
};

/** The picker's reading of an expression; `custom` when it is not one of its shapes. */
export function fromCron(input: string): Periodicity {
  const expression = input.trim();
  const custom: Periodicity = { kind: 'custom', expression };
  const parsed = parseCron(expression);
  if (!parsed.ok || expression.startsWith('@')) return custom;
  const [minute, hour, dom, month, dow] = expression.split(/\s+/);
  if (month !== '*') return custom;
  const step = (text: string) => text.match(/^\*\/(\d+)$/)?.[1];
  const m = single(minute, 0, 59);
  const h = single(hour, 0, 23);
  if (dom === '*' && dow === '*') {
    if (hour === '*' && minute === '*') return { kind: 'minutes', every: 1 };
    const everyMinutes = step(minute);
    if (hour === '*' && everyMinutes && MINUTE_STEPS.includes(Number(everyMinutes))) return { kind: 'minutes', every: Number(everyMinutes) };
    if (m !== undefined && hour === '*') return { kind: 'hours', every: 1, minute: m };
    const everyHours = step(hour);
    if (m !== undefined && everyHours && HOUR_STEPS.includes(Number(everyHours))) return { kind: 'hours', every: Number(everyHours), minute: m };
    if (m !== undefined && h !== undefined) return { kind: 'daily', hour: h, minute: m };
    return custom;
  }
  if (m === undefined || h === undefined) return custom;
  if (dom === '*' && !dow.includes('/') && !/[a-z]/i.test(dow)) {
    return { kind: 'weekly', days: sorted(parsed.fields.dow), hour: h, minute: m };
  }
  const day = single(dom, 1, 31);
  if (dow === '*' && day !== undefined) return { kind: 'monthly', day, hour: h, minute: m };
  return custom;
}
