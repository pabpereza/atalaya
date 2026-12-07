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

// Building blocks of the views. Plain React and CSS: no component library, so
// the same code runs inside Headlamp and in the web console.

import React from 'react';
import { BffResult } from '../bff/hooks';
import { TimeRange } from '../bff/types';
import { useHost } from '../host';
import { explainKubeError, LiveState } from '../kube/hooks';
import { Condition, Namespace, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Sparkline } from './Chart';
import { age } from './format';

export type Tone = 'neutral' | 'info' | 'success' | 'warning' | 'danger';

export function Badge(props: {
  tone?: Tone;
  children: React.ReactNode;
  title?: string;
  /** A dot of the badge's color before the text. */
  dot?: boolean;
  /** The dot glows: `running` while something is happening, `waiting` while somebody is waited for. */
  active?: 'running' | 'waiting';
}) {
  return (
    <span className="at-badge" data-tone={props.tone ?? 'neutral'} data-active={props.active} title={props.title}>
      {(props.dot || props.active) && <span className="at-dot" aria-hidden="true" />}
      {props.children}
    </span>
  );
}

const PHASE_TONE: Record<string, Tone> = {
  Pending: 'neutral',
  Working: 'info',
  AwaitingInput: 'warning',
  AwaitingApproval: 'warning',
  Paused: 'warning',
  Completed: 'success',
  Failed: 'danger',
  Cancelled: 'neutral',
  Approved: 'success',
  Rejected: 'danger',
  Expired: 'neutral',
};

const PHASE_LABEL: Record<string, string> = {
  AwaitingInput: 'Awaiting input',
  AwaitingApproval: 'Awaiting approval',
};

/** A phase as it is read: "Awaiting approval" for `AwaitingApproval`. */
export const phaseLabel = (phase: string) => PHASE_LABEL[phase] ?? phase;

const PHASE_ACTIVE: Record<string, 'running' | 'waiting'> = {
  Working: 'running',
  AwaitingInput: 'waiting',
  AwaitingApproval: 'waiting',
};

/** Phase of a session or an approval. The text carries the meaning; color only reinforces it. */
export function PhaseBadge(props: { phase: string | undefined }) {
  const phase = props.phase || 'Pending';
  return (
    <Badge tone={PHASE_TONE[phase] ?? 'neutral'} dot active={PHASE_ACTIVE[phase]}>
      {PHASE_LABEL[phase] ?? phase}
    </Badge>
  );
}

export function ConditionBadge(props: { conditions: Condition[] | undefined; type: string }) {
  const condition = props.conditions?.find(c => c.type === props.type);
  if (!condition) return <Badge title={`No ${props.type} condition reported yet`}>Unknown</Badge>;
  const ok = condition.status === 'True';
  return (
    <Badge tone={ok ? 'success' : condition.status === 'False' ? 'danger' : 'neutral'} title={condition.message || condition.reason}>
      {ok ? 'Yes' : condition.status === 'False' ? 'No' : 'Unknown'}
    </Badge>
  );
}

export const Button = React.forwardRef<
  HTMLButtonElement,
  React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: 'default' | 'primary' | 'danger' }
>(function Button(props, ref) {
  const { variant, className, type, ...rest } = props;
  return (
    <button
      ref={ref}
      type={type ?? 'button'}
      className={`at-button ${className ?? ''}`}
      data-variant={variant ?? 'default'}
      {...rest}
    />
  );
});

/** A link to another view: a real anchor (new tab, copy link) that navigates through the shell. */
export function Link(props: { to: string; children: React.ReactNode; className?: string; 'aria-label'?: string }) {
  const host = useHost();
  return (
    <a
      href={host.href(props.to)}
      className={props.className}
      aria-label={props['aria-label']}
      onClick={event => {
        if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey) return;
        event.preventDefault();
        host.navigate(props.to);
      }}
    >
      {props.children}
    </a>
  );
}

