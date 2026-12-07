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

// Scheduled runs (AgentSchedule): an agent of the namespace, run
// again and again with the same prompt. The system prompt, the model and the
// connectors are the agent's own; the schedule only says what to ask and when.
// Each run is an AgentSession the operator creates, labelled with the schedule.

import React from 'react';
import { CustomFields, DeleteDialog, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride } from '../forms/SchemaForm';
import { useHost } from '../host';
import { useCanI, useKubeList } from '../kube/hooks';
import { Agent, AgentSchedule, AgentSession, Condition, LABEL_SCHEDULE, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Badge,
  Button,
  Chips,
  ConditionBadge,
  Conditions,
  DataTable,
  EmptyState,
  KeyValues,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Notice,
  Page,
  Section,
} from '../ui/components';
import {
  DAY_NAMES,
  describeCron,
  formatRun,
  fromCron,
  HOUR_STEPS,
  MINUTE_STEPS,
  nextRuns,
  parseCron,
  Periodicity,
  toCron,
  validTimeZone,
} from '../ui/cron';
import { age, count, dateTime, duration } from '../ui/format';
import { SessionsTable } from './Sessions';

export const schedulePath = (schedule: AgentSchedule) => `/schedules/${schedule.metadata.namespace}/${schedule.metadata.name}`;
const agentPath = (namespace: string | undefined, name: string) => `/agents/${namespace}/${name}`;

/** The time zone of this browser: where a new schedule starts. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
  } catch {
    return 'UTC';
  }
}

/** The prompt an agent's command sets with `--system-prompt=...` or `--system-prompt ...`, if it does. */
export function systemPrompt(command: string[] | undefined): string | undefined {
  const args = command ?? [];
  for (let index = 0; index < args.length; index++) {
    if (args[index].startsWith('--system-prompt=')) return args[index].slice('--system-prompt='.length);
    if (args[index] === '--system-prompt') return args[index + 1];
  }
  return undefined;
}

/** "Every Monday to Friday at 08:00", or the expression itself when it cannot be put in words. */
export const scheduleText = (schedule: AgentSchedule['spec']) => describeCron(schedule.schedule) ?? schedule.schedule;

const zoneOf = (schedule: AgentSchedule['spec']) => schedule.timeZone || 'UTC';

/** The next runs worked out in the browser; empty when the expression or the zone are not valid. */
function estimateRuns(schedule: AgentSchedule['spec'], count: number, from = new Date()): Date[] {
  try {
    return nextRuns(schedule.schedule, { timeZone: zoneOf(schedule), count, from });
  } catch {
    return [];
  }
}

const CONCURRENCY: Record<string, string> = {
  Forbid: 'Skip a run while the previous one is still going',
  Allow: 'Start the run alongside the active ones',
  Replace: 'Cancel the active run and start the new one',
};

/** What a Ready=False condition of a schedule means, and what to do about it. */
export function explainReady(condition: Condition | undefined): string | undefined {
  if (!condition || condition.status !== 'False') return undefined;
  const reason = condition.reason ?? '';
  if (reason === 'Suspended') return 'The schedule is suspended: no new runs start until it is resumed. Active runs go on.';
  if (reason === 'InvalidTimeZone') {
    return 'The operator does not know the time zone. Use an IANA name such as Europe/Madrid, or UTC. No run starts until it is fixed.';
  }
  if (reason === 'InvalidSchedule') {
    return 'The operator cannot read the cron expression. Edit the schedule; the form checks the expression before applying it. No run starts until it is fixed.';
  }
  if (reason === 'AgentNotFound') {
    return 'The agent does not exist in this namespace, or is not ready. A schedule only runs an agent of its own namespace. No run starts until it is fixed.';
  }
  if (reason === 'SessionNameTaken') {
    return 'A session that does not belong to this schedule already has the name of a run, so the operator does not take it over. Delete or rename that session.';
  }
  return 'The operator does not start runs while the schedule is not ready. Its message says why.';
}

// --- The form ------------------------------------------------------------------------

