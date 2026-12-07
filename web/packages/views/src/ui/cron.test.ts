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

import { describeCron, describeDays, fromCron, nextRuns, parseCron, Periodicity, toCron } from './cron';

describe('parseCron', () => {
  it('accepts what the operator accepts', () => {
    for (const expression of ['* * * * *', '0 8 * * 1-5', '*/15 * * * *', '0 0 1,15 * *', '5/10 2-4 * jan-mar mon,fri', '@daily', '@hourly', '0 9 ? * *']) {
      expect(parseCron(expression)).toMatchObject({ ok: true });
    }
    const parsed = parseCron('5/20 * * * *');
    expect(parsed.ok && [...parsed.fields.minute]).toEqual([5, 25, 45]);
  });

  it('says what is wrong', () => {
    expect(parseCron('@every 5m')).toMatchObject({ ok: false, error: expect.stringMatching(/@every is not supported/) });
    expect(parseCron('0 8 * *')).toMatchObject({ ok: false, error: expect.stringMatching(/has 4/) });
    expect(parseCron('60 * * * *')).toMatchObject({ ok: false, error: expect.stringMatching(/minute must be between 0 and 59/) });
    // As in robfig/cron, the day of the week goes from 0 (Sunday) to 6.
    expect(parseCron('0 0 * * 7')).toMatchObject({ ok: false, error: expect.stringMatching(/0 is Sunday/) });
    expect(parseCron('0 0 * * 5-1')).toMatchObject({ ok: false, error: expect.stringMatching(/backwards/) });
    expect(parseCron('*/0 * * * *')).toMatchObject({ ok: false });
    expect(parseCron('TZ=UTC 0 8 * * *')).toMatchObject({ ok: false, error: expect.stringMatching(/its own field/) });
    expect(parseCron('@sometimes')).toMatchObject({ ok: false });
    expect(parseCron('')).toMatchObject({ ok: false });
  });
});

describe('describeCron', () => {
  it.each([
    ['* * * * *', 'Every minute'],
    ['*/15 * * * *', 'Every 15 minutes'],
    ['0 * * * *', 'Every hour, on the hour'],
    ['@hourly', 'Every hour, on the hour'],
    ['30 */2 * * *', 'Every 2 hours at minute 30'],
    ['0 8 * * *', 'Every day at 08:00'],
    ['@daily', 'Every day at 00:00'],
    ['0 8 * * 1-5', 'Every Monday to Friday at 08:00'],
    ['30 9 * * 1,3,5', 'Every Monday, Wednesday and Friday at 09:30'],
    ['0 10 * * 0,6', 'Every Saturday and Sunday at 10:00'],
    ['0 8,17 * * 1-5', 'Every Monday to Friday at 08:00 and 17:00'],
    ['0 6 1 * *', 'On day 1 of every month at 06:00'],
    ['0 6 1,15 * *', 'On days 1 and 15 of every month at 06:00'],
    ['0 0 1 1 *', 'On day 1 of January at 00:00'],
    ['*/10 * * * 1-5', 'Every 10 minutes, Monday to Friday'],
  ])('%s -> %s', (expression, text) => {
    expect(describeCron(expression)).toBe(text);
  });

  it('has nothing to say about an invalid expression', () => {
    expect(describeCron('nope')).toBeUndefined();
  });

  it('names days with Monday first', () => {
    expect(describeDays(new Set([0, 1, 2, 3, 4, 5, 6]))).toBe('Monday to Sunday');
    expect(describeDays(new Set([1, 2]))).toBe('Monday and Tuesday');
  });
});

