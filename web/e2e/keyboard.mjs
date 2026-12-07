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

// The Must flows with the keyboard alone, in both consoles: open a session from the form,
// send a message, approve the held call inside the conversation, cancel a session. No mouse
// event is sent; every step checks where the focus is.
//
//   node keyboard.mjs        exits non-zero if a step cannot be done from the keyboard

import { close, CONSOLES, eventually, NAMESPACE, open, report } from './lib.mjs';

const results = report();

const active = page =>
  page.evaluate(() => {
    const element = document.activeElement;
    if (!element) return { text: '', tag: '', inDialog: false };
    const label = element.id ? document.querySelector(`label[for="${CSS.escape(element.id)}"]`)?.textContent : '';
    return {
      tag: element.tagName,
      text: (element.getAttribute('aria-label') || label || element.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 80),
      inDialog: !!element.closest('[role="dialog"]'),
      outline: getComputedStyle(element).outlineStyle !== 'none',
    };
  });

/** Presses Tab until the focus is on what `match` describes; false if it never gets there. */
let trail = [];
// The limit only stops a search that goes nowhere: a list of sessions has two links a row, and the lab keeps its sessions.
async function tabTo(page, match, limit = 600) {
  trail = [];
  let key = 'Tab';
  for (let presses = 0; presses < limit; presses++) {
    const focus = await active(page);
    if (match(focus)) return true;
    trail.push(`${focus.tag}:${focus.text.slice(0, 16)}`);
    // Headlamp's own header is not gone through: on Headlamp 0.46, without the plugin too, its search
    // box can hold the Tab key and its "Skip to main content" link leaves the page. When the focus
    // wraps to the top of the page, the search goes on backwards, from the end of the view.
    if (focus.tag === 'A' && /^Skip to main content/.test(focus.text)) key = 'Shift+Tab';
    await page.keyboard.press(key);
  }
  return match(await active(page));
}
/** Where the focus went, for the report of a step that failed. */
const path = ok => (ok ? '' : trail.slice(-45).join(' > '));
const named = (tag, pattern) => focus => focus.tag === tag && pattern.test(focus.text);
const phase = (c, text, timeout = 120000) =>
  eventually(t => c.page.locator('.at-page-title h1 .at-badge', { hasText: text }).first().waitFor({ timeout: t }), timeout);