const KINDS: { value: Periodicity['kind']; label: string }[] = [
  { value: 'minutes', label: 'Every few minutes' },
  { value: 'hours', label: 'Every few hours' },
  { value: 'daily', label: 'Every day' },
  { value: 'weekly', label: 'Every week, on chosen days' },
  { value: 'monthly', label: 'Every month, on a day' },
  { value: 'custom', label: 'Custom cron expression' },
];

const WEEK = [1, 2, 3, 4, 5, 6, 0];

/** A new periodicity of `kind`, keeping the time of day of the current one. */
function switchKind(current: Periodicity, kind: Periodicity['kind']): Periodicity {
  const hour = 'hour' in current ? current.hour : 8;
  const minute = 'minute' in current ? current.minute : 0;
  switch (kind) {
    case 'minutes':
      return { kind, every: 15 };
    case 'hours':
      return { kind, every: 1, minute };
    case 'daily':
      return { kind, hour, minute };
    case 'weekly':
      return { kind, days: [1, 2, 3, 4, 5], hour, minute };
    case 'monthly':
      return { kind, day: 1, hour, minute };
    case 'custom':
      return { kind, expression: toCron(current) };
  }
}

const two = (value: number) => String(value).padStart(2, '0');

function timeZones(current: string | undefined): string[] {
  const supported = (Intl as unknown as { supportedValuesOf?(key: string): string[] }).supportedValuesOf?.('timeZone') ?? [];
  return [...new Set([browserTimeZone(), 'UTC', ...(current ? [current] : []), ...supported])];
}

/**
 * When it runs: a few plain choices that become a cron expression, or the
 * expression itself; the time zone; and, before anything is applied, the
 * schedule in words and its next runs.
 */
