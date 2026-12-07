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

// Creating, changing and deleting Agent, Connector, ConnectorGrant, AgentPolicy, PolicyBinding, Budget, ModelProvider and AgentSchedule
// from the consoles, with the forms generated from the cluster's OpenAPI.
//
// What it can check depends on who runs it:
//
//   node crud.mjs                       as console-approver, who may not write these kinds: every
//                                       form is built and filled, the YAML is reviewed, and the
//                                       refusal by RBAC is explained; Edit and Delete are disabled
//   ADMIN_TOKEN=... node crud.mjs       as a user who may (the role atalaya-platform-admin): the
//                                       objects "e2e-crud" are really created, changed and deleted
//   SIMULATED=1 CONSOLES=web node crud.mjs   the same cycle on the web console's simulated data
//
// Exits non-zero if a check fails.

import { close, CONSOLES, eventually, NAMESPACE, open, report } from './lib.mjs';

const results = report();
const simulated = process.env.SIMULATED === '1';
const allowed = simulated || !!process.env.ADMIN_TOKEN;
const user = simulated ? 'simulated' : allowed ? 'admin' : 'approver';
const namespace = simulated ? 'team-sre' : NAMESPACE;
const NAME = 'e2e-crud';

const KINDS = [
  {
    kind: 'Agent',
    what: 'the agent',
    view: '/agents',
    create: 'New agent',
    namespaced: true,
    detail: `/agents/${namespace}/${NAME}`,
    fill: async dialog => {
      await dialog.getByLabel(/^Image/).fill('atalaya.local/reference-agent:dev');
      await dialog.getByLabel('Labels').fill('e2e=crud');
    },
    yaml: ['kind: Agent', 'image: "atalaya.local/reference-agent:dev"', 'e2e: crud'],
    edit: async dialog => dialog.getByLabel('Labels').fill('e2e=crud\nedited=yes'),
    edited: 'edited=yes',
  },
  {
    kind: 'Connector',
    what: 'the connector',
    view: '/connectors',
    create: 'New connector',
    fill: async dialog => {
      await dialog.getByLabel(/^Type/).selectOption('mcp');
      await dialog.getByLabel(/^URL/).fill('http://mcp.console-demo.svc.cluster.local:8080/mcp');
      await dialog.getByLabel(/^Description/).fill('created by the browser check');
      await dialog.getByText('Auth (optional)').click();
      await dialog.getByLabel(/^Path/).fill('console-demo-mcp-credential');
    },
    // The secret is a reference; there is nowhere to type a value.
    yaml: ['kind: Connector', 'type: mcp', 'secretRef:', 'path: console-demo-mcp-credential'],
    edit: async dialog => dialog.getByLabel(/^Description/).fill('edited by the browser check'),
    edited: 'edited by the browser check',
  },
  {
    kind: 'ConnectorGrant',
    what: 'the grant',
    view: '/policies',
    tab: 'Tools',
    create: 'New grant',
    fill: async dialog => {
      const connector = dialog.getByLabel(/^Connector/);
      if ((await connector.evaluate(element => element.tagName)) === 'SELECT') await connector.selectOption({ index: 1 });
      else await connector.fill('demo-ops');
      // Who it applies to: by labels, the advanced choice, which brings the selector form.
      await dialog.getByRole('radio', { name: /Agents with these labels/ }).click();
      await dialog.getByRole('button', { name: 'Add to subjects' }).click();
      await dialog.getByText('Agent selector (optional)').click();
      await dialog.locator('details[open]', { hasText: 'Agent selector' }).getByLabel('Match labels').fill('e2e=crud');
      await dialog.getByRole('button', { name: 'Add to tools' }).click();
      const rule = dialog.getByRole('group', { name: 'Tools 1' });
      await rule.getByLabel(/^Name/).fill('read');
      await rule.getByLabel(/^Tools/).fill('get_status');
    },
    yaml: ['kind: ConnectorGrant', 'e2e: crud', 'name: read', '- get_status'],
    edit: async dialog => dialog.getByRole('group', { name: 'Tools 1' }).getByLabel(/^Tools/).fill('get_status\necho'),
    edited: 'read',
  },
  {
    kind: 'AgentPolicy',
    what: 'the agent policy',
    view: '/policies',
    tab: 'Agent policies',
    create: 'New agent policy',
    namespaced: true,
    fill: async dialog => {
      await dialog.getByLabel(/^Host/).first().fill('docs.example.org');
      await dialog.getByRole('button', { name: 'Deny sites' }).click();
      await dialog.getByLabel(/^Denied host/).first().fill('upload.example.org');
    },
    yaml: ['kind: AgentPolicy', '- docs.example.org', 'deny:', '- upload.example.org'],
    // A new policy applies to nobody: the binding dialog follows, and is left for the PolicyBinding check.
    afterCreate: async dialog => {
      await dialog.getByText(`${NAME} was created`).waitFor({ timeout: 10000 });
      await dialog.getByRole('button', { name: 'Cancel' }).click();
    },
    edit: async dialog => {
      await dialog.getByRole('button', { name: 'Add host' }).click();
      await dialog.getByLabel(/^Host/).nth(1).fill('wiki.example.org');
    },
    edited: 'wiki.example.org',
  },
  {
    kind: 'PolicyBinding',
    what: 'the policy binding',
    view: '/policies',
    tab: 'Agent policies',
    create: 'New binding',
    namespaced: true,
    fill: async dialog => {
      // The policies of the namespace are offered once it is chosen; the agents by name.
      await dialog.getByRole('checkbox', { name: simulated ? 'docs' : 'web' }).check();
      await dialog.getByRole('radio', { name: /^These agents/ }).click();
      await dialog.getByRole('group', { name: 'Agents' }).getByRole('checkbox').first().check();
    },
    yaml: ['kind: PolicyBinding', `- name: ${simulated ? 'docs' : 'web'}`, 'agents:'],
    edit: async dialog => dialog.getByRole('radio', { name: /^Every agent of the namespace/ }).click(),
    edited: 'every agent of the namespace',
  },
  {
    kind: 'Budget',
    what: 'the budget',
    view: '/usage',
    create: 'New budget',
    namespaced: true,
    fill: async dialog => {
      await dialog.getByLabel(/^Tokens/).fill('1000');
      await dialog.getByLabel(/^Cost \(EUR\)/).fill('0.50');
    },
    yaml: ['kind: Budget', 'tokens: 1000', 'costEUR: "0.50"'],
    edit: async dialog => dialog.getByLabel(/^Tokens/).fill('2000'),
    edited: '2,000',
  },
  {
    kind: 'ModelProvider',
    what: 'the model provider',
    view: '/models',
    create: 'New model provider',
    // A user who may not create providers finds the button disabled, with the reason (checked below).
    onlyAllowed: true,
    detail: `/models/${NAME}`,
    editLabel: 'Edit provider',
    deleteLabel: 'Delete provider',
    fill: async dialog => {
      // A local model server: OpenAI-compatible, no key.
      await dialog.getByLabel(/^URL/).fill('http://llm.console-demo.svc.cluster.local:8080/v1');
      await dialog.getByRole('group', { name: 'Models 1' }).getByLabel(/^Name/).fill('e2e-model');
    },
    yaml: ['kind: ModelProvider', 'type: openai-compatible', '- name: e2e-model'],
    edit: async dialog => {
      await dialog.getByRole('button', { name: 'Add to models' }).click();
      await dialog.getByRole('group', { name: 'Models 2' }).getByLabel(/^Name/).fill('e2e-model-2');
    },
    edited: 'e2e-model-2',
  },
  {
    kind: 'AgentSchedule',
    what: 'the schedule',
    view: '/schedules',
    create: 'New schedule',
    namespaced: true,
    detail: `/schedules/${namespace}/${NAME}`,
    editLabel: 'Edit schedule',
    deleteLabel: 'Delete schedule',
    fill: async dialog => {
      const agent = dialog.getByLabel(/^Agent/);
      await dialog.page().waitForTimeout(500);
      const name = simulated ? 'sre-agent' : 'reference';
      if ((await agent.evaluate(element => element.tagName)) === 'SELECT') await agent.selectOption(name);
      else await agent.fill(name);
      await dialog.getByLabel(/^Prompt/).fill('check the status');
      await dialog.getByLabel('Time zone').selectOption('UTC');
    },
    yaml: ['kind: AgentSchedule', 'input: "check the status"', 'timeZone: UTC'],
    edit: async dialog => dialog.getByLabel('Repeat').selectOption('daily'),
    edited: 'Every day at 08:00',
  },
];