describe('nextRuns', () => {
  const from = new Date('2026-12-01T10:30:00Z'); // a Tuesday

  it('finds the next times in UTC', () => {
    expect(nextRuns('0 8 * * 1-5', { from, count: 3 }).map(d => d.toISOString())).toEqual([
      '2026-12-02T08:00:00.000Z',
      '2026-12-03T08:00:00.000Z',
      '2026-12-04T08:00:00.000Z',
    ]);
    expect(nextRuns('*/15 * * * *', { from, count: 2 }).map(d => d.toISOString())).toEqual([
      '2026-12-01T10:45:00.000Z',
      '2026-12-01T11:00:00.000Z',
    ]);
    // Starts strictly after `from`.
    expect(nextRuns('30 10 * * *', { from, count: 1 })[0].toISOString()).toBe('2026-12-02T10:30:00.000Z');
  });

  it('works in the schedule time zone, across daylight saving time', () => {
    // Madrid is UTC+1 in winter and UTC+2 in summer; the clocks go forward on 28 March 2027.
    const runs = nextRuns('0 8 * * *', { from: new Date('2027-03-26T12:00:00Z'), timeZone: 'Europe/Madrid', count: 3 });
    expect(runs.map(d => d.toISOString())).toEqual(['2027-03-27T07:00:00.000Z', '2027-03-28T06:00:00.000Z', '2027-03-29T06:00:00.000Z']);
    // 02:30 does not exist that night in Madrid: that run is skipped.
    const skipped = nextRuns('30 2 * * *', { from: new Date('2027-03-27T12:00:00Z'), timeZone: 'Europe/Madrid', count: 1 });
    expect(skipped[0].toISOString()).toBe('2027-03-29T00:30:00.000Z');
  });

  it('joins the two day fields with OR when both are set, as cron does', () => {
    // Day 1 of the month, or any Friday.
    const runs = nextRuns('0 0 1 * 5', { from, count: 3 }).map(d => d.toISOString().slice(0, 10));
    expect(runs).toEqual(['2026-12-04', '2026-12-11', '2026-12-18']);
  });

  it('skips months without the day and finds rare dates', () => {
    expect(nextRuns('0 0 31 * *', { from, count: 2 }).map(d => d.toISOString().slice(0, 10))).toEqual(['2026-12-31', '2027-01-31']);
    expect(nextRuns('0 0 29 2 *', { from, count: 1 })[0].toISOString().slice(0, 10)).toBe('2028-02-29');
  });

  it('rejects an unknown time zone or expression', () => {
    expect(() => nextRuns('0 8 * * *', { timeZone: 'Mars/Olympus' })).toThrow(/Unknown time zone/);
    expect(() => nextRuns('nope')).toThrow();
  });
});

describe('the picker', () => {
  it('turns choices into expressions', () => {
    expect(toCron({ kind: 'minutes', every: 1 })).toBe('* * * * *');
    expect(toCron({ kind: 'minutes', every: 15 })).toBe('*/15 * * * *');
    expect(toCron({ kind: 'hours', every: 1, minute: 5 })).toBe('5 * * * *');
    expect(toCron({ kind: 'hours', every: 6, minute: 0 })).toBe('0 */6 * * *');
    expect(toCron({ kind: 'daily', hour: 7, minute: 30 })).toBe('30 7 * * *');
    expect(toCron({ kind: 'weekly', days: [5, 1, 2, 3, 4], hour: 8, minute: 0 })).toBe('0 8 * * 1-5');
    expect(toCron({ kind: 'weekly', days: [1, 3, 0], hour: 8, minute: 0 })).toBe('0 8 * * 0,1,3');
    expect(toCron({ kind: 'monthly', day: 15, hour: 6, minute: 0 })).toBe('0 6 15 * *');
  });

  it('reads expressions back into choices, and leaves the rest as custom', () => {
    for (const periodicity of [
      { kind: 'minutes', every: 1 },
      { kind: 'minutes', every: 20 },
      { kind: 'hours', every: 1, minute: 5 },
      { kind: 'hours', every: 4, minute: 0 },
      { kind: 'daily', hour: 7, minute: 30 },
      { kind: 'weekly', days: [1, 2, 3, 4, 5], hour: 8, minute: 0 },
      { kind: 'monthly', day: 31, hour: 23, minute: 59 },
    ] as Periodicity[]) {
      expect(fromCron(toCron(periodicity))).toEqual(periodicity);
    }
    expect(fromCron('0 8 * * mon-fri')).toEqual({ kind: 'custom', expression: '0 8 * * mon-fri' });
    expect(fromCron('*/7 * * * *')).toEqual({ kind: 'custom', expression: '*/7 * * * *' });
    expect(fromCron('@daily')).toEqual({ kind: 'custom', expression: '@daily' });
    expect(fromCron('0 0 1 1 *')).toEqual({ kind: 'custom', expression: '0 0 1 1 *' });
  });
});