export function SchedulePicker(props: {
  idPrefix: string;
  schedule: string;
  timeZone: string | undefined;
  onSchedule(expression: string): void;
  onTimeZone(zone: string): void;
  error?: string;
  timeZoneError?: string;
  /** For the preview; tests pass a fixed instant. */
  now?: Date;
}) {
  const { idPrefix: id } = props;
  const [periodicity, setPeriodicity] = React.useState<Periodicity>(() => fromCron(props.schedule));
  const change = (next: Periodicity) => {
    setPeriodicity(next);
    // A weekly schedule without days is no schedule: the field is left empty and the check says why.
    props.onSchedule(next.kind === 'weekly' && next.days.length === 0 ? '' : toCron(next));
  };
  const zone = props.timeZone || 'UTC';
  const zones = React.useMemo(() => timeZones(props.timeZone), [props.timeZone]);
  const parsed = parseCron(props.schedule);
  const words = describeCron(props.schedule);
  let runs: Date[] = [];
  let runsError: string | undefined;
  if (parsed.ok) {
    try {
      runs = nextRuns(props.schedule, { timeZone: zone, count: 3, from: props.now });
    } catch (error) {
      runsError = (error as Error).message;
    }
  }
  // Marked while it is still wrong: the review's error is not repeated once the expression is fixed.
  const invalid = props.error && (!parsed.ok || props.schedule === '') ? true : undefined;
  const time = 'hour' in periodicity ? `${two(periodicity.hour)}:${two(periodicity.minute)}` : '';
  const setTime = (value: string) => {
    const match = value.match(/^(\d{1,2}):(\d{2})/);
    if (!match || !('hour' in periodicity)) return;
    change({ ...periodicity, hour: Math.min(23, Number(match[1])), minute: Math.min(59, Number(match[2])) });
  };

  return (
    <fieldset className="at-fieldset">
      <legend>
        When it runs
        <span className="at-required" aria-hidden="true">
          {' '}
          *
        </span>
      </legend>
      <div className="at-inline-fields">
        <div className="at-field">
          <label htmlFor={`${id}-repeat`}>Repeat</label>
          <select
            id={`${id}-repeat`}
            className="at-select"
            value={periodicity.kind}
            aria-invalid={invalid && periodicity.kind !== 'custom' && periodicity.kind !== 'weekly' ? true : undefined}
            aria-describedby={`${id}-schedule-help`}
            onChange={event => change(switchKind(periodicity, event.target.value as Periodicity['kind']))}
          >
            {KINDS.map(kind => (
              <option key={kind.value} value={kind.value}>
                {kind.label}
              </option>
            ))}
          </select>
        </div>
        {periodicity.kind === 'minutes' && (
          <div className="at-field">
            <label htmlFor={`${id}-every`}>Every</label>
            <select
              id={`${id}-every`}
              className="at-select"
              value={periodicity.every}
              onChange={event => change({ ...periodicity, every: Number(event.target.value) })}
            >
              {MINUTE_STEPS.map(step => (
                <option key={step} value={step}>
                  {step === 1 ? '1 minute' : `${step} minutes`}
                </option>
              ))}
            </select>
          </div>
        )}
        {periodicity.kind === 'hours' && (
          <>
            <div className="at-field">
              <label htmlFor={`${id}-every`}>Every</label>
              <select
                id={`${id}-every`}
                className="at-select"
                value={periodicity.every}
                onChange={event => change({ ...periodicity, every: Number(event.target.value) })}
              >
                {HOUR_STEPS.map(step => (
                  <option key={step} value={step}>
                    {step === 1 ? '1 hour' : `${step} hours`}
                  </option>
                ))}
              </select>
            </div>
            <div className="at-field">
              <label htmlFor={`${id}-minute`}>At minute</label>
              <input
                id={`${id}-minute`}
                className="at-input"
                type="number"
                min={0}
                max={59}
                step={1}
                value={periodicity.minute}
                onChange={event => {
                  const minute = Number(event.target.value);
                  if (event.target.value !== '' && minute >= 0 && minute <= 59) change({ ...periodicity, minute: Math.floor(minute) });
                }}
              />
            </div>
          </>
        )}
        {periodicity.kind === 'monthly' && (
          <div className="at-field">
            <label htmlFor={`${id}-day`}>On day</label>
            <select
              id={`${id}-day`}
              className="at-select"
              value={periodicity.day}
              aria-describedby={periodicity.day > 28 ? `${id}-day-help` : undefined}
              onChange={event => change({ ...periodicity, day: Number(event.target.value) })}
            >
              {Array.from({ length: 31 }, (_item, index) => index + 1).map(day => (
                <option key={day} value={day}>
                  {day}
                </option>
              ))}
            </select>
          </div>
        )}
        {'hour' in periodicity && (
          <div className="at-field">
            <label htmlFor={`${id}-time`}>At</label>
            <input
              id={`${id}-time`}
              className="at-input"
              type="time"
              step={60}
              required
              value={time}
              onChange={event => setTime(event.target.value)}
            />
          </div>
        )}
      </div>
      {periodicity.kind === 'monthly' && periodicity.day > 28 && (
        <div className="at-help" id={`${id}-day-help`}>
          Months without day {periodicity.day} are skipped.
        </div>
      )}
      {periodicity.kind === 'weekly' && (
        <fieldset className="at-days" aria-describedby={`${id}-schedule-help`}>
          <legend>On</legend>
          {WEEK.map((day, index) => (
            <label key={day} className="at-check at-day" htmlFor={`${id}-day-${day}`}>
              <input
                type="checkbox"
                id={`${id}-day-${day}`}
                checked={periodicity.days.includes(day)}
                aria-invalid={invalid && index === 0 ? true : undefined}
                onChange={event =>
                  change({
                    ...periodicity,
                    days: event.target.checked ? [...periodicity.days, day] : periodicity.days.filter(item => item !== day),
                  })
                }
              />
              <span aria-hidden="true">{DAY_NAMES[day].slice(0, 3)}</span>
              <span className="at-sr-only">{DAY_NAMES[day]}</span>
            </label>
          ))}
        </fieldset>
      )}
      {periodicity.kind === 'custom' && (
        <div className="at-field">
          <label htmlFor={`${id}-cron`}>Cron expression</label>
          <input
            id={`${id}-cron`}
            className="at-input at-mono"
            type="text"
            spellCheck={false}
            autoComplete="off"
            placeholder="0 8 * * 1-5"
            value={periodicity.expression}
            aria-invalid={invalid}
            aria-describedby={`${id}-cron-help ${id}-schedule-help`}
            onChange={event => change({ kind: 'custom', expression: event.target.value })}
          />
          <div className="at-help" id={`${id}-cron-help`}>
            Five fields: minute, hour, day of month, month, day of week (0 is Sunday). Lists, ranges and steps such as{' '}
            <code>1-5</code> or <code>*/15</code>, and <code>@hourly</code>, <code>@daily</code>, <code>@weekly</code>,{' '}
            <code>@monthly</code>. One minute at the finest.
          </div>
        </div>
      )}
      <div className="at-field">
        <label htmlFor={`${id}-zone`}>Time zone</label>
        <select
          id={`${id}-zone`}
          className="at-select"
          value={zone}
          aria-invalid={props.timeZoneError ? true : undefined}
          aria-describedby={`${id}-zone-help`}
          onChange={event => props.onTimeZone(event.target.value)}
        >
          {zones.map(item => (
            <option key={item} value={item}>
              {item === browserTimeZone() ? `${item} (this browser)` : item}
            </option>
          ))}
        </select>
        <div id={`${id}-zone-help`}>
          {props.timeZoneError && <div className="at-error-text">{props.timeZoneError}</div>}
          <div className="at-help">The times above are in this zone, daylight saving time included.</div>
        </div>
      </div>
      <div className="at-schedule-preview" id={`${id}-schedule-help`} aria-live="polite">
        {/* What is wrong now, as typed; the error of the last review only while nothing better is known. */}
        {!parsed.ok && props.schedule !== '' ? (
          <div className="at-error-text">{parsed.error}</div>
        ) : (
          props.error && props.schedule === '' && <div className="at-error-text">{props.error}</div>
        )}
        {words && (
          <p>
            <strong>{words}</strong> ({zone}) · <code>{props.schedule}</code>
          </p>
        )}
        {runs.length > 0 && (
          <div>
            <span className="at-muted">Next runs: </span>
            {runs.map(run => formatRun(run, zone)).join(' · ')}
          </div>
        )}
        {runsError && <div className="at-error-text">{runsError}</div>}
      </div>
    </fieldset>
  );
}

