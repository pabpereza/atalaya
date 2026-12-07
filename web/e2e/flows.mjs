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

// The Must flows of the consoles, in a real browser, against a lab cluster with the BFF and
// the reference agent (setup.sh): open a session from the form, talk to the agent, watch the
// conversation arrive, approve a held tool call inside the conversation, see the session end;
// cancel and delete another session; check that every view shows data of the cluster; and
// check that a read-only user is refused every action, in the interface and by the servers.
//
//   node flows.mjs                 both consoles (CONSOLES=web or CONSOLES=headlamp for one)
//   SCREENSHOTS=dir node flows.mjs also saves screenshots of the views in Headlamp (headlamp-*.png);
//                                  the web console's are taken by screenshots.mjs
//
// Exits non-zero if a check fails. See lib.mjs for the addresses and tokens.

import { mkdirSync } from 'node:fs';
import { close, CONSOLES, eventually, NAMESPACE, open, report } from './lib.mjs';

const results = report();
const shots = process.env.SCREENSHOTS;
if (shots) mkdirSync(shots, { recursive: true });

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

// The Headlamp plugin's screenshots. The web console's are taken by screenshots.mjs, in its own (dark) theme.
async function shot(c, name) {
  if (!shots || c.kind === 'web') return;
  await c.page.waitForTimeout(600);
  await c.page.screenshot({ path: `${shots}/${c.kind === 'web' ? 'console' : 'headlamp'}-${name}.png` });
}

const phase = (c, text, timeout = 120000) =>
  eventually(t => c.page.locator('.at-page-title h1 .at-badge', { hasText: text }).first().waitFor({ timeout: t }), timeout);

const conversation = c => c.page.getByRole('log', { name: 'Conversation' });

async function createSession(c, agent, input) {
  await c.goto('/sessions');
  await c.page.getByRole('button', { name: 'New session' }).click();
  const dialog = c.page.getByRole('dialog');
  await dialog.getByLabel(/^Namespace/).fill(NAMESPACE);
  const field = dialog.getByLabel(/^Agent/);
  await field.waitFor();
  // The agents of the namespace are offered once the list arrives.
  await eventually(t => dialog.locator('select option', { hasText: agent }).first().waitFor({ state: 'attached', timeout: t }), 5000);
  if ((await field.evaluate(element => element.tagName)) === 'SELECT') await field.selectOption(agent);
  else await field.fill(agent);
  if (input) await dialog.getByLabel('First message').fill(input);
  await dialog.getByRole('button', { name: 'Review YAML' }).click();
  const yaml = await dialog.locator('pre.at-yaml').innerText();
  results.check(c.kind, c.user, 'the form shows the YAML before creating, in place of the fields',
    yaml.includes('kind: AgentSession') && yaml.includes(`agent: ${agent}`) && !(await field.isVisible()));
  await dialog.getByRole('button', { name: 'Create' }).click();
  await c.page.locator('.at-breadcrumb', { hasText: NAMESPACE }).waitFor();
  const name = (await c.page.locator('.at-page-title h1').innerText()).split('\n')[0].trim();
  results.check(c.kind, c.user, `session created from the form (${agent})`, name.startsWith(`${agent}-`), name);
  return name;
}

async function send(c, text) {
  const box = c.page.getByLabel('Message to the agent');
  // A session takes its first message once it is routed, a moment after it starts working.
  for (let attempt = 0; attempt < 20; attempt++) {
    if (await box.isEnabled()) {
      await box.fill(text);
      await c.page.getByRole('button', { name: 'Send', exact: true }).click();
      const sent = await eventually(t => c.page.waitForFunction(() => document.querySelector('.at-composer textarea')?.value === '', null, { timeout: t }), 8000);
      if (sent) return true;
    }
    await c.page.waitForTimeout(2000);
  }
  return false;
}

const seen = (c, text, timeout = 60000) => eventually(t => conversation(c).getByText(text, { exact: false }).first().waitFor({ timeout: t }), timeout);