export function Page(props: {
  title: string;
  description?: React.ReactNode;
  breadcrumb?: React.ReactNode;
  badge?: React.ReactNode;
  actions?: React.ReactNode;
  /** Shows the namespace filter. Cluster-scoped views leave it out. */
  namespaced?: boolean;
  children: React.ReactNode;
}) {
  const host = useHost();
  return (
    <>
      <header className="at-page-header">
        <div className="at-page-title">
          {props.breadcrumb && <div className="at-breadcrumb">{props.breadcrumb}</div>}
          <h1>
            {props.title}
            {props.badge}
            {host.simulated && (
              <Badge
                tone="warning"
                title={
                  host.simulated === 'all'
                    ? 'The console is running on simulated data, not on a cluster'
                    : 'Kubernetes objects are real; metrics, conversation, network and audit data are simulated'
                }
              >
                {host.simulated === 'all' ? 'Simulated data' : 'Simulated backend data'}
              </Badge>
            )}
          </h1>
          {props.description && <p>{props.description}</p>}
        </div>
        <div className="at-page-actions">
          {props.namespaced && <NamespaceSelect />}
          {props.actions}
        </div>
      </header>
      {props.children}
    </>
  );
}

export function Section(props: {
  title: string;
  /** A few words next to the title: the period, where the data comes from. */
  note?: React.ReactNode;
  actions?: React.ReactNode;
  flush?: boolean;
  /** Under the body, apart from it: a link to the whole of what the section shows a part of. */
  footer?: React.ReactNode;
  children: React.ReactNode;
}) {
  const id = React.useId();
  return (
    <section className="at-section" aria-labelledby={id}>
      <div className="at-section-header">
        <h2 id={id}>{props.title}</h2>
        {props.note && <span className="at-section-note">{props.note}</span>}
        {props.actions}
      </div>
      <div className={`at-section-body ${props.flush ? 'at-flush' : ''}`}>{props.children}</div>
      {props.footer && <div className="at-section-foot">{props.footer}</div>}
    </section>
  );
}

/** One choice out of a few, all in sight: buttons that say which one is pressed. */
export function Segmented<T extends string>(props: {
  label: string;
  value: T;
  options: { value: T; label: string; count?: number }[];
  onChange(value: T): void;
}) {
  return (
    <div className="at-segmented" role="group" aria-label={props.label}>
      {props.options.map(option => (
        <button key={option.value} type="button" aria-pressed={option.value === props.value} onClick={() => props.onChange(option.value)}>
          {option.label}
          {option.count !== undefined && <span className="at-segmented-count">{option.count}</span>}
        </button>
      ))}
    </div>
  );
}

export interface Column<T> {
  header: string;
  cell(row: T): React.ReactNode;
  numeric?: boolean;
  /** Stays in sight at the end of the row while the table scrolls sideways: for the action that opens the row. */
  pinned?: boolean;
}

const columnClass = (column: Column<never>) => [column.numeric && 'at-num', column.pinned && 'at-pin'].filter(Boolean).join(' ') || undefined;

