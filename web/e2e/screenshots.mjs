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

// The screenshots of the web console in docs/screenshots (console-*.png), taken against the lab
// cluster with what the platform recorded there: nothing is simulated. The console is shown as it
// opens, in its dark theme, and once in the light one.
//
//   node screenshots.mjs [dir]        default: ../../docs/screenshots
//
// It starts one session of the reference agent in the namespace of the checks (web/e2e/setup.sh),
// to show a call held for approval, approves it and lets the session end; the session stays, as
// those of flows.mjs do. The sign-in screen is taken before any token is typed.

import { mkdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { close, CONSOLE_URL, eventually, launch, NAMESPACE, open } from './lib.mjs';

const out = process.argv[2] ?? fileURLToPath(new URL('../../docs/screenshots', import.meta.url));
mkdirSync(out, { recursive: true });

const SCRIPT = JSON.stringify({
  steps: [
    { say: 'checking the service' },
    { tool: { connector: 'demo-ops', name: 'get_status', arguments: { service: 'web' } } },
    { http: { method: 'GET', url: 'https://example.com/' } },
    { http: { method: 'GET', url: 'https://pastebin.com/' } },
    { tool: { connector: 'demo-ops', name: 'restart_service', arguments: { service: 'web', environment: 'production' } } },
    { ask: 'go on?' },
    { say: 'finishing' },
  ],
});

async function shot(page, name) {
  // Charts and web fonts are in place, and no pointer is left over a row.
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(800);
  await page.screenshot({ path: `${out}/console-${name}.png` });
  console.log(`console-${name}.png`);
}

/** Opens a view and takes it once `ready` (a selector) is on the page: its data has arrived. */
async function view(c, path, name, ready) {
  for (let attempt = 0; attempt < 4; attempt++) {
    await c.goto(attempt === 0 ? path : '/agents');
    if (attempt > 0) await c.goto(path);
    if (!ready || (await eventually(t => c.page.locator(ready).first().waitFor({ timeout: t }), 8000))) break;
  }
  await c.page.waitForTimeout(2500);
  await shot(c.page, name);
}

const need = async (what, action) => {
  if (!(await eventually(action, 120000))) throw new Error(`screenshots: ${what} did not happen`);
};
const phase = (c, text) => t => c.page.locator('.at-page-title h1 .at-badge', { hasText: text }).first().waitFor({ timeout: t });

// --- the sign-in screen, as a visitor finds it -------------------------------------------
{
  const context = await (await launch()).newContext({ viewport: { width: 1440, height: 900 }, colorScheme: 'dark' });
  const page = await context.newPage();
  await page.goto(`${CONSOLE_URL}/`);
  await page.locator('#token').waitFor();
  await shot(page, 'signin');
  await context.close();
}

// --- the views, dark -------------------------------------------------------------------------
const c = await open('web', 'approver', { theme: 'dark' });
const conversation = c.page.getByRole('log', { name: 'Conversation' });

// A session with a call held for approval.
await c.goto('/sessions');
await c.page.getByRole('button', { name: 'New session' }).click();
const dialog = c.page.getByRole('dialog');
await dialog.getByLabel(/^Namespace/).fill(NAMESPACE);
const agent = dialog.getByLabel(/^Agent/);
await agent.waitFor();
await eventually(t => dialog.locator('select option', { hasText: 'reference' }).first().waitFor({ state: 'attached', timeout: t }), 5000);
if ((await agent.evaluate(element => element.tagName)) === 'SELECT') await agent.selectOption('reference');
else await agent.fill('reference');
await dialog.getByRole('button', { name: 'Review YAML' }).click();
await dialog.getByRole('button', { name: 'Create' }).click();
await c.page.locator('.at-breadcrumb', { hasText: NAMESPACE }).waitFor();
const session = (await c.page.locator('.at-page-title h1').innerText()).split('\n')[0].trim();
await need('the session works', phase(c, 'Working'));
const box = c.page.getByLabel('Message to the agent');
await need('the session takes a message', async t => {
  await c.page.waitForFunction(() => !document.querySelector('.at-composer textarea')?.disabled, null, { timeout: t });
  await box.fill(SCRIPT);
  await c.page.getByRole('button', { name: 'Send', exact: true }).click();
  await c.page.waitForFunction(() => document.querySelector('.at-composer textarea')?.value === '', null, { timeout: 8000 });
});
const card = conversation.locator('.at-approval', { hasText: 'restart_service' }).first();
await need('the call is held for approval', t => card.waitFor({ timeout: t }));
await need('the session waits for the approval', phase(c, 'Awaiting approval'));
await c.page.waitForTimeout(1500);
await shot(c.page, 'session-awaiting-approval');

await view(c, '/', 'overview', '.at-layer .at-share');
await view(c, '/sessions', 'sessions');
await c.goto('/approvals');
await c.page.getByLabel(/Show decided/).check();
await c.page.waitForTimeout(1500);
await shot(c.page, 'approvals');

// The approval, the agent's question and the end of the session.
await c.goto(`/sessions/${NAMESPACE}/${session}`);
await card.getByRole('button', { name: 'Approve' }).click();
await c.page.getByRole('dialog').getByLabel(/Comment/).fill('ok for the screenshots');
await c.page.getByRole('dialog').getByRole('button', { name: 'Approve' }).click();
await need('the agent asks', phase(c, 'Awaiting input'));
await box.fill('yes');
await c.page.getByRole('button', { name: 'Send', exact: true }).click();
await need('the session ends', phase(c, 'Completed'));
await c.page.waitForTimeout(1500);
await shot(c.page, 'session-dark');

await view(c, '/agents', 'agents');
await view(c, '/connectors', 'connectors');
await view(c, '/policies', 'policies');
await view(c, '/schedules', 'schedules', 'table');
await view(c, '/models', 'models', 'table');
await view(c, '/security', 'security', '.at-chart svg');
await view(c, '/network', 'network', '.at-chart svg');
await view(c, '/usage', 'usage', '.at-chart svg');
await view(c, '/audit', 'audit', 'table');
if (c.errors.length > 0) console.log(`page errors: ${c.errors.join('; ')}`);
await c.close();

// --- and the light theme ---------------------------------------------------------------------
const light = await open('web', 'approver', { theme: 'light' });
await view(light, '/sessions', 'sessions-light');
await light.close();
await close();
