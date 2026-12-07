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

// Narrow screens: every view of the web console at the width of a phone (375 px) and of a
// tablet (768 px). It needs no cluster: the console runs on its simulated clients.
//
//   (cd web && npm run build && npm run preview --workspace @atalaya/console) &
//   node responsive.mjs                      # CONSOLE_URL=http://localhost:4173 by default
//   SCREENSHOTS=<dir> WIDTHS=375,768,1440 node responsive.mjs
//                                            # also saves <dir>/simulated-<width>-<view>.png (the ones of docs/screenshots)
//
// For each view and width it checks that the page does not scroll sideways, that nothing
// sticks out of the screen (outside a region that scrolls by itself), that every chart fits
// its frame, that the navigation reaches every view, and that axe-core finds no violation in
// the layout of a narrow screen (tables shown as cards, the folded navigation).
//
//   WIDTHS=375,768,1440   the widths (default 375,768)
//   THEMES=light,dark     the themes (default both)

import { mkdirSync } from 'node:fs';
import { axeViolations, close, CONSOLE_URL, open, report } from './lib.mjs';

const WIDTHS = (process.env.WIDTHS ?? '375,768').split(',').map(Number);
const THEMES = (process.env.THEMES ?? 'light,dark').split(',');
const shots = process.env.SCREENSHOTS;
if (shots) mkdirSync(shots, { recursive: true });
// What is kept of each width: what the screen shows, not the whole page.
const SHOTS = {
  375: ['overview', 'session', 'network', 'audit', 'navigation', 'audit-record'],
  768: ['network', 'audit'],
  1440: ['network', 'audit', 'audit-record'],
};

/** Entries of the navigation (the routes of web/packages/views/src/routes.tsx with navigation: true). */
const NAVIGATION = 12;

const VIEWS = [
  ['overview', '/'],
  ['sessions', '/sessions'],
  ['session', '/sessions/team-sre/sre-agent-x7k2p'],
  ['approvals', '/approvals'],
  ['agents', '/agents'],
  ['agent', '/agents/team-sre/sre-agent'],
  ['connectors', '/connectors'],
  ['policies', '/policies'],
  ['policies of an agent', '/policies/team-sre/sre-agent'],
  ['schedules', '/schedules'],
  ['schedule', '/schedules/team-sre/checkout-morning-report'],
  ['models', '/models'],
  ['model', '/models/anthropic'],
  ['security', '/security'],
  ['network', '/network'],
  ['usage', '/usage'],
  ['audit', '/audit'],
];

const { check, failed } = report();

/** No violation of any impact: on simulated data there is nothing of somebody else's on the page. */
async function accessible(c, who, what) {
  const violations = await axeViolations(c.page);
  check('web', who, `${what}: no accessibility violations (axe-core)`, violations.length === 0, violations.map(v => `${v.impact} ${v.id} x${v.nodes} -> ${v.sample}`).join('; '));
}

/** What is wrong with the layout of the page on screen, as a list of sentences (empty: nothing). */
const measure = () =>
  // In the page.
  (() => {
    const problems = [];
    const width = document.documentElement.clientWidth;
    const page = document.scrollingElement;
    if (page.scrollWidth > width + 1) problems.push(`the page is ${page.scrollWidth}px wide on a ${width}px screen`);
    // Inside a region that scrolls sideways by itself, being wider than the screen is the point.
    const scrolls = element => {
      for (let node = element.parentElement; node && node !== document.body; node = node.parentElement) {
        const overflow = getComputedStyle(node).overflowX;
        if ((overflow === 'auto' || overflow === 'scroll' || overflow === 'hidden') && node.scrollWidth >= node.clientWidth) return true;
      }
      return false;
    };
    const out = [];
    for (const element of document.querySelectorAll('body *')) {
      const box = element.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) continue;
      if ((box.right > width + 1 || box.left < -1) && !scrolls(element)) {
        if (element.closest('.shell-skip, .shell-sr-only, caption')) continue;
        out.push(`${element.tagName.toLowerCase()}.${String(element.className.baseVal ?? element.className).split(' ')[0]} (${Math.round(box.left)}..${Math.round(box.right)})`);
      }
    }
    if (out.length > 0) problems.push(`${out.length} elements out of the screen: ${out.slice(0, 4).join(', ')}`);
    for (const chart of document.querySelectorAll('.at-chart')) {
      const frame = chart.getBoundingClientRect();
      const drawing = chart.querySelector('svg')?.getBoundingClientRect();
      if (!drawing) problems.push('a chart is not drawn');
      else if (drawing.width > frame.width + 1) problems.push(`a chart is ${Math.round(drawing.width)}px wide in a frame of ${Math.round(frame.width)}px`);
    }
    return problems;
  })();