/** The agent's own definition, which every run uses as it is: model, system prompt and connectors. */
function AgentDefinition(props: { agent: Agent }) {
  const { agent } = props;
  const prompt = systemPrompt(agent.spec.command);
  const connectors = (agent.status?.effectivePermissions ?? []).map(p => p.connector);
  return (
    <div className="at-agent-definition">
      <div className="at-help">Every run uses the agent&rsquo;s own definition; the schedule does not change it:</div>
      <KeyValues
        items={[
          ['Model', agent.spec.model ? `${agent.spec.model.provider}/${agent.spec.model.name}` : 'none set'],
          [
            'System prompt',
            prompt ? (
              <pre key="p" className="at-prompt">
                {prompt}
              </pre>
            ) : (
              <span key="p" className="at-muted">
                set inside the agent&rsquo;s image
              </span>
            ),
          ],
          ['Connectors', <Chips key="c" values={connectors} empty="none" />],
        ]}
      />
    </div>
  );
}

function ScheduleFields(props: CustomFields & { agents: Agent[]; agentsVisible: boolean; now?: Date }) {
  const { spec, setSpec, errors, idPrefix: id, namespace } = props;
  const names = props.agents.filter(agent => agent.metadata.namespace === namespace).map(agent => agent.metadata.name).sort();
  const agentName = (spec.agent as string) ?? '';
  const agent = props.agents.find(item => item.metadata.namespace === namespace && item.metadata.name === agentName);
  const set = (key: string, value: unknown) => setSpec(current => ({ ...current, [key]: value }));
  const agentHelp = `${id}-agent-help`;
  const promptHelp = `${id}-prompt-help`;
  return (
    <>
      <div className="at-field">
        <label htmlFor={`${id}-agent`}>
          Agent
          <span className="at-required" aria-hidden="true">
            {' '}
            *
          </span>
        </label>
        {names.length > 0 && (!agentName || names.includes(agentName)) ? (
          <select
            id={`${id}-agent`}
            className="at-select"
            value={agentName}
            aria-required="true"
            aria-invalid={errors.agent ? true : undefined}
            aria-describedby={agentHelp}
            onChange={event => set('agent', event.target.value || undefined)}
          >
            <option value="">Select…</option>
            {names.map(name => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </select>
        ) : (
          <input
            id={`${id}-agent`}
            className="at-input"
            type="text"
            value={agentName}
            aria-required="true"
            aria-invalid={errors.agent ? true : undefined}
            aria-describedby={agentHelp}
            onChange={event => set('agent', event.target.value.trim() || undefined)}
          />
        )}
        <div id={agentHelp}>
          {errors.agent && <div className="at-error-text">{errors.agent}</div>}
          <div className="at-help">
            {props.agentsVisible || names.length > 0
              ? 'An agent of the same namespace.'
              : 'An agent of the same namespace. Your account cannot list them here: type its name.'}
          </div>
        </div>
      </div>
      {agent && <AgentDefinition agent={agent} />}
      <div className="at-field">
        <label htmlFor={`${id}-prompt`}>
          Prompt
          <span className="at-required" aria-hidden="true">
            {' '}
            *
          </span>
        </label>
        <textarea
          id={`${id}-prompt`}
          className="at-textarea"
          rows={5}
          value={(spec.input as string) ?? ''}
          placeholder="What should the agent do on every run?"
          aria-required="true"
          aria-invalid={errors.input ? true : undefined}
          aria-describedby={promptHelp}
          onChange={event => set('input', event.target.value || undefined)}
        />
        <div id={promptHelp}>
          {errors.input && <div className="at-error-text">{errors.input}</div>}
          <div className="at-help">The first message of every run. Nobody answers a scheduled run: it ends when the agent replies.</div>
        </div>
      </div>
      <SchedulePicker
        idPrefix={id}
        schedule={(spec.schedule as string) ?? ''}
        timeZone={spec.timeZone as string | undefined}
        onSchedule={value => set('schedule', value || undefined)}
        onTimeZone={value => set('timeZone', value)}
        error={errors.schedule}
        timeZoneError={errors.timeZone}
        now={props.now}
      />
    </>
  );
}

const SCHEDULE_OVERRIDES: Record<string, FieldOverride> = {
  concurrencyPolicy: {
    label: 'If the previous run is still going',
    help: 'Forbid skips the new run; Allow starts it alongside; Replace cancels the active run and starts the new one.',
  },
  historyLimit: { label: 'Finished runs kept', help: 'Older sessions of the schedule are deleted.' },
  suspend: { label: 'Suspended', help: 'No new runs start while it is suspended; the active ones go on.' },
  limits: { label: 'Limits of every run' },
};

/** Create or change a schedule. */
export function ScheduleDialog(props: {
  existing?: AgentSchedule;
  /** The agent a new schedule starts with. */
  agent?: string;
  namespace?: string;
  onClose(): void;
  onDone(schedule: AgentSchedule): void;
  now?: Date;
}) {
  const selected = useNamespace().namespace;
  const agents = useKubeList<Agent>(RESOURCES.agents, props.existing?.metadata.namespace ?? props.namespace ?? (selected || undefined));
  return (
    <ResourceDialog
      resource={RESOURCES.schedules}
      existing={props.existing}
      title={props.existing ? `Edit schedule ${props.existing.metadata.name}` : 'New schedule'}
      what="the schedule"
      namespace={props.namespace}
      initial={{ ...(props.agent ? { agent: props.agent } : {}), schedule: '0 8 * * 1-5', timeZone: browserTimeZone() }}
      overrides={SCHEDULE_OVERRIDES}
      controlled={['agent', 'input', 'schedule', 'timeZone']}
      custom={fields => (
        <ScheduleFields {...fields} agents={agents.items} agentsVisible={agents.state !== 'error'} now={props.now} />
      )}
      check={spec => {
        const errors: Record<string, string> = {};
        const expression = (spec.schedule as string | undefined) ?? '';
        if (!expression) errors.schedule = 'Choose when it runs: a weekly schedule needs at least one day';
        else {
          const parsed = parseCron(expression);
          if (!parsed.ok) errors.schedule = parsed.error;
        }
        const zone = spec.timeZone as string | undefined;
        if (zone && !validTimeZone(zone)) errors.timeZone = `Unknown time zone “${zone}”`;
        return errors;
      }}
      onClose={props.onClose}
      onDone={created => props.onDone(created as AgentSchedule)}
    />
  );
}

// --- Lists and pages -----------------------------------------------------------------

function NextRun(props: { schedule: AgentSchedule; now: number }) {
  const { schedule, now } = props;
  if (schedule.spec.suspend) return <span className="at-muted">suspended</span>;
  const next = schedule.status?.nextScheduleTime;
  if (next) {
    return <span title={dateTime(next)}>in {duration(new Date(next).getTime() - now)}</span>;
  }
  // Before the operator has reconciled it, the browser's own estimate, said as such.
  const [estimate] = estimateRuns(schedule.spec, 1, new Date(now));
  if (!estimate) return <span className="at-muted">—</span>;
  return (
    <span title={`${formatRun(estimate, zoneOf(schedule.spec))} (${zoneOf(schedule.spec)}); computed in the browser`}>
      in {duration(estimate.getTime() - now)} <span className="at-muted">(estimate)</span>
    </span>
  );
}

function LastRun(props: { schedule: AgentSchedule; now: number }) {
  const { schedule, now } = props;
  const last = schedule.status?.lastScheduleTime;
  if (!last) return <span className="at-muted">never</span>;
  const session = schedule.status?.lastSession;
  return (
    <span title={dateTime(last)}>
      {age(last, now)} ago
      {session && (
        <>
          {' · '}
          <Link to={`/sessions/${schedule.metadata.namespace}/${session}`} className="at-id">
            {session}
          </Link>
        </>
      )}
    </span>
  );
}

function When(props: { schedule: AgentSchedule }) {
  const { spec } = props.schedule;
  return (
    <span className="at-when">
      <span>{scheduleText(spec)}</span>
      <span className="at-cell-sub">
        <code>{spec.schedule}</code> · {zoneOf(spec)}
      </span>
    </span>
  );
}

const StateBadge = (props: { schedule: AgentSchedule }) =>
  props.schedule.spec.suspend ? <Badge tone="warning">Suspended</Badge> : <Badge tone="success">Active</Badge>;

const byName = (a: AgentSchedule, b: AgentSchedule) => a.metadata.name.localeCompare(b.metadata.name);

export function SchedulesTable(props: { schedules: AgentSchedule[]; showAgent?: boolean; empty: React.ReactNode }) {
  const now = Date.now();
  return (
    <DataTable
      caption="Schedules"
      rows={[...props.schedules].sort(byName)}
      rowKey={s => `${s.metadata.namespace}/${s.metadata.name}`}
      empty={props.empty}
      columns={[
        { header: 'Schedule', cell: s => <Link to={schedulePath(s)}>{s.metadata.name}</Link> },
        { header: 'Namespace', cell: s => <span className="at-nowrap">{s.metadata.namespace}</span> },
        ...(props.showAgent === false
          ? []
          : [{ header: 'Agent', cell: (s: AgentSchedule) => <Link to={agentPath(s.metadata.namespace, s.spec.agent)}>{s.spec.agent}</Link> }]),
        { header: 'When', cell: s => <When schedule={s} /> },
        { header: 'Next run', cell: s => <NextRun schedule={s} now={now} /> },
        { header: 'Last run', cell: s => <LastRun schedule={s} now={now} /> },
        { header: 'State', cell: s => <StateBadge schedule={s} /> },
        { header: 'Ready', cell: s => <ConditionBadge conditions={s.status?.conditions} type="Ready" /> },
      ]}
    />
  );
}

export function SchedulesView() {
  const host = useHost();
  const { namespace } = useNamespace();
  const schedules = useKubeList<AgentSchedule>(RESOURCES.schedules, namespace || undefined);
  const [creating, setCreating] = React.useState(false);

  return (
    <Page
      title="Schedules"
      description="Agents that run on their own, again and again, with the same prompt. Every run is a session that goes through the same grants, budgets and approvals as any other."
      badge={<LiveIndicator state={schedules.state} />}
      namespaced
      actions={
        <Button variant="primary" onClick={() => setCreating(true)}>
          New schedule
        </Button>
      }
    >
      {schedules.error && schedules.state === 'error' ? (
        <KubeErrorNotice error={schedules.error} action={`list schedules in ${namespace || 'all namespaces'}`} />
      ) : (
        <Section title={count(schedules.items.length, 'schedule')} flush>
          {schedules.state === 'loading' ? (
            <Loading what="schedules" />
          ) : (
            <SchedulesTable
              schedules={schedules.items}
              empty={<EmptyState title="No schedules">Run an agent periodically with &ldquo;New schedule&rdquo;.</EmptyState>}
            />
          )}
        </Section>
      )}
      {creating && (
        <ScheduleDialog onClose={() => setCreating(false)} onDone={created => host.navigate(schedulePath(created))} />
      )}
    </Page>
  );
}

export function ScheduleDetailView(props: { namespace: string; name: string }) {
  const { namespace, name } = props;
  const host = useHost();
  const schedules = useKubeList<AgentSchedule>(RESOURCES.schedules, namespace);
  const sessions = useKubeList<AgentSession>(RESOURCES.sessions, namespace);
  const canEdit = useCanI('patch', RESOURCES.schedules, namespace);
  const canDelete = useCanI('delete', RESOURCES.schedules, namespace);
  const [open, setOpen] = React.useState<'edit' | 'delete'>();
  const [toggling, setToggling] = React.useState(false);
  const [failure, setFailure] = React.useState<Error>();
  const schedule = schedules.items.find(s => s.metadata.name === name);
  const breadcrumb = (
    <>
      <Link to="/schedules">Schedules</Link> / {namespace}
    </>
  );

  if (schedules.error && schedules.state === 'error') {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        <KubeErrorNotice error={schedules.error} action={`read schedules in ${namespace}`} />
      </Page>
    );
  }
  if (!schedule) {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        {schedules.state === 'loading' ? (
          <Loading what="the schedule" />
        ) : (
          <EmptyState title="Schedule not found">
            There is no schedule &ldquo;{name}&rdquo; in {namespace}.
          </EmptyState>
        )}
      </Page>
    );
  }

  const { spec, status } = schedule;
  const now = Date.now();
  const runs = sessions.items.filter(s => s.metadata.labels?.[LABEL_SCHEDULE] === name);
  const ready = status?.conditions?.find(c => c.type === 'Ready');
  const explanation = explainReady(ready);
  const estimate = spec.suspend ? [] : estimateRuns(spec, 3, new Date(now));
  const denied = (verb: string) => `Your account is not allowed to ${verb} schedules in ${namespace}`;

  const toggle = async () => {
    setToggling(true);
    setFailure(undefined);
    try {
      // Merge patch: null removes the field, which is the same as false.
      await host.kube.patch(RESOURCES.schedules, namespace, name, { spec: { suspend: spec.suspend ? null : true } });
    } catch (error) {
      setFailure(error as Error);
    } finally {
      setToggling(false);
    }
  };

  return (
    <Page
      title={name}
      breadcrumb={breadcrumb}
      badge={<LiveIndicator state={schedules.state} />}
      actions={
        <>
          <Button
            variant={spec.suspend ? 'primary' : 'default'}
            disabled={canEdit === false || toggling}
            title={canEdit === false ? denied('change') : undefined}
            onClick={toggle}
          >
            {spec.suspend ? 'Resume' : 'Suspend'}
          </Button>
          <Button disabled={canEdit === false} title={canEdit === false ? denied('change') : undefined} onClick={() => setOpen('edit')}>
            Edit schedule
          </Button>
          <Button
            variant="danger"
            disabled={canDelete === false}
            title={canDelete === false ? denied('delete') : undefined}
            onClick={() => setOpen('delete')}
          >
            Delete schedule
          </Button>
        </>
      }
    >
      {failure && <KubeErrorNotice error={failure} action={spec.suspend ? 'resume the schedule' : 'suspend the schedule'} />}
      {explanation && (
        <Notice tone="warning" title={`Not ready${ready?.reason ? `: ${ready.reason}` : ''}`}>
          {explanation}
          {ready?.message ? ` Operator: “${ready.message}”.` : ''}
        </Notice>
      )}
      <div className="at-grid">
        <Section title="Definition">
          <KeyValues
            items={[
              ['Agent', <Link key="a" to={agentPath(namespace, spec.agent)}>{spec.agent}</Link>],
              [
                'Prompt',
                <pre key="p" className="at-prompt">
                  {spec.input}
                </pre>,
              ],
              ['When', scheduleText(spec)],
              ['Expression', <code key="e">{spec.schedule}</code>],
              ['Time zone', zoneOf(spec)],
              ['If still running', CONCURRENCY[spec.concurrencyPolicy ?? 'Forbid']],
              ['Finished runs kept', String(spec.historyLimit ?? 5)],
              ['Max duration of a run', spec.limits?.maxDuration ?? '30m (default)'],
              ['Created', `${age(schedule.metadata.creationTimestamp)} ago`],
            ]}
          />
        </Section>
        <Section title="Status">
          <KeyValues
            items={[
              ['State', <StateBadge key="s" schedule={schedule} />],
              ['Next run', <NextRun key="n" schedule={schedule} now={now} />],
              [
                'Next runs (estimate)',
                estimate.length > 0 ? estimate.map(run => formatRun(run, zoneOf(spec))).join(' · ') : undefined,
              ],
              ['Last run', <LastRun key="l" schedule={schedule} now={now} />],
              [
                'Active runs',
                (status?.active ?? []).length > 0 ? (
                  <span key="r" className="at-chips">
                    {(status?.active ?? []).map(session => (
                      <Link key={session} to={`/sessions/${namespace}/${session}`} className="at-id">
                        {session}
                      </Link>
                    ))}
                  </span>
                ) : (
                  <span key="r" className="at-muted">
                    none
                  </span>
                ),
              ],
            ]}
          />
        </Section>
      </div>

      <Section title="Conditions" flush>
        <Conditions conditions={status?.conditions} />
      </Section>

      <Section title={`Runs (${runs.length})`} note="Sessions the schedule created" flush>
        {sessions.error && sessions.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={sessions.error} action={`list sessions in ${namespace}`} />
          </div>
        ) : (
          <SessionsTable
            sessions={runs}
            showAgent={false}
            empty={
              <EmptyState title="No runs yet">
                {spec.suspend ? 'The schedule is suspended.' : 'The first session appears here when the schedule is due.'}
              </EmptyState>
            }
          />
        )}
      </Section>

      {open === 'edit' && (
        <ScheduleDialog existing={schedule} onClose={() => setOpen(undefined)} onDone={() => setOpen(undefined)} />
      )}
      {open === 'delete' && (
        <DeleteDialog
          resource={RESOURCES.schedules}
          object={schedule}
          consequence={`No more runs start, and the ${count(runs.length, 'session')} it created are deleted with it.`}
          onClose={() => setOpen(undefined)}
          onDeleted={() => host.navigate('/schedules')}
        />
      )}
    </Page>
  );
}

/** The schedules that run an agent, for the agent's page. */
export function AgentSchedules(props: { namespace: string; agent: string }) {
  const host = useHost();
  const schedules = useKubeList<AgentSchedule>(RESOURCES.schedules, props.namespace);
  const [creating, setCreating] = React.useState(false);
  const own = schedules.items.filter(s => s.spec.agent === props.agent);
  return (
    <Section title={`Schedules (${own.length})`} flush actions={<Button onClick={() => setCreating(true)}>New schedule</Button>}>
      {schedules.error && schedules.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={schedules.error} action={`list schedules in ${props.namespace}`} />
        </div>
      ) : schedules.state === 'loading' ? (
        <Loading what="schedules" />
      ) : (
        <SchedulesTable
          schedules={own}
          showAgent={false}
          empty={<EmptyState title="No schedule runs this agent">Run it periodically with &ldquo;New schedule&rdquo;.</EmptyState>}
        />
      )}
      {creating && (
        <ScheduleDialog
          agent={props.agent}
          namespace={props.namespace}
          onClose={() => setCreating(false)}
          onDone={created => host.navigate(schedulePath(created))}
        />
      )}
    </Section>
  );
}

