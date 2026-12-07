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

// The audit trail: who did what and what the policies decided. Everything the
// view asks is one of the typed parameters of `GET /api/v1/audit` (docs/bff-api.md):
// there is no query language to write, on purpose.

import React from 'react';
import { AuditEntry, AuditParams, BffForbiddenError, BffUnavailableError, TimeRange } from '../bff/types';
import { useHost } from '../host';
import { Agent, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Breakable, Button, DataTable, Dialog, EmptyState, KeyValues, Link, Loading, Notice, Page, RangeSelect, Section } from '../ui/components';
import { count, dateTime } from '../ui/format';
import { DecisionBadge } from './Security';

const PAGE_SIZE = 50;

/** The actions the platform records (docs/bff-api.md, "Audit"), by what they are about. */
export const AUDIT_ACTIONS: { group: string; actions: [string, string][] }[] = [
  {
    group: 'Tools and connectors',
    actions: [
      ['tool.call', 'Tool call'],
      ['connector.access', 'Connector access'],
      ['connector.execute', 'Connector execution'],
      ['credential.use', 'Credential use'],
    ],
  },
  {
    group: 'Approvals',
    actions: [
      ['approval.request', 'Approval requested'],
      ['approval.approve', 'Approved'],
      ['approval.reject', 'Rejected'],
      ['approval.expire', 'Approval expired'],
      ['approval.cancel', 'Approval cancelled'],
    ],
  },
  { group: 'Network', actions: [['egress.connect', 'Outbound connection']] },
  {
    group: 'Sessions',
    actions: [
      ['message.send', 'Message sent'],
      ['session.cancel', 'Session cancelled'],
    ],
  },
  {
    group: 'Models',
    actions: [
      ['model.call', 'Model call'],
      ['model.usage', 'Model usage'],
    ],
  },
];

const ACTION_LABEL = new Map(AUDIT_ACTIONS.flatMap(group => group.actions));

export interface AuditFilter {
  action: string;
  decision: '' | NonNullable<AuditParams['decision']>;
  actor: string;
  session: string;
  text: string;
}

export const NO_FILTER: AuditFilter = { action: '', decision: '', actor: '', session: '', text: '' };

/**
 * The request for a filter. The API has one text parameter (`q`, which also matches the
 * session's name) and none for the session alone: with a session the request carries its
 * name, and `narrow` keeps the records that are really of that session.
 */
export function auditParams(filter: AuditFilter, namespace: string, range: TimeRange): AuditParams {
  const session = filter.session.trim();
  const text = filter.text.trim();
  return {
    namespace: namespace || undefined,
    range,
    action: filter.action || undefined,
    decision: filter.decision || undefined,
    actor: filter.actor.trim() || undefined,
    q: session || text || undefined,
    limit: PAGE_SIZE,
  };
}

/** What the request could not say: the session by its exact name, and the text when `q` went to the session. */
export function narrow(entries: AuditEntry[], filter: AuditFilter): AuditEntry[] {
  const session = filter.session.trim();
  if (!session) return entries;
  const text = filter.text.trim().toLowerCase();
  return entries.filter(entry => {
    if (entry.session !== session && !(entry.resource?.kind === 'AgentSession' && entry.resource.name === session)) return false;
    if (!text) return true;
    // The same fields the backend searches.
    const searched = [entry.actor.name, entry.action, entry.resource?.kind, entry.resource?.name, entry.session, entry.message];
    return searched.some(value => value?.toLowerCase().includes(text));
  });
}

/** The session a record belongs to and its namespace, when the record says both. */
export function sessionOf(entry: AuditEntry, selectedNamespace: string): { name: string; namespace?: string } | undefined {
  const name = entry.session ?? (entry.resource?.kind === 'AgentSession' ? entry.resource.name : undefined);
  if (!name) return undefined;
  // An agent acts as `<namespace>/<agent>`; a session lives in its agent's namespace.
  const fromActor = entry.actor.type === 'agent' && entry.actor.name.includes('/') ? entry.actor.name.split('/')[0] : undefined;
  return { name, namespace: entry.resource?.namespace || fromActor || selectedNamespace || undefined };
}