for (const theme of THEMES) {
  for (const width of WIDTHS) {
    const who = `${width}px/${theme}`;
    const c = await open('web', 'simulated', { simulated: true, theme, viewport: { width, height: width < 600 ? 812 : 1024 } });
    // The screenshots are taken once, in the console's own theme, with `top` (if given) at the top of the screen.
    const save = async (name, top) => {
      if (!shots || theme !== 'dark' || !(SHOTS[width] ?? []).includes(name)) return;
      await c.page.evaluate(() => window.scrollTo(0, 0));
      if (top) await c.page.locator(top).first().evaluate(element => window.scrollTo(0, element.getBoundingClientRect().top + window.scrollY - 70));
      await c.page.waitForTimeout(300);
      await c.page.screenshot({ path: `${shots}/simulated-${width}-${name}.png` });
    };

    for (const [name, path] of VIEWS) {
      await c.goto(path);
      await c.page.waitForTimeout(700);
      const problems = await c.page.evaluate(measure);
      check('web', who, `${name}: fits the screen`, problems.length === 0, problems.join('; '));
      await accessible(c, who, name);
      await save(name, name === 'network' ? '.at-section:has(.at-graph)' : undefined);
    }

    // Dialogs: a form, and the detail of an audit record.
    await c.goto('/sessions');
    await c.page.getByRole('button', { name: 'New session' }).click();
    await c.page.getByRole('dialog').waitFor();
    let problems = await c.page.evaluate(measure);
    check('web', who, 'dialog (new session): fits the screen', problems.length === 0, problems.join('; '));
    await accessible(c, who, 'dialog (new session)');
    await c.page.keyboard.press('Escape');
    await c.goto('/audit');
    await c.page.getByRole('button', { name: /^Details of the record/ }).first().click();
    await c.page.getByRole('dialog').waitFor();
    problems = await c.page.evaluate(measure);
    check('web', who, 'dialog (audit record): fits the screen', problems.length === 0, problems.join('; '));
    await accessible(c, who, 'dialog (audit record)');
    await save('audit-record');
    await c.page.keyboard.press('Escape');

    // The table of the network map, as the alternative to the graph.
    await c.goto('/network');
    await c.page.getByRole('group', { name: 'Show as' }).getByRole('button', { name: 'Table' }).click();
    problems = await c.page.evaluate(measure);
    check('web', who, 'network map as a table: fits the screen', problems.length === 0, problems.join('; '));
    await accessible(c, who, 'network map as a table');

    // The navigation: with the keyboard alone, from the top of the page to another view.
    await c.goto('/');
    const menu = c.page.getByRole('button', { name: 'Menu' });
    const folded = await menu.isVisible();
    if (folded) {
      await menu.focus();
      await c.page.keyboard.press('Enter');
    }
    const links = c.page.getByRole('navigation', { name: 'Views' }).getByRole('link');
    const visible = await links.evaluateAll(all => all.filter(link => link.getBoundingClientRect().width > 0 && link.getBoundingClientRect().right <= document.documentElement.clientWidth + 1).length);
    // Overview, Sessions, Schedules, Approvals, Agents, Models, Connectors, Policies, Security, Network, Usage, Audit.
    check('web', who, 'navigation: every view is in sight', visible === NAVIGATION, `${visible} of ${NAVIGATION} links${folded ? ', behind the Menu button' : ''}`);
    await accessible(c, who, 'navigation, open');
    await save('navigation');
    await links.filter({ hasText: 'Audit' }).click();
    await c.page.locator('.atalaya h1', { hasText: 'Audit' }).waitFor();
    const closed = !folded || !(await links.first().isVisible());
    check('web', who, 'navigation: choosing a view opens it and folds the menu again', closed && (await c.page.evaluate(() => location.hash)) === '#/audit');

    // The sign-in screen.
    await c.page.goto(`${CONSOLE_URL}/`);
    await c.page.getByRole('button', { name: 'Sign in' }).waitFor();
    problems = await c.page.evaluate(measure);
    check('web', who, 'sign-in: fits the screen', problems.length === 0, problems.join('; '));
    await accessible(c, who, 'sign-in');

    if (c.errors.length > 0) check('web', who, 'no page errors', false, c.errors.join('; '));
    await c.close();
  }
}

await close();
console.log(failed() === 0 ? '\nAll checks passed.' : `\n${failed()} checks failed.`);
process.exit(failed() === 0 ? 0 : 1);