/** What the servers answer when the read-only user tries the actions anyway, behind the disabled buttons. */
async function forced(c, session, approval) {
  return c.page.evaluate(
    async ({ kind, namespace, session, approval }) => {
      const web = kind === 'web';
      const auth = web ? { Authorization: `Bearer ${sessionStorage.getItem('atalaya.token')}` } : {};
      const kube = web ? '/k8s' : '/clusters/main';
      const bff = web ? '/api/v1' : '/clusters/main/apis/console.atalaya.dev/v1alpha1';
      const once = async (url, method, type, body) =>
        (await fetch(url, { method, credentials: web ? 'omit' : 'include', headers: { ...auth, 'Content-Type': type }, body: JSON.stringify(body) })).status;
      // A refusal answered before the body is read resets the connection, and "kubectl port-forward" ends on a
      // reset: the next request then finds no BFF behind the proxy (5xx) until the port-forward is back. That is
      // the way to the lab failing, not the server's answer: such a request is made again.
      const call = async (...request) => {
        let status = 0;
        for (let attempt = 0; attempt < 8; attempt++) {
          status = await once(...request).catch(() => 599);
          if (status < 500) break;
          await new Promise(resolve => setTimeout(resolve, 2500));
        }
        return status;
      };
      const objects = `${kube}/apis/agents.tfg.dev/v1alpha1/namespaces/${namespace}`;
      const answers = {
        send: await call(`${bff}/namespaces/${namespace}/sessions/${session}/messages`, 'POST', 'application/json', { text: 'hello' }),
        cancel: await call(`${bff}/namespaces/${namespace}/sessions/${session}/cancel`, 'POST', 'application/json', {}),
        declare: await call(`${objects}/agentsessions/${session}`, 'PATCH', 'application/merge-patch+json', { spec: { cancelRequested: true } }),
        approve: approval
          ? await call(`${objects}/toolapprovals/${approval}`, 'PATCH', 'application/merge-patch+json', { spec: { decision: 'Approved' } })
          : 0,
        remove: await call(`${objects}/agentsessions/${session}`, 'DELETE', 'application/json', {}),
      };
      // The last refusal may have ended the port-forward too: go on once the way to the lab is back.
      for (let attempt = 0; web && attempt < 12; attempt++) {
        if ((await fetch('/k8s/version', { headers: auth }).then(response => response.status, () => 599)) < 500) break;
        await new Promise(resolve => setTimeout(resolve, 2500));
      }
      return answers;
    },
    { kind: c.kind, namespace: NAMESPACE, session, approval }
  );
}