async function run(kind) {
  const c = await open(kind, 'approver');
  const { page } = c;
  const check = (what, ok, detail) => results.check(kind, 'keyboard', what, ok, detail);

  await c.goto('/sessions');
  check('reaches “New session” with Tab', await tabTo(page, named('BUTTON', /^New session$/)));
  check('the focused control shows a focus ring', (await active(page)).outline === true);
  await page.keyboard.press('Enter');
  await page.getByRole('dialog').waitFor();
  await page.getByRole('dialog').getByLabel(/^Agent/).waitFor();
  let focus = await active(page);
  check('the dialog opens with the focus on its first field', focus.inDialog && /^Namespace/.test(focus.text), focus.text);
  await page.keyboard.type(NAMESPACE);
  await page.waitForTimeout(800); // the agents of the namespace arrive
  check('reaches the agent field', await tabTo(page, named('SELECT', /^Agent/), 6));
  await page.keyboard.type('reference'); // a select takes typing: it picks the option that starts so
  check('reaches “Review YAML”', await tabTo(page, named('BUTTON', /^Review YAML$/), 12));
  await page.keyboard.press('Enter');
  await page.locator('pre.at-yaml').waitFor();
  focus = await active(page);
  check('the review puts the focus on the confirmation', focus.inDialog && focus.text === 'Create', focus.text);
  // Tab stays inside the dialog.
  let trapped = true;
  for (let presses = 0; presses < 8; presses++) {
    await page.keyboard.press('Tab');
    trapped &&= (await active(page)).inDialog;
  }
  check('Tab does not leave the dialog', trapped);
  check('gets back to the confirmation', await tabTo(page, named('BUTTON', /^Create$/), 8));
  await page.keyboard.press('Enter');
  await page.locator('.at-breadcrumb', { hasText: NAMESPACE }).waitFor();
  const session = (await page.locator('.at-page-title h1').innerText()).split('\n')[0].trim();
  check('creates the session', session.startsWith('reference-'), session);
  await phase(c, 'Working');

  const script = JSON.stringify({
    steps: [{ say: 'on it' }, { tool: { connector: 'demo-ops', name: 'restart_service', arguments: { service: 'web' } } }, { say: 'done' }],
  });
  let sent = false;
  for (let attempt = 0; attempt < 15 && !sent; attempt++) {
    if (await tabTo(page, named('TEXTAREA', /^Message to the agent$/), 60)) {
      await page.keyboard.press('ControlOrMeta+a');
      await page.keyboard.insertText(script);
      await page.keyboard.press('Control+Enter');
      sent = await eventually(t => page.getByRole('log', { name: 'Conversation' }).getByText('on it').first().waitFor({ timeout: t }), 6000);
    }
    if (!sent) await page.waitForTimeout(2000);
  }
  check('writes and sends a message (Ctrl+Enter)', sent);

  await page.getByRole('log', { name: 'Conversation' }).locator('.at-approval').first().waitFor({ timeout: 60000 });
  const atApprove = await tabTo(page, named('BUTTON', /^Approve$/), 80);
  check('reaches “Approve” inside the conversation', atApprove, path(atApprove));
  await page.keyboard.press('Enter');
  await page.getByRole('dialog').waitFor();
  focus = await active(page);
  check('the decision dialog opens on its comment field', focus.inDialog && /^Comment/.test(focus.text), focus.text);
  await page.keyboard.press('Escape');
  await page.getByRole('dialog').waitFor({ state: 'detached' });
  focus = await active(page);
  check('Escape closes it and the focus goes back to “Approve”', focus.text === 'Approve' && !focus.inDialog, focus.text);
  await page.keyboard.press('Enter');
  await page.getByRole('dialog').waitFor();
  await page.keyboard.type('approved from the keyboard');
  check('reaches the confirmation', await tabTo(page, focus => focus.inDialog && focus.text === 'Approve', 6));
  await page.keyboard.press('Enter');
  check('approves, and the session ends', await phase(c, 'Completed', 60000));

  // Another session, cancelled from the keyboard.
  await c.goto('/sessions');
  await tabTo(page, named('BUTTON', /^New session$/));
  await page.keyboard.press('Enter');
  await page.getByRole('dialog').getByLabel(/^Agent/).waitFor();
  await page.keyboard.type(NAMESPACE);
  await page.waitForTimeout(800);
  await tabTo(page, named('SELECT', /^Agent/), 6);
  await page.keyboard.type('reference');
  await tabTo(page, named('BUTTON', /^Review YAML$/), 12);
  await page.keyboard.press('Enter');
  await page.locator('pre.at-yaml').waitFor();
  await page.keyboard.press('Enter');
  await page.locator('.at-breadcrumb', { hasText: NAMESPACE }).waitFor();
  await phase(c, 'Working');
  check('reaches “Cancel session”', await tabTo(page, named('BUTTON', /^Cancel session$/), 120));
  await page.keyboard.press('Enter');
  await page.getByRole('dialog').waitFor();
  focus = await active(page);
  check('the confirmation does not open on the destructive button', focus.inDialog && focus.text !== 'Cancel session', focus.tag);
  check('reaches the confirmation', await tabTo(page, focus => focus.inDialog && focus.text === 'Cancel session', 6));
  await page.keyboard.press('Enter');
  check('cancels the session', await phase(c, 'Cancelled', 60000));
  await c.close();
}

for (const kind of CONSOLES) {
  try {
    await run(kind);
  } catch (error) {
    results.check(kind, 'keyboard', 'the run finished', false, String(error).split('\n')[0]);
  }
}
await close();
console.log(`\n${results.rows.length - results.failed()} passed, ${results.failed()} failed`);
process.exit(results.failed() > 0 ? 1 : 0);
