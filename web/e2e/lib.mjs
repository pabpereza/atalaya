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

// Shared by the browser checks: a headless Chromium, the two consoles and their sign-in.
//
//   CONSOLE_URL    the web console              (default http://localhost:4173, "vite preview")
//   HEADLAMP_URL   Headlamp with the plugin     (default http://127.0.0.1:4466)
//   CHROMIUM       path of a Chromium binary    (default: the one Playwright has downloaded)
//   HEADLAMP_PLUGIN  a build of the plugin (headlamp-plugin/dist/main.js) to run in Headlamp in place of
//                    the one deployed there: checks a build before it is deployed, changing nothing in the cluster
//   <USER>_TOKEN   APPROVER_TOKEN, VIEWER_TOKEN (default: asked from the cluster with kubectl)
//
// Tokens are never printed, and the screenshots are taken of views, not of the sign-in form.

import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { chromium } from 'playwright-core';

export const CONSOLE_URL = (process.env.CONSOLE_URL ?? 'http://localhost:4173').replace(/\/$/, '');
export const HEADLAMP_URL = (process.env.HEADLAMP_URL ?? 'http://127.0.0.1:4466').replace(/\/$/, '');
export const NAMESPACE = process.env.E2E_NAMESPACE ?? 'console-demo';
export const CONSOLES = (process.env.CONSOLES ?? 'web,headlamp').split(',');

const tokens = new Map();
export function token(user) {
  if (!tokens.has(user)) {
    const given = process.env[`${user.toUpperCase()}_TOKEN`];
    tokens.set(
      user,
      given ?? execFileSync('kubectl', ['-n', 'headlamp', 'create', 'token', `console-${user}`, '--duration=1h'], { encoding: 'utf8' }).trim()
    );
  }
  return tokens.get(user);
}

let browser;
export async function launch() {
  browser ??= await chromium.launch({ executablePath: process.env.CHROMIUM || undefined });
  return browser;
}
export async function close() {
  await browser?.close();
}

/**
 * A signed-in page of one console. `goto(path)` opens a view by the path the shared
 * views know ("/sessions/ns/name"); `calls` collects the requests made to the BFF, to
 * tell real data from none.
 */
export async function open(kind, user, options = {}) {
  const context = await (await launch()).newContext({
    viewport: options.viewport ?? { width: 1440, height: 900 },
    colorScheme: options.theme ?? 'light',
    // The BFF signs its own certificate in the lab.
    ignoreHTTPSErrors: true,
  });
  if (kind === 'headlamp' && process.env.HEADLAMP_PLUGIN) {
    // Headlamp's frontend loads each plugin as /plugins/<name>/main.js: answer that request with the local build.
    await context.route(/\/plugins\/atalaya[^/]*\/main\.js(\?.*)?$/, route =>
      route.fulfill({ path: process.env.HEADLAMP_PLUGIN, contentType: 'application/javascript' })
    );
  }
  const page = await context.newPage();
  const calls = [];
  page.on('response', response => {
    const url = new URL(response.url());
    if (url.pathname.includes('/api/v1/') || url.pathname.includes('/apis/console.atalaya.dev/')) {
      if (!url.pathname.startsWith('/k8s/') && !/\/api\/v1\/namespaces$/.test(url.pathname)) {
        calls.push({ method: response.request().method(), path: url.pathname + url.search, status: response.status() });
      }
    }
  });
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  // What the content security policy refuses is an error of the build, not of the user.
  page.on('console', message => {
    if (message.type() === 'error' && /Content Security Policy/i.test(message.text())) errors.push(message.text());
  });

  if (options.simulated) {
    // The web console on its simulated clients: no cluster, every action allowed. For checking the checks.
    await page.goto(`${CONSOLE_URL}/`);
    await page.evaluate(theme => localStorage.setItem('atalaya.theme', theme), options.theme ?? 'light');
    await page.goto(`${CONSOLE_URL}/?simulated`);
    // On a narrow screen the navigation is folded behind its button: it is there, not necessarily in sight.
    await page.locator('nav[aria-label="Views"]').waitFor({ state: 'attached' });
  } else if (kind === 'web') {
    await page.goto(`${CONSOLE_URL}/`);
    // The console is dark unless the user chose otherwise, and reads the choice when it loads.
    await page.evaluate(theme => localStorage.setItem('atalaya.theme', theme), options.theme ?? 'light');
    await page.reload();
    await page.fill('#token', token(user));
    await page.getByRole('button', { name: 'Sign in' }).click();
    await page.locator('nav[aria-label="Views"]').waitFor({ state: 'attached' });
  } else {
    await page.goto(`${HEADLAMP_URL}/c/main/token`);
    // Headlamp 0.46 keeps the theme by name ("Light", "Dark") and a cached copy of its colors.
    await page.evaluate(theme => {
      localStorage.setItem('headlampThemePreference', theme === 'dark' ? 'Dark' : 'Light');
      localStorage.removeItem('cached-current-theme');
    }, options.theme ?? 'light');
    await page.reload();
    await page.fill('#token', token(user));
    await page.getByRole('button', { name: 'Authenticate' }).click();
    await page.waitForURL(url => !url.pathname.endsWith('/token'));
  }

  const url = path => (kind === 'web' ? `${CONSOLE_URL}/#${path}` : `${HEADLAMP_URL}/c/main/atalaya${path === '/' ? '' : path}`);
  return {
    kind,
    user,
    page,
    calls,
    errors,
    url,
    /** The views' own root: what the plugin and the web console share. */
    root: page.locator('.atalaya').first(),
    async goto(path) {
      // The web console routes by fragment: going to the same document again would not reload the view.
      if (kind === 'web') {
        await page.evaluate(target => {
          window.location.hash = target;
        }, path);
      } else {
        await page.goto(url(path));
      }
      await page.locator('.atalaya h1').first().waitFor();
    },
    async close() {
      await context.close();
    },
  };
}

/** Collects PASS and FAIL lines; the process exits non-zero if any check failed. */
export function report() {
  const rows = [];
  return {
    rows,
    check(consoleKind, user, what, ok, detail = '') {
      rows.push({ console: consoleKind, user, what, ok: !!ok, detail });
      console.log(`${ok ? 'PASS' : 'FAIL'}  [${consoleKind}/${user}] ${what}${detail ? ` (${detail})` : ''}`);
      return !!ok;
    },
    failed: () => rows.filter(row => !row.ok).length,
  };
}

/** Waits for a condition on the page; returns false instead of throwing when it does not come. */
export async function eventually(action, timeout = 30000) {
  try {
    await action(timeout);
    return true;
  } catch {
    return false;
  }
}

let axeSource;
/**
 * Runs axe-core on the page (on the Atalaya views alone with `scoped`) and returns its
 * violations, each with its impact, how many elements it is on and one of them.
 */
export async function axeViolations(page, scoped = false) {
  axeSource ??= readFileSync(createRequire(import.meta.url).resolve('axe-core/axe.min.js'), 'utf8');
  // Evaluated through the browser's debugging protocol, so the page's content security policy does not matter.
  await page.evaluate(axeSource);
  return page.evaluate(async only => {
    const { violations } = await window.axe.run(only ? { include: [['.atalaya']] } : document, { resultTypes: ['violations'] });
    return violations.map(v => ({
      id: v.id,
      impact: v.impact,
      help: v.help,
      nodes: v.nodes.length,
      sample: v.nodes[0]?.target.join(' '),
      summary: v.nodes[0]?.failureSummary?.split('\n').slice(0, 3).join(' '),
    }));
  }, scoped);
}