function SessionLink(props: { entry: AuditEntry; namespace: string; wrap?: boolean }) {
  const session = sessionOf(props.entry, props.namespace);
  if (!session) return <span className="at-muted">—</span>;
  // In a column of the table the name breaks at its hyphens only; in the record, wherever it must.
  const className = props.wrap ? 'at-id at-break' : 'at-id';
  if (!session.namespace) return <span className={className}>{session.name}</span>;
  return (
    <Link to={`/sessions/${encodeURIComponent(session.namespace)}/${encodeURIComponent(session.name)}`} className={className}>
      {session.name}
    </Link>
  );
}

function CopyButton(props: { text: string; what: string }) {
  const [copied, setCopied] = React.useState(false);
  if (typeof navigator === 'undefined' || !navigator.clipboard) return null;
  return (
    <Button
      className="at-copy"
      aria-label={`Copy the ${props.what}`}
      onClick={() => {
        navigator.clipboard.writeText(props.text).then(
          () => setCopied(true),
          () => setCopied(false)
        );
      }}
    >
      {copied ? 'Copied' : 'Copy'}
    </Button>
  );
}

/** One record, whole: what the table cuts short, the rule that decided and the trace of the request. */
function AuditDetail(props: { entry: AuditEntry; namespace: string; onClose(): void; onSession(name: string): void }) {
  const { entry } = props;
  const session = sessionOf(entry, props.namespace);
  return (
    <Dialog title="Audit record" onClose={props.onClose} footer={<Button onClick={props.onClose}>Close</Button>}>
      <KeyValues
        items={[
          ['Time', dateTime(entry.time)],
          ['Record', <code key="id">{entry.id}</code>],
          [
            'Actor',
            <>
              <Breakable text={entry.actor.name} /> <span className="at-muted">({entry.actor.type})</span>
            </>,
          ],
          [
            'Event',
            <>
              {ACTION_LABEL.get(entry.action)} <code>{entry.action}</code>
            </>,
          ],
          [
            'Resource',
            entry.resource && (
              <>
                {entry.resource.kind}{' '}
                <code>
                  <Breakable text={`${entry.resource.namespace ? `${entry.resource.namespace}/` : ''}${entry.resource.name}`} />
                </code>
              </>
            ),
          ],
          ['Decision', entry.decision ? <DecisionBadge decision={entry.decision} /> : <span className="at-muted">Not a decision</span>],
          [
            'Rule',
            entry.policyId ? (
              <code>
                <Breakable text={entry.policyId} />
              </code>
            ) : (
              <span className="at-muted">{entry.decision ? 'No rule recorded' : '—'}</span>
            ),
          ],
          [
            'Session',
            session && (
              <span className="at-detail-line">
                <SessionLink entry={entry} namespace={props.namespace} wrap />
                <Button onClick={() => props.onSession(session.name)}>Only this session</Button>
              </span>
            ),
          ],
          [
            'Trace',
            entry.traceId ? (
              <span className="at-detail-line">
                <code className="at-break">{entry.traceId}</code>
                <CopyButton text={entry.traceId} what="trace identifier" />
              </span>
            ) : (
              <span className="at-muted">No trace recorded</span>
            ),
          ],
          ['Message', entry.message],
        ]}
      />
      {entry.traceId && (
        <p className="at-help">
          Every record caused by the same request carries this trace identifier: look it up in the tracing backend to
          follow the request from end to end.
        </p>
      )}
      {session && !session.namespace && (
        <p className="at-help">The record does not say which namespace the session is in: choose a namespace to get a link to it.</p>
      )}
    </Dialog>
  );
}

type State = 'loading' | 'ready' | 'unavailable' | 'forbidden' | 'error';