async function readOnly(kind, session) {
  const v = await open(kind, 'viewer');
  const check = (what, ok, detail) => results.check(kind, 'viewer', what, ok, detail);
  await v.goto(`/sessions/${NAMESPACE}/${session}`);
  check('reads the conversation', await seen(v, 'checking the service', 20000));
  const card = conversation(v).locator('.at-approval').first();
  check('sees the approval request inside the conversation', await eventually(t => card.waitFor({ timeout: t }), 20000));
  // The buttons are disabled as soon as the access review answers, a moment after the view appears.
  const disabled = locator => eventually(async t => {
    await locator.waitFor({ timeout: t });
    await v.page.waitForFunction(element => element.disabled, await locator.elementHandle(), { timeout: t });
  }, 10000);
  check('cannot approve: the button is disabled and the view says why',
    (await disabled(card.getByRole('button', { name: 'Approve' }))) && (await card.innerText()).includes('not allowed to decide approvals'));
  check('cannot send: the composer is disabled and says why',
    (await disabled(v.page.getByLabel('Message to the agent'))) && (await v.page.locator('.at-composer').innerText()).includes('not allowed to talk'));
  check('cannot cancel: the button is disabled', await disabled(v.page.getByRole('button', { name: 'Cancel session' })));
  check('cannot delete: the button is disabled', await disabled(v.page.getByRole('button', { name: 'Delete session' })));
  const name = await approvalName(v, session);
  const status = await forced(v, session, name);
  check('the servers refuse the same actions (403)', Object.values(status).every(code => code === 403), JSON.stringify(status));
  await shot(v, 'session-read-only');

  await v.goto('/sessions');
  await v.page.getByRole('button', { name: 'New session' }).click();
  const dialog = v.page.getByRole('dialog');
  await dialog.getByLabel(/^Namespace/).fill(NAMESPACE);
  await dialog.getByLabel(/^Agent/).waitFor();
  await v.page.waitForTimeout(500);
  const field = dialog.getByLabel(/^Agent/);
  if ((await field.evaluate(element => element.tagName)) === 'SELECT') await field.selectOption('reference');
  else await field.fill('reference');
  await dialog.getByRole('button', { name: 'Review YAML' }).click();
  await dialog.getByRole('button', { name: 'Create' }).click();
  check('cannot create a session: the refusal by RBAC is explained',
    await eventually(t => dialog.getByText('Your account is not allowed to create the session').waitFor({ timeout: t }), 10000));
  await v.page.keyboard.press('Escape');

  for (const [path, title] of [['/', 'Overview'], ['/security', 'Security'], ['/network', 'Network'], ['/usage', 'Usage'], ['/audit', 'Audit']]) {
    await v.goto(path);
    await v.page.waitForTimeout(2500);
    const text = await v.root.innerText();
    check(`reads ${title}`, !text.includes('cannot read') && !text.includes('Could not load') && !text.includes('Simulated'));
  }
  await v.close();
}

/** Name of the pending ToolApproval of a session, read from Kubernetes as the page's user. */
async function approvalName(c, session) {
  return c.page.evaluate(
    async ({ kind, namespace, session }) => {
      const web = kind === 'web';
      const response = await fetch(`${web ? '/k8s' : '/clusters/main'}/apis/agents.tfg.dev/v1alpha1/namespaces/${namespace}/toolapprovals`, {
        credentials: web ? 'omit' : 'include',
        headers: web ? { Authorization: `Bearer ${sessionStorage.getItem('atalaya.token')}` } : {},
      });
      const list = await response.json();
      return list.items?.find(item => item.spec.session === session && !item.spec.decision)?.metadata.name ?? '';
    },
    { kind: c.kind, namespace: NAMESPACE, session }
  );
}

async function rows(c, caption) {
  return c.page.locator('table', { has: c.page.locator('caption', { hasText: caption }) }).locator('tbody tr').count();
}

