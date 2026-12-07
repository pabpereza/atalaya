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

// Automatic accessibility check (axe-core) of the views, in both consoles and both themes:
// the nine views, a session, an agent, and the dialogs of the Must flows. In Headlamp only
// the Atalaya views are checked: Headlamp's own navigation is not this project's.
//
//   node a11y.mjs                    exits non-zero on any serious or critical violation
//   A11Y_OUT=file.json node a11y.mjs also writes every violation found
//   SCREENSHOTS=dir node a11y.mjs    also saves two views of the Headlamp plugin in the dark theme (session, network)
//
// Needs the lab resources of setup.sh and at least one session in console-demo (flows.mjs
// leaves one). See lib.mjs for the addresses and tokens.

import { readFileSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { close, CONSOLES, NAMESPACE, open } from './lib.mjs';

const require = createRequire(import.meta.url);
const axeSource = readFileSync(require.resolve('axe-core/axe.min.js'), 'utf8');
const axeVersion = require('axe-core/package.json').version;

const VIEWS = [
  ['overview', '/'],
  ['sessions', '/sessions'],
  ['approvals', '/approvals'],
  ['agents', '/agents'],
  ['security', '/security'],
  ['network', '/network'],
  ['usage', '/usage'],
  ['connectors', '/connectors'],
  ['policies', '/policies'],
  ['policies of an agent', `/policies/${NAMESPACE}/reference`],
  ['schedules', '/schedules'],
  ['models', '/models'],
  ['model', '/models/demo-llm'],
  ['audit', '/audit'],
  ['agent', `/agents/${NAMESPACE}/reference`],
];

const found = [];

const shots = process.env.SCREENSHOTS;

async function audit(c, theme, name) {
  // With SCREENSHOTS, the dark theme is kept too (flows.mjs takes the light one).
  if (shots && c.kind !== 'web' && theme === 'dark' && ['session', 'network'].includes(name)) {
    await c.page.screenshot({ path: `${shots}/${c.kind === 'web' ? 'console' : 'headlamp'}-${name}-dark.png` });
  }
  // Evaluated through the browser's debugging protocol, so the page's content security policy does not matter.
  await c.page.evaluate(axeSource);
  const result = await c.page.evaluate(async scoped => {
    const context = scoped ? { include: [['.atalaya']] } : document;
    const { violations } = await window.axe.run(context, { resultTypes: ['violations'] });
    return violations.map(v => ({
      id: v.id,
      impact: v.impact,
      help: v.help,
      nodes: v.nodes.length,
      sample: v.nodes[0]?.target.join(' '),
      summary: v.nodes[0]?.failureSummary?.split('\n').slice(0, 3).join(' '),
    }));
  }, c.kind === 'headlamp');
  for (const violation of result) found.push({ console: c.kind, theme, view: name, ...violation });
  const grave = result.filter(v => v.impact === 'serious' || v.impact === 'critical');
  console.log(`${grave.length === 0 ? 'PASS' : 'FAIL'}  [${c.kind}/${theme}] ${name}: ${result.length} violation(s), ${grave.length} serious or critical`);
  for (const v of grave) console.log(`        ${v.impact} ${v.id} x${v.nodes}: ${v.help} -> ${v.sample}`);
}

for (const kind of CONSOLES) {
  for (const theme of ['light', 'dark']) {
    const c = await open(kind, 'approver', { theme });
    for (const [name, path] of VIEWS) {
      await c.goto(path);
      await c.page.waitForTimeout(2500); // charts and live lists
      await audit(c, theme, name);
      if (name === 'network') {
        // The map as a table: the alternative to the graph.
        const table = c.page.getByRole('group', { name: 'Show as' }).getByRole('button', { name: 'Table' });
        if (await table.count()) {
          await table.click();
          await audit(c, theme, 'network: the map as a table');
        }
      }
      if (name === 'audit') {
        const details = c.page.getByRole('button', { name: /^Details of the record/ }).first();
        if (await details.count()) {
          await details.click();
          await c.page.getByRole('dialog').waitFor();
          await audit(c, theme, 'dialog: audit record');
          await c.page.keyboard.press('Escape');
        }
      }
    }

    // A session, and the dialogs of the Must flows.
    await c.goto('/sessions');
    const first = c.page.locator('tbody tr a').first();
    await first.waitFor({ timeout: 10000 }).catch(() => undefined);
    if (await first.count()) {
      await first.click();
      await c.page.getByRole('log', { name: 'Conversation' }).waitFor();
      await c.page.waitForTimeout(2000);
      await audit(c, theme, 'session');
      await c.page.getByRole('button', { name: 'Delete session' }).click();
      await c.page.getByRole('dialog').waitFor();
      await audit(c, theme, 'dialog: delete session');
      await c.page.keyboard.press('Escape');
    } else {
      console.log(`SKIP  [${kind}/${theme}] session: there is no session to open`);
    }
    await c.goto('/sessions');
    await c.page.getByRole('button', { name: 'New session' }).click();
    const dialog = c.page.getByRole('dialog');
    await dialog.getByLabel(/^Agent/).waitFor();
    await audit(c, theme, 'dialog: new session');
    await dialog.getByRole('button', { name: 'Review YAML' }).click(); // empty: shows the validation errors
    await audit(c, theme, 'dialog: new session, with errors');
    await dialog.getByLabel(/^Namespace/).fill(NAMESPACE);
    await dialog.getByLabel(/^Agent/).waitFor();
    await c.page.waitForTimeout(500);
    const agent = dialog.getByLabel(/^Agent/);
    if ((await agent.evaluate(element => element.tagName)) === 'SELECT') await agent.selectOption('reference');
    else await agent.fill('reference');
    await dialog.getByRole('button', { name: 'Review YAML' }).click();
    await dialog.locator('pre.at-yaml').waitFor();
    await audit(c, theme, 'dialog: review YAML');
    await c.page.keyboard.press('Escape');
    await c.goto('/schedules');
    await c.page.getByRole('button', { name: 'New schedule' }).click();
    await c.page.getByRole('dialog').getByLabel('Repeat').selectOption('weekly');
    await audit(c, theme, 'dialog: new schedule');
    await c.page.keyboard.press('Escape');
    await c.close();
  }
}

if (CONSOLES.includes('web')) {
  // The editors the approver of the lab may not open (RBAC disables their buttons, which the views
  // above already show): checked on the web console's simulated data, where every action is allowed.
  for (const theme of ['light', 'dark']) {
    const c = await open('web', 'simulated', { simulated: true, theme });
    const dialog = c.page.getByRole('dialog');
    const step = async (name, action) => {
      await action();
      await dialog.waitFor();
      await c.page.waitForTimeout(500);
      await audit(c, theme, `${name} (simulated data)`);
      await c.page.keyboard.press('Escape');
      await dialog.waitFor({ state: 'detached' });
    };
    await c.goto('/policies/team-sre/sre-agent');
    await c.page.getByRole('table', { name: /Grants that apply/ }).waitFor();
    await audit(c, theme, 'policies of an agent (simulated data)');
    await step('dialog: add a site for one agent', () => c.page.getByRole('button', { name: 'Add a site for this agent only' }).click());
    await step('dialog: grant a tool to one agent', () => c.page.getByRole('button', { name: 'Grant a tool to this agent only' }).click());
    await c.page.getByRole('button', { name: 'Tools' }).click();
    await step('dialog: new grant, with selectors', async () => {
      await c.page.getByRole('button', { name: 'New grant' }).click();
      await dialog.getByRole('radio', { name: /Agents with these labels/ }).click();
      await dialog.getByRole('button', { name: /Add to subjects/ }).click();
    });
    await c.page.getByRole('button', { name: /^Agent policies/ }).click();
    await step('dialog: new agent policy', async () => {
      await c.page.getByRole('button', { name: 'New agent policy' }).click();
      await dialog.getByRole('button', { name: 'Add host' }).click();
      await dialog.getByRole('button', { name: 'Deny sites' }).click();
    });
    await step('dialog: new policy binding', async () => {
      await c.page.getByRole('button', { name: 'New binding' }).click();
      await dialog.getByRole('radio', { name: /^These agents/ }).click();
    });
    await c.goto('/models');
    await step('dialog: new model provider, hosted', async () => {
      await c.page.getByRole('button', { name: 'New model provider' }).click();
      await dialog.getByRole('radio', { name: /Hosted provider/ }).click();
    });
    await c.close();
  }

  // The sign-in screen of the web console (Headlamp's own is not this project's).
  const { launch, CONSOLE_URL } = await import('./lib.mjs');
  for (const theme of ['light', 'dark']) {
    const context = await (await launch()).newContext({ colorScheme: theme });
    const page = await context.newPage();
    await page.goto(`${CONSOLE_URL}/`);
    await page.evaluate(chosen => localStorage.setItem('atalaya.theme', chosen), theme);
    await page.reload();
    await page.locator('#token').waitFor();
    await audit({ kind: 'web', page }, theme, 'sign-in');
    await context.close();
  }
}
await close();

const grave = found.filter(v => v.impact === 'serious' || v.impact === 'critical');
const byRule = list => Object.entries(list.reduce((count, v) => ({ ...count, [`${v.impact} ${v.id}`]: (count[`${v.impact} ${v.id}`] ?? 0) + v.nodes }), {}));
console.log(`\naxe-core ${axeVersion}: ${found.length} violation(s) in all, ${grave.length} serious or critical`);
for (const [rule, nodes] of byRule(found)) console.log(`  ${rule}: ${nodes} element(s)`);
if (process.env.A11Y_OUT) writeFileSync(process.env.A11Y_OUT, JSON.stringify(found, null, 2));
process.exit(grave.length > 0 ? 1 : 0);