export function AuditView() {
  const { bff, kube } = useHost();
  const { namespace } = useNamespace();
  const [range, setRange] = React.useState<TimeRange>('24h');
  const [draft, setDraft] = React.useState<AuditFilter>(NO_FILTER);
  const [filter, setFilter] = React.useState<AuditFilter>(NO_FILTER);
  const [entries, setEntries] = React.useState<AuditEntry[]>([]);
  const [next, setNext] = React.useState<string>();
  const [state, setState] = React.useState<State>('loading');
  const [message, setMessage] = React.useState('');
  const [more, setMore] = React.useState<{ loading: boolean; error?: string }>({ loading: false });
  const [open, setOpen] = React.useState<AuditEntry>();
  const id = React.useId();

  const params = React.useMemo(() => auditParams(filter, namespace, range), [filter, namespace, range]);

  // Each change of the filter starts a new list: an answer to an older one is dropped.
  const generation = React.useRef(0);
  React.useEffect(() => {
    const mine = ++generation.current;
    setState('loading');
    setMore({ loading: false });
    bff.audit(params).then(
      page => {
        if (generation.current !== mine) return;
        setEntries(page.items);
        setNext(page.continue);
        setState('ready');
      },
      (error: Error) => {
        if (generation.current !== mine) return;
        setMessage(error.message);
        setState(error instanceof BffUnavailableError ? 'unavailable' : error instanceof BffForbiddenError ? 'forbidden' : 'error');
      }
    );
  }, [bff, params]);

  const loadMore = () => {
    if (!next || more.loading) return;
    const mine = generation.current;
    setMore({ loading: true });
    bff.audit({ ...params, continue: next }).then(
      page => {
        if (generation.current !== mine) return;
        setEntries(previous => [...previous, ...page.items]);
        setNext(page.continue);
        setMore({ loading: false });
      },
      (error: Error) => generation.current === mine && setMore({ loading: false, error: error.message })
    );
  };

  // Names to choose an agent from, where the user may list them; typing one always works.
  const [agents, setAgents] = React.useState<string[]>([]);
  React.useEffect(() => {
    let stopped = false;
    kube.list<Agent>(RESOURCES.agents, namespace || undefined).then(
      list => !stopped && setAgents(list.items.map(agent => `${agent.metadata.namespace}/${agent.metadata.name}`).sort()),
      () => !stopped && setAgents([])
    );
    return () => {
      stopped = true;
    };
  }, [kube, namespace]);

  const apply = (value: AuditFilter) => {
    setDraft(value);
    setFilter(value);
  };
  const field = <K extends keyof AuditFilter>(key: K) => ({
    id: `${id}-${key}`,
    value: draft[key],
    onChange: (event: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setDraft({ ...draft, [key]: event.target.value }),
  });
  const filtered = (Object.keys(NO_FILTER) as (keyof AuditFilter)[]).some(key => filter[key].trim() !== '');
  const shown = narrow(entries, filter);
  const narrowed = shown.length !== entries.length;

  return (
    <Page
      title="Audit"
      description="Who did what and what the policies decided. The trail is kept apart from the agents and cannot be changed by them."
      namespaced
      actions={<RangeSelect value={range} onChange={setRange} />}
    >
      <Section title="Filter">
        <form
          className="at-filters"
          role="search"
          aria-label="Filter the audit trail"
          onSubmit={event => {
            event.preventDefault();
            setFilter(draft);
          }}
        >
          <div className="at-field">
            <label htmlFor={`${id}-action`}>Event</label>
            <select className="at-select" {...field('action')}>
              <option value="">Any event</option>
              {AUDIT_ACTIONS.map(group => (
                <optgroup key={group.group} label={group.group}>
                  {group.actions.map(([action, label]) => (
                    <option key={action} value={action}>
                      {`${label} (${action})`}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          </div>
          <div className="at-field">
            <label htmlFor={`${id}-decision`}>Decision</label>
            <select className="at-select" {...field('decision')}>
              <option value="">Any</option>
              <option value="allow">Allowed</option>
              <option value="deny">Denied</option>
              <option value="approval">Approval required</option>
            </select>
          </div>
          <div className="at-field">
            <label htmlFor={`${id}-actor`}>Agent or user</label>
            <input className="at-input" {...field('actor')} list={`${id}-agents`} placeholder="namespace/agent, or a user" autoComplete="off" />
            <datalist id={`${id}-agents`}>
              {agents.map(agent => (
                <option key={agent} value={agent} />
              ))}
            </datalist>
          </div>
          <div className="at-field">
            <label htmlFor={`${id}-session`}>Session</label>
            <input className="at-input" {...field('session')} placeholder="exact name" autoComplete="off" spellCheck={false} />
          </div>
          <div className="at-field">
            <label htmlFor={`${id}-text`}>Text</label>
            <input className="at-input" type="search" {...field('text')} placeholder="in the actor, event, resource or message" />
          </div>
          <div className="at-filters-actions">
            <Button type="submit" variant="primary">
              Apply
            </Button>
            <Button onClick={() => apply(NO_FILTER)} disabled={!filtered && JSON.stringify(draft) === JSON.stringify(NO_FILTER)}>
              Clear
            </Button>
          </div>
        </form>
      </Section>

      <Section
        title="Audit trail"
        flush
        note={
          state === 'ready' && entries.length > 0
            ? `${narrowed ? `${shown.length} of ` : ''}${count(entries.length, 'record')} loaded, newest first${next ? '; there are more' : ''}`
            : undefined
        }
      >
        {state === 'loading' && <Loading what="the audit trail" />}
        {state === 'unavailable' && (
          <EmptyState title="No audit trail yet">
            The console backend (BFF) does not serve the audit trail yet, or is not reachable in this cluster.
          </EmptyState>
        )}
        {state === 'forbidden' && (
          <EmptyState title="Your account cannot read the audit trail">
            Reading it needs access that Kubernetes RBAC has not granted you{namespace ? ` in ${namespace}` : ''}. Ask a
            cluster administrator.
          </EmptyState>
        )}
        {state === 'error' && <EmptyState title="Could not load the audit trail">{message}</EmptyState>}
        {state === 'ready' && (
          <>
            <DataTable
              caption="Audit trail"
              rows={shown}
              rowKey={e => e.id}
              empty={
                <EmptyState title={entries.length > 0 ? 'None of the records loaded so far is of this session' : filtered ? 'No record matches the filter' : 'No records in this period'}>
                  {filtered && entries.length === 0 && <Button onClick={() => apply(NO_FILTER)}>Clear the filter</Button>}
                </EmptyState>
              }
              columns={[
                { header: 'Time', cell: e => <span className="at-id">{dateTime(e.time)}</span> },
                {
                  header: 'Actor',
                  cell: e => (
                    // Room for a name of the usual length on one line, without taking it from the other columns.
                    <span style={{ display: 'block', minWidth: 132 }}>
                      <Breakable text={e.actor.name} />
                      <span className="at-cell-sub">{e.actor.type}</span>
                    </span>
                  ),
                },
                {
                  header: 'Event',
                  cell: e => (
                    // An action this list does not know is shown as it is recorded, once.
                    ACTION_LABEL.has(e.action) ? (
                      <>
                        {ACTION_LABEL.get(e.action)}
                        <code className="at-cell-sub at-nowrap">{e.action}</code>
                      </>
                    ) : (
                      <code className="at-nowrap">{e.action}</code>
                    )
                  ),
                },
                {
                  header: 'Resource',
                  cell: e =>
                    e.resource ? (
                      <>
                        {e.resource.kind}
                        <span className="at-cell-sub at-id">
                          <Breakable text={`${e.resource.namespace ? `${e.resource.namespace}/` : ''}${e.resource.name}`} />
                        </span>
                      </>
                    ) : (
                      '—'
                    ),
                },
                {
                  header: 'Decision and rule',
                  cell: e => (
                    <>
                      <DecisionBadge decision={e.decision} />
                      {e.policyId && (
                        <code className="at-cell-sub">
                          <Breakable text={e.policyId} />
                        </code>
                      )}
                    </>
                  ),
                },
                { header: 'Session', cell: e => <SessionLink entry={e} namespace={namespace} /> },
                {
                  header: 'Details',
                  pinned: true,
                  cell: e => (
                    <span className="at-row-actions">
                      <Button aria-label={`Details of the record of ${dateTime(e.time)}: ${e.action} by ${e.actor.name}`} onClick={() => setOpen(e)}>
                        Details
                      </Button>
                    </span>
                  ),
                },
              ]}
            />
            {more.error && (
              <div style={{ padding: '12px 14px 0' }}>
                <Notice tone="danger" title="Could not load more records">
                  {more.error}
                </Notice>
              </div>
            )}
            {next && (
              <div className="at-more">
                <Button onClick={loadMore} disabled={more.loading}>
                  {more.loading ? 'Loading…' : 'Load more'}
                </Button>
              </div>
            )}
          </>
        )}
      </Section>

      {open && (
        <AuditDetail
          entry={open}
          namespace={namespace}
          onClose={() => setOpen(undefined)}
          onSession={name => {
            setOpen(undefined);
            apply({ ...NO_FILTER, session: name });
          }}
        />
      )}
    </Page>
  );
}