async function run(kind) {
  const c = await open(kind, user, { simulated });
  const check = (what, ok, detail) => results.check(kind, user, what, ok, detail);
  const dialog = c.page.getByRole('dialog');
  const review = async item => {
    await dialog.getByRole('button', { name: 'Review YAML' }).click();
    const shown = await eventually(t => dialog.locator('pre.at-yaml').waitFor({ timeout: t }), 5000);
    const yaml = shown ? await dialog.locator('pre.at-yaml').innerText() : await dialog.innerText();
    return { ok: shown && item.yaml.every(line => yaml.includes(line)), yaml };
  };

  const goto = async item => {
    await c.goto(item.view);
    if (item.tab) await c.page.getByRole('button', { name: item.tab }).click();
  };
  for (const item of KINDS) {
    if (item.onlyAllowed && !allowed) continue;
    await goto(item);
    const create = c.page.getByRole('button', { name: item.create });
    await create.waitFor();
    if (!allowed) {
      // Where the view asks RBAC first, a user who may not create finds the button disabled, with the reason.
      await c.page.waitForTimeout(1000);
      if (await create.isDisabled()) {
        check(`${item.kind}: creating is not offered without permission, and says why`, ((await create.getAttribute('title')) ?? '').includes('not allowed to create'));
        continue;
      }
    }
    await create.click();
    await dialog.getByLabel(/^Name(\s|$)/).first().waitFor();
    if (item.namespaced) await dialog.getByLabel(/^Namespace/).fill(namespace);
    await dialog.getByLabel(/^Name(\s|$)/).first().fill(NAME);
    await item.fill(dialog);
    const reviewed = await review(item);
    check(`${item.kind}: the form from the OpenAPI schema gives the expected YAML`, reviewed.ok, reviewed.ok ? '' : reviewed.yaml.replace(/\s+/g, ' ').slice(0, 300));
    await dialog.getByRole('button', { name: 'Create' }).click();

    if (!allowed) {
      check(`${item.kind}: creating without permission is refused and explained`,
        await eventually(t => dialog.getByText(`Your account is not allowed to create ${item.what}`).waitFor({ timeout: t }), 10000));
      await c.page.keyboard.press('Escape');
      continue;
    }

    // --- a user who may: the object is really created, changed and deleted ---
    if (item.afterCreate) await item.afterCreate(dialog);
    const closed = await eventually(t => dialog.waitFor({ state: 'detached', timeout: t }), 10000);
    check(`${item.kind}: created`, closed, closed ? '' : (await dialog.innerText()).replace(/\s+/g, ' ').slice(-300));
    if (!closed) {
      await c.page.keyboard.press('Escape');
      continue;
    }
    if (item.detail) await c.goto(item.detail);
    const editButton = item.detail ? c.page.getByRole('button', { name: item.editLabel ?? `Edit ${item.kind.toLowerCase()}` }) : c.page.getByRole('button', { name: `Edit ${NAME}` }).first();
    await editButton.click();
    await dialog.getByLabel(/^Name(\s|$)/).first().waitFor();
    await item.edit(dialog);
    await dialog.getByRole('button', { name: 'Review YAML' }).click();
    await dialog.getByRole('button', { name: 'Apply changes' }).click();
    const applied = await eventually(t => dialog.waitFor({ state: 'detached', timeout: t }), 10000);
    check(`${item.kind}: changed`, applied && (await eventually(t => c.root.getByText(item.edited, { exact: false }).first().waitFor({ timeout: t }), 10000)),
      applied ? '' : (await dialog.innerText()).replace(/\s+/g, ' ').slice(-300));
    if (!applied) await c.page.keyboard.press('Escape');

    const deleteButton = item.detail ? c.page.getByRole('button', { name: item.deleteLabel ?? `Delete ${item.kind.toLowerCase()}` }) : c.page.getByRole('button', { name: `Delete ${NAME}` }).first();
    await deleteButton.click();
    check(`${item.kind}: deleting asks first`, (await dialog.innerText()).includes('This cannot be undone'));
    await dialog.getByRole('button', { name: `Delete ${NAME}` }).click();
    await dialog.waitFor({ state: 'detached', timeout: 10000 }).catch(() => undefined);
    await goto(item);
    check(`${item.kind}: deleted`, await eventually(t => c.page.getByRole('button', { name: `Edit ${NAME}` }).first().waitFor({ state: 'detached', timeout: t }), 15000)
      && !(await c.root.innerText()).includes(`/${NAME}`));
  }

  if (!allowed) {
    // What exists can be neither changed nor deleted: the buttons are disabled and say why.
    for (const [view, name, plural, tab] of [['/connectors', 'demo-ops', 'connectors'], ['/policies', 'web', 'agentpolicies', 'Agent policies'], ['/usage', 'models', 'budgets']]) {
      await c.goto(view);
      if (tab) await c.page.getByRole('button', { name: tab }).click();
      const edit = c.page.getByRole('button', { name: `Edit ${name}` }).first();
      await edit.waitFor();
      const disabled = await eventually(t => c.page.waitForFunction(label => document.querySelector(`button[aria-label="${label}"]`)?.disabled, `Edit ${name}`, { timeout: t }), 10000);
      const title = (await edit.getAttribute('title')) ?? '';
      const remove = c.page.getByRole('button', { name: `Delete ${name}` }).first();
      check(`${plural}: Edit and Delete are disabled, with the reason`, disabled && title.includes(`not allowed to patch ${plural}`) && (await remove.isDisabled()), title);
    }
    await c.goto('/models');
    const create = c.page.getByRole('button', { name: 'New model provider' });
    await create.waitFor();
    await c.page.waitForTimeout(1000);
    check('model providers: New is disabled, with the reason', (await create.isDisabled()) && ((await create.getAttribute('title')) ?? '').includes('not allowed to create model providers'));
    await c.goto(`/agents/${NAMESPACE}/reference`);
    await c.page.waitForTimeout(1500);
    check('agents: Edit and Delete are disabled, with the reason',
      (await c.page.getByRole('button', { name: 'Edit agent' }).isDisabled()) && (await c.page.getByRole('button', { name: 'Delete agent' }).isDisabled()));
  }
  check('no error was thrown in the page', c.errors.length === 0, c.errors.join('; ').slice(0, 200));
  await c.close();
}

for (const kind of CONSOLES) {
  try {
    await run(kind);
  } catch (error) {
    results.check(kind, user, 'the run finished', false, String(error).split('\n')[0]);
  }
}
await close();
console.log(`\n${results.rows.length - results.failed()} passed, ${results.failed()} failed`);
process.exit(results.failed() > 0 ? 1 : 0);