async function views(c, session) {
  const check = (what, ok, detail) => results.check(c.kind, c.user, what, ok, detail);
  const served = fragment => c.calls.some(call => call.path.includes(fragment) && call.status === 200);
  // A view has settled when nothing in it still says "Loading…" (the metrics backend of a busy lab
  // takes several seconds to answer), and a moment more for the charts to be drawn.
  const settle = async () => {
    await c.page.waitForTimeout(1500);
    await c.page.waitForFunction(() => !document.querySelector('.atalaya .at-loading'), null, { timeout: 30000 }).catch(() => undefined);
    await c.page.waitForTimeout(1500);
  };
  const real = async () => !(await c.root.innerText()).includes('Simulated');

  await c.goto('/');
  await settle();
  const stats = await c.page.locator('.at-stat-value').allInnerTexts();
  const layers = await c.page.locator('.at-layer').count();
  check('Overview: counts of the cluster, the four layers and the decisions chart', stats.length >= 4 && stats.every(value => /\d/.test(value)) && layers === 5 && (await c.page.locator('.at-chart svg').count()) === 1 && served('queries/security.decisions.timeseries') && served('queries/network.destinations') && (await real()), `${stats.join(' | ')}; ${layers} layer cards`);
  await shot(c, 'overview');

  await c.goto('/security');
  await settle();
  const decisions = await rows(c, 'Recent decisions');
  check('Security: charts and recent decisions from the BFF', (await c.page.locator('.at-chart svg').count()) >= 3 && decisions > 0 && served('/decisions') && served('queries/security.denials.by-rule') && (await real()), `${decisions} decisions`);
  await shot(c, 'security');

  await c.goto('/network');
  await settle();
  const destinations = await rows(c, 'Destinations');
  const text = await c.root.innerText();
  check('Network: Sankey, time series and destinations from the BFF', (await c.page.locator('.at-chart svg').count()) >= 2 && destinations > 0 && text.includes('pastebin.com') && served('queries/network.flows') && (await real()), `${destinations} destinations`);
  // The map: a graph of agents and destinations from the same flows, with the same links as a table.
  const graph = c.page.getByRole('img', { name: /^Graph of \d+ agents? and the \d+ destinations?/ });
  check('Network: the map draws agents and destinations as a graph', (await graph.count()) === 1 && (await graph.locator('svg').count()) === 1 && !text.includes('No map for this period'), (await graph.getAttribute('aria-label').catch(() => '')) ?? '');
  const showAs = c.page.getByRole('group', { name: 'Show as' });
  await showAs.getByRole('button', { name: 'Table' }).click();
  const links = await rows(c, 'Connections by agent and destination');
  const blocked = c.page.getByRole('group', { name: 'Verdict' }).getByRole('button', { name: /Blocked/ });
  await blocked.click();
  const blockedLinks = await c.page.locator('table', { has: c.page.locator('caption', { hasText: 'Connections by agent and destination' }) }).innerText().catch(() => '');
  check('Network: the map as a table, narrowed to what was blocked', links > 0 && blockedLinks.includes('pastebin.com') && !blockedLinks.includes('Allowed'), `${links} links`);
  await c.page.getByRole('group', { name: 'Verdict' }).getByRole('button', { name: /^All \d+$/ }).click();
  await showAs.getByRole('button', { name: 'Graph' }).click();
  await graph.locator('svg').waitFor();
  check('Network: the agent policies are summed up, with a link to Policies', /agent polic(y|ies) allows?/.test(text) && text.includes('Manage the agent policies in Policies'));
  await shot(c, 'network');
  // A blocked destination becomes a draft of an agent policy: filled in, reviewed as YAML, and not applied by itself.
  await c.page.getByRole('button', { name: 'Allow pastebin.com:443 with an agent policy' }).click();
  const dialog = c.page.getByRole('dialog');
  await dialog.getByLabel(/^Name(\s|$)/).waitFor();
  const draftName = await dialog.getByLabel(/^Name(\s|$)/).inputValue();
  if (!(await dialog.getByLabel(/^Namespace/).inputValue())) await dialog.getByLabel(/^Namespace/).fill(NAMESPACE);
  await dialog.getByRole('button', { name: 'Review YAML' }).click();
  const yaml = await dialog.locator('pre.at-yaml').innerText();
  check('Network: a denial becomes a prepared agent policy, shown as YAML', draftName === 'allow-pastebin-com' && yaml.includes('kind: AgentPolicy') && yaml.includes('- pastebin.com') && yaml.includes('- 443'), draftName);
  await shot(c, 'network-allow-review');
  await dialog.getByRole('button', { name: 'Create' }).click();
  check('Network: creating it without permission is refused and explained',
    await eventually(t => dialog.getByText('Your account is not allowed to create the agent policy').waitFor({ timeout: t }), 10000));
  await c.page.keyboard.press('Escape');

  await c.goto('/usage');
  await settle();
  const usage = await rows(c, 'Usage by agent and model');
  const budgets = await c.page.locator('table', { has: c.page.locator('caption', { hasText: 'Budgets' }) }).innerText();
  check('Usage: tokens and cost from the BFF', usage > 0 && served('queries/usage.by-agent') && (await real()), `${usage} rows`);
  check('Usage: use against the budget (Budget.status)', budgets.includes(`${NAMESPACE}/models`) && budgets.includes('reference-llm') && /\d+ \/ 200,000/.test(budgets), budgets.split('\n').slice(8, 14).join(' '));
  await shot(c, 'usage');

  await c.goto('/audit');
  await settle();
  const audit = await rows(c, 'Audit trail');
  check('Audit: the trail from the BFF', audit > 0 && served('/audit') && (await real()), `${audit} records`);
  const search = c.page.getByRole('searchbox').or(c.page.getByLabel(/search|text/i)).first();
  if (await search.count()) {
    await search.fill(session);
    await search.press('Enter');
    await settle();
    const trail = await c.root.innerText();
    check('Audit: the message and the approval of this session, with who did them', trail.includes('message.send') && trail.includes('approval.approve') && trail.includes('console-approver'));
    await search.fill('');
  }
  // The filters are parameters of the API: the session by its name, an event, a decision.
  await c.page.getByLabel('Session', { exact: true }).fill(session);
  await c.page.getByLabel('Event', { exact: true }).selectOption('tool.call');
  await c.page.getByRole('button', { name: 'Apply' }).click();
  await settle();
  const calls = await rows(c, 'Audit trail');
  const filtered = await c.page.locator('table', { has: c.page.locator('caption', { hasText: 'Audit trail' }) }).innerText().catch(() => '');
  check('Audit: filtered by session and event', calls > 0 && served('action=tool.call') && filtered.includes('tool.call') && !filtered.includes('message.send') && !filtered.includes('egress.connect'), `${calls} tool calls of ${session}`);
  // A record, whole: its rule and the trace of its request, and the way to its session.
  await c.page.getByRole('button', { name: /^Details of the record/ }).first().click();
  const record = c.page.getByRole('dialog', { name: 'Audit record' });
  const detail = await record.innerText();
  const link = record.getByRole('link', { name: session });
  check('Audit: a record with its rule, its trace identifier and a link to its session', /Rule\s+(\S+\/\S+|No rule recorded)/.test(detail) && /Trace\s+[0-9a-f]{32}/.test(detail) && ((await link.getAttribute('href')) ?? '').endsWith(`/sessions/${NAMESPACE}/${session}`), detail.split('\n').slice(0, 24).join(' ').slice(0, 300));
  await c.page.keyboard.press('Escape');
  await c.page.getByRole('button', { name: 'Clear', exact: true }).click();
  await settle();
  await shot(c, 'audit');

  await c.goto('/connectors');
  await settle();
  const connectors = await c.root.innerText();
  check('Connectors: the credential is shown as a reference, never a value', connectors.includes('kubernetes:console-demo-mcp-credential#token') && !connectors.includes('canary-'));
  await shot(c, 'connectors');

  // The grants are edited and assigned in Policies (Tools).
  await c.goto('/policies');
  await c.page.getByRole('button', { name: 'Tools' }).click();
  await settle();
  const grants = await c.root.innerText();
  // The count, then the agents it names (in alphabetical order, so the reference agent need not be first).
  check('Policies: the agents each grant reaches (status.matchedAgents)', /\b[1-9]\d*\s*:\s*(?:console-demo\/[a-z0-9-]+\s*)*console-demo\/reference\b/.test(grants.replace(/\s+/g, ' ')), (grants.match(/demo-ops[^\n]*(\n[^\n]*){0,4}/) ?? [''])[0]);
  await shot(c, 'policies-tools');

  await c.goto(`/agents/${NAMESPACE}/reference`);
  await settle();
  const agent = await c.root.innerText();
  check('Agent: effective permissions (status.effectivePermissions)', agent.includes('demo-ops') && agent.includes('restart_service') && agent.includes('get_status'));
  await shot(c, 'agent');

  await c.goto('/approvals');
  await c.page.getByLabel(/Show decided/).check();
  await settle();
  check('Approvals: the decided approval is listed', (await c.root.innerText()).includes('restart_service'));
  await shot(c, 'approvals');
}