export function DataTable<T>(props: {
  caption: string;
  columns: Column<T>[];
  rows: T[];
  rowKey(row: T): string;
  empty: React.ReactNode;
}) {
  if (props.rows.length === 0) return <>{props.empty}</>;
  // Where there is no room for the columns (styles.css) each row is laid out as a card, its cells one under
  // the other with the column's name before each. The roles are written out because a table laid out as
  // blocks would otherwise stop being announced as one by some browsers.
  /* eslint-disable jsx-a11y/no-redundant-roles, jsx-a11y/no-interactive-element-to-noninteractive-role */
  return (
    // Wide tables scroll sideways inside this region, which the keyboard must be able to reach and scroll.
    // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
    <div className="at-table-wrap" role="group" aria-label={`${props.caption}, table`} tabIndex={0}>
      <table className="at-table" role="table">
        <caption>{props.caption}</caption>
        <thead role="rowgroup">
          <tr role="row">
            {props.columns.map(column => (
              <th key={column.header} scope="col" role="columnheader" className={columnClass(column as Column<never>)}>
                {column.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody role="rowgroup">
          {props.rows.map(row => (
            <tr key={props.rowKey(row)} role="row">
              {props.columns.map(column => (
                <td key={column.header} role="cell" className={columnClass(column as Column<never>)} data-label={column.header}>
                  {column.cell(row)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
  /* eslint-enable jsx-a11y/no-redundant-roles, jsx-a11y/no-interactive-element-to-noninteractive-role */
}

export function EmptyState(props: { title: string; children?: React.ReactNode }) {
  return (
    <div className="at-empty">
      <strong>{props.title}</strong>
      {props.children}
    </div>
  );
}

export function Notice(props: { tone?: Tone; title: string; children?: React.ReactNode; role?: 'alert' | 'status' }) {
  const tone = props.tone ?? 'info';
  return (
    <div className="at-notice" data-tone={tone} role={props.role ?? (tone === 'danger' ? 'alert' : 'status')}>
      <strong>{props.title}</strong>
      {props.children && <p>{props.children}</p>}
    </div>
  );
}

export function Loading(props: { what?: string }) {
  return (
    <div className="at-loading" role="status">
      Loading{props.what ? ` ${props.what}` : ''}…
    </div>
  );
}

/** Explains a failed Kubernetes request, RBAC denials included. */
export function KubeErrorNotice(props: { error: Error; action: string }) {
  const { title, detail } = explainKubeError(props.error, props.action);
  return (
    <Notice tone="danger" title={title}>
      {detail}
    </Notice>
  );
}

const LIVE_LABEL: Record<LiveState, string> = {
  loading: 'Connecting',
  live: 'Live',
  reconnecting: 'Reconnecting',
  error: 'Not connected',
};

/** Says whether a list is being updated live by a watch. */
export function LiveIndicator(props: { state: LiveState }) {
  const tone: Tone = props.state === 'live' ? 'success' : props.state === 'error' ? 'danger' : 'neutral';
  return (
    <span className="at-live" data-state={props.state} role="status">
      <Badge tone={tone} dot title="Changes arrive through a Kubernetes watch, without reloading">
        {LIVE_LABEL[props.state]}
      </Badge>
    </span>
  );
}

export function StatCard(props: {
  label: string;
  value: React.ReactNode;
  hint?: React.ReactNode;
  tone?: Tone;
  to?: string;
  /** The figure's recent course, oldest first: drawn small next to it. */
  spark?: number[];
}) {
  return (
    <div className="at-stat" data-tone={props.tone}>
      <div className="at-stat-label">{props.to ? <Link to={props.to}>{props.label}</Link> : props.label}</div>
      <div className="at-stat-value">{props.value}</div>
      {props.spark && <Sparkline points={props.spark} />}
      {props.hint && <div className="at-stat-hint">{props.hint}</div>}
    </div>
  );
}

export function KeyValues(props: {
  items: [string, React.ReactNode][];
  /** The pairs one after the other on a line, for what is only looked up: less height than a column. */
  inline?: boolean;
}) {
  return (
    <dl className="at-kv" data-inline={props.inline || undefined}>
      {props.items.map(([key, value]) => (
        <React.Fragment key={key}>
          <dt>{key}</dt>
          <dd>{value === undefined || value === null || value === '' ? '—' : value}</dd>
        </React.Fragment>
      ))}
    </dl>
  );
}

/**
 * A long name (a service account, a namespaced object) that may wrap after its
 * separators instead of in the middle of a word. The text itself is unchanged.
 */
export function Breakable(props: { text: string }) {
  const parts = props.text.split(/(?<=[:/@])/);
  return (
    <>
      {parts.map((part, index) => (
        <React.Fragment key={index}>
          {index > 0 && <wbr />}
          {part}
        </React.Fragment>
      ))}
    </>
  );
}

export function Chips(props: { values: string[] | undefined; empty?: string }) {
  if (!props.values || props.values.length === 0) return <span className="at-muted">{props.empty ?? '—'}</span>;
  return (
    <span className="at-chips">
      {props.values.map(value => (
        <span className="at-chip" key={value}>
          {value}
        </span>
      ))}
    </span>
  );
}

/** The conditions of an object, one under the other: they fit a side panel as well as a wide section. */
export function Conditions(props: { conditions: Condition[] | undefined }) {
  const conditions = props.conditions ?? [];
  if (conditions.length === 0) {
    return <EmptyState title="No conditions reported yet">The operator has not reconciled this object.</EmptyState>;
  }
  return (
    <ul className="at-conditions">
      {conditions.map(c => (
        <li key={c.type}>
          <div className="at-condition-head">
            <strong>{c.type}</strong>
            <Badge tone={c.status === 'True' ? 'success' : c.status === 'False' ? 'danger' : 'neutral'} dot>
              {c.status}
            </Badge>
            {c.reason && <span className="at-id">{c.reason}</span>}
            <span className="at-condition-since" title="Since its last change">
              {age(c.lastTransitionTime)}
            </span>
          </div>
          {c.message && <p>{c.message}</p>}
        </li>
      ))}
    </ul>
  );
}

/**
 * Namespace filter. Offers the namespaces the user can list; when RBAC does not
 * allow listing them, the user types the namespace instead.
 */
export function NamespaceSelect() {
  const { kube } = useHost();
  const { namespace, setNamespace } = useNamespace();
  const [names, setNames] = React.useState<string[] | null>(null);
  const [typed, setTyped] = React.useState(namespace);
  const id = React.useId();

  React.useEffect(() => {
    let stopped = false;
    kube.list<Namespace>(RESOURCES.namespaces).then(
      list => !stopped && setNames(list.items.map(item => item.metadata.name).sort()),
      () => !stopped && setNames([])
    );
    return () => {
      stopped = true;
    };
  }, [kube]);

  if (names === null || names.length > 0) {
    const options = names ?? [];
    return (
      <label className="at-inline-label" htmlFor={id}>
        Namespace
        <select id={id} className="at-select" value={namespace} onChange={event => setNamespace(event.target.value)}>
          <option value="">All namespaces</option>
          {namespace && !options.includes(namespace) && <option value={namespace}>{namespace}</option>}
          {options.map(name => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
      </label>
    );
  }
  return (
    <form
      className="at-toolbar"
      onSubmit={event => {
        event.preventDefault();
        setNamespace(typed.trim());
      }}
    >
      <label className="at-inline-label" htmlFor={id}>
        Namespace
        <input
          id={id}
          className="at-input"
          value={typed}
          placeholder="all namespaces"
          title="Your account cannot list namespaces: type the one you work in"
          onChange={event => setTyped(event.target.value)}
          onBlur={() => setNamespace(typed.trim())}
        />
      </label>
    </form>
  );
}

const RANGES: [TimeRange, string][] = [
  ['1h', 'Last hour'],
  ['6h', 'Last 6 hours'],
  ['24h', 'Last 24 hours'],
  ['7d', 'Last 7 days'],
];

export function RangeSelect(props: { value: TimeRange; onChange(value: TimeRange): void }) {
  const id = React.useId();
  return (
    <label className="at-inline-label" htmlFor={id}>
      Period
      <select
        id={id}
        className="at-select"
        value={props.value}
        onChange={event => props.onChange(event.target.value as TimeRange)}
      >
        {RANGES.map(([value, label]) => (
          <option key={value} value={value}>
            {label}
          </option>
        ))}
      </select>
    </label>
  );
}

/**
 * Renders data that comes from the BFF, or says why there is none: the endpoint
 * is not served yet, the user may not reach it, or it failed.
 */
export function BffContent<T>(props: {
  result: BffResult<T>;
  /** What the data is, for the messages: "network activity". */
  what: string;
  children(data: T): React.ReactNode;
}) {
  const { result, what } = props;
  if (result.data !== undefined) return <>{props.children(result.data)}</>;
  if (result.loading) return <Loading what={what} />;
  if (result.unavailable) {
    return (
      <EmptyState title={`No ${what} yet`}>
        The console backend (BFF) does not serve this data yet, or is not reachable in this cluster.
      </EmptyState>
    );
  }
  if (result.forbidden) {
    return (
      <EmptyState title={`Your account cannot read ${what}`}>
        Reaching the console backend needs access that Kubernetes RBAC has not granted you. Ask a cluster
        administrator.
      </EmptyState>
    );
  }
  return (
    <EmptyState title={`Could not load ${what}`}>
      {result.error?.message} <Button onClick={result.reload}>Retry</Button>
    </EmptyState>
  );
}

const FOCUSABLE =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), summary, [tabindex="0"]';

/** What the Tab key can reach inside `root`: nothing disabled, nothing inside a hidden part. */
const focusableIn = (root: Element) =>
  [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(element => !element.closest('[hidden]'));

/** Modal dialog: labelled, closes with Escape, keeps the focus inside and returns it on close. */
export function Dialog(props: {
  title: string;
  onClose(): void;
  children: React.ReactNode;
  footer?: React.ReactNode;
  /** For forms: more room than a confirmation needs. */
  wide?: boolean;
}) {
  const id = React.useId();
  const ref = React.useRef<HTMLDivElement>(null);
  const { onClose } = props;

  React.useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const body = ref.current?.querySelector('.at-dialog-body');
    // A form starts at its first field; a confirmation, at the dialog itself, so that Enter never deletes by accident.
    const first = body ? focusableIn(body).find(element => element.matches('input, textarea, select')) : undefined;
    (first ?? ref.current)?.focus();
    return () => previous?.focus?.();
  }, []);

  // Keys are handled on the document, not on the dialog: a button that is disabled while its request
  // runs loses the focus to the page, and Escape and Tab must keep working from there.
  React.useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      const dialog = ref.current;
      if (!dialog) return;
      // With two dialogs open, only the one on top answers.
      const all = document.querySelectorAll('.at-dialog');
      if (all[all.length - 1] !== dialog) return;
      if (event.key === 'Escape') {
        // The key is for this dialog alone: the shell around the views (Headlamp has its own shortcuts) must not act on it too.
        event.preventDefault();
        event.stopImmediatePropagation();
        onClose();
        return;
      }
      if (event.key !== 'Tab') return;
      const focusable = focusableIn(dialog);
      if (focusable.length === 0) return;
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      const current = document.activeElement;
      const outside = !current || !dialog.contains(current);
      if (event.shiftKey && (current === first || current === dialog || outside)) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && (current === last || outside)) {
        event.preventDefault();
        first.focus();
      }
    };
    document.addEventListener('keydown', onKeyDown, true);
    return () => document.removeEventListener('keydown', onKeyDown, true);
  }, [onClose]);

  const host = useHost();
  return (
    // The backdrop is not interactive content: it only closes the dialog when clicked outside.
    // eslint-disable-next-line jsx-a11y/no-static-element-interactions, jsx-a11y/click-events-have-key-events
    <div
      className="atalaya at-backdrop"
      data-theme={host.theme}
      style={host.themeTokens as React.CSSProperties}
      onMouseDown={event => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <div
        className="at-dialog"
        data-wide={props.wide || undefined}
        role="dialog"
        aria-modal="true"
        aria-labelledby={id}
        tabIndex={-1}
        ref={ref}
      >
        <div className="at-dialog-header">
          <h2 id={id}>{props.title}</h2>
        </div>
        <div className="at-dialog-body">{props.children}</div>
        {props.footer && <div className="at-dialog-footer">{props.footer}</div>}
      </div>
    </div>
  );
}