async function run(kind) {
  const c = await open(kind, 'approver');
  const check = (what, ok, detail) => results.check(kind, 'approver', what, ok, detail);
  const stream = kind === 'web' ? '/events/stream' : 'sessionevents?watch=true';

  // --- a session, from the form to its end -------------------------------------------------
  const session = await createSession(c, 'reference');
  check('the session starts working', await phase(c, 'Working'));
  check('sends a message', await send(c, SCRIPT));
  check('the conversation arrives live: the agent\'s message', await seen(c, 'checking the service'));
  check('the conversation arrives live: a tool call that succeeded',
    await eventually(t => conversation(c).locator('.at-tool-event[data-status="succeeded"]', { hasText: 'get_status' }).first().waitFor({ timeout: t })));
  check('the conversation arrives over the event stream', c.calls.some(call => call.path.includes(stream) && call.status === 200), stream);
  if (kind === 'headlamp') {
    check('the plugin reaches the BFF as an aggregated API', c.calls.length > 0 && c.calls.every(call => call.path.startsWith('/clusters/main/apis/console.atalaya.dev/v1alpha1/')));
  }
  const card = conversation(c).locator('.at-approval', { hasText: 'restart_service' }).first();
  check('the approval request appears inside the conversation', await eventually(t => card.waitFor({ timeout: t })));
  check('the session waits for the approval', await phase(c, 'Awaiting approval', 30000));
  await shot(c, 'session-awaiting-approval');

  await readOnly(kind, session);

  await card.getByRole('button', { name: 'Approve' }).click();
  const dialog = c.page.getByRole('dialog');
  await dialog.getByLabel(/Comment/).fill('ok for the browser check');
  await dialog.getByRole('button', { name: 'Approve' }).click();
  check('approves the call from the conversation', await eventually(t => card.locator('.at-badge', { hasText: 'Approved' }).waitFor({ timeout: t }), 20000));
  check('the agent goes on and asks', (await seen(c, 'go on?')) && (await phase(c, 'Awaiting input', 30000)));
  check('answers the agent', await send(c, 'yes'));
  check('the session ends', (await seen(c, 'finishing')) && (await phase(c, 'Completed', 60000)));
  await shot(c, 'session-completed');

  // --- another session: first message in the form, a model call, cancel, delete ----------
  const other = await createSession(c, 'reference-llm', 'use demo-ops__get_status {"service":"web"}');
  check('the first message of the form reaches the agent, which answers', (await phase(c, 'Awaiting input', 180000)) && (await conversation(c).locator('.at-message[data-role="agent"]').count()) > 0);
  await c.page.getByRole('button', { name: 'Cancel session' }).click();
  await c.page.getByRole('dialog').getByRole('button', { name: 'Cancel session' }).click();
  check('cancels the session', await phase(c, 'Cancelled', 60000));
  check('the cancellation went through the BFF', c.calls.some(call => call.method === 'POST' && call.path.endsWith(`/sessions/${other}/cancel`) && call.status === 202));
  await c.goto('/sessions');
  const row = c.page.locator('tbody tr', { hasText: other });
  check('the cancelled session stays in the list', (await eventually(t => row.waitFor({ timeout: t }), 10000)) && (await row.innerText()).includes('Cancelled'));
  await shot(c, 'sessions');
  await c.goto(`/sessions/${NAMESPACE}/${other}`);
  await c.page.getByRole('button', { name: 'Delete session' }).click();
  await c.page.getByRole('dialog').getByRole('button', { name: `Delete ${other}` }).click();
  await c.page.locator('.at-page-title h1', { hasText: 'Sessions' }).waitFor();
  check('deleting is a separate, confirmed action', await eventually(t => c.page.locator('tbody tr', { hasText: other }).waitFor({ state: 'detached', timeout: t }), 15000));

  await views(c, session);
  check('no error was thrown in the page', c.errors.length === 0, c.errors.join('; ').slice(0, 200));
  await c.close();
}

for (const kind of CONSOLES) {
  try {
    await run(kind);
  } catch (error) {
    results.check(kind, '-', 'the run finished', false, String(error).split('\n')[0]);
  }
}
await close();
console.log(`\n${results.rows.length - results.failed()} passed, ${results.failed()} failed`);
process.exit(results.failed() > 0 ? 1 : 0);
