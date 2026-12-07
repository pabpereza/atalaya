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

import React from 'react';
import { useHost } from '../host';
import { cachedCanI, explainKubeError, useKubeSchema } from '../kube/hooks';
import { KubeObject, Namespace, Resource, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Button, Dialog, KubeErrorNotice, Loading, Notice } from '../ui/components';
import { toYaml } from '../ui/yaml';
import { FieldOverride, FormValue, mergePatchFor, prune, SchemaForm, validate } from './SchemaForm';

const NAME_PATTERN = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/;
const LABEL_PATTERN = /^([a-z0-9A-Z]([-a-z0-9A-Z_./]*[a-z0-9A-Z])?)=([a-z0-9A-Z]([-a-z0-9A-Z_.]*[a-z0-9A-Z])?)?$/;

export type Spec = Record<string, FormValue>;

/** What a dialog's own fields (`custom`) work with. */
export interface CustomFields {
  spec: Spec;
  setSpec(update: (spec: Spec) => Spec): void;
  /** The namespace chosen in the form ('' for cluster-scoped kinds). */
  namespace: string;
  /** Errors by dotted path: the schema's and those of `check`. */
  errors: Record<string, string>;
  /** Prefix for element ids, unique to the dialog. */
  idPrefix: string;
  /** Whether the dialog changes an existing object. */
  editing: boolean;
}

/** What a dialog adds to the generated form, for what the schema alone cannot make easy. */
export interface FormCustomization {
  /** Top-level spec fields `custom` renders itself: kept in the object, left out of the generated form. */
  controlled?: string[];
  /** Fields of the dialog's own, between the metadata and the generated fields. */
  custom?(fields: CustomFields): React.ReactNode;
  /**
   * Checks on top of the schema's, by dotted path. They receive the object as it will be sent and the
   * values as typed (with empty rows still in place, so that list positions match the fields).
   */
  check?(spec: Spec, namespace: string, typed: Spec): Record<string, string>;
  /** Fills in what was left empty and has a default the API does not know, before checks and review. */
  complete?(spec: Spec): Spec;
}

const labelsText = (labels: Record<string, string> | undefined) =>
  Object.entries(labels ?? {})
    .map(([key, value]) => `${key}=${value}`)
    .join('\n');

function parseLabels(text: string): { labels: Record<string, string>; invalid?: string } {
  const labels: Record<string, string> = {};
  for (const line of text.split('\n').map(item => item.trim()).filter(Boolean)) {
    if (!LABEL_PATTERN.test(line)) return { labels, invalid: line };
    const index = line.indexOf('=');
    labels[line.slice(0, index)] = line.slice(index + 1);
  }
  return { labels };
}

/**
 * Dialog that creates an object of a kind, or changes an existing one. The
 * fields of `spec` come from the kind's OpenAPI schema, read from the API
 * server. Nothing is sent before the user has seen the resulting object as
 * YAML and confirmed it; the request runs with the user's credentials and an
 * RBAC denial is explained in place.
 */
export function ResourceDialog(props: {
  resource: Resource;
  title: string;
  /** What is being created or changed, for messages: "the session". */
  what: string;
  /** The object to change. Without it the dialog creates a new one. */
  existing?: KubeObject;
  /** Values the form starts with when creating. */
  initial?: Spec;
  initialName?: string;
  /** Namespace the form starts with; the selected one by default. */
  namespace?: string;
  /** Offer labels (they are what grants, policies and budgets select agents by). */
  labels?: boolean;
  /** Per-field adjustments; a function receives the namespace chosen in the form and the values typed so far. */
  overrides?: Record<string, FieldOverride> | ((namespace: string, spec: Spec) => Record<string, FieldOverride>);
  /** Paths left out of the form; a function receives the values typed so far. */
  hidden?: string[] | ((spec: Spec) => string[]);
  /** When set, the name is optional and the API server generates one with this prefix. */
  generateName?(spec: Spec): string;
  /** Shown above the form: why it comes filled in, for example. */
  note?: React.ReactNode;
  onClose(): void;
  onDone(object: KubeObject): void;
} & FormCustomization) {
  const { resource, existing, complete } = props;
  const { kube } = useHost();
  const selected = useNamespace().namespace;
  const schema = useKubeSchema(resource);
  const [name, setName] = React.useState(existing?.metadata.name ?? props.initialName ?? '');
  const [namespace, setNamespace] = React.useState(existing?.metadata.namespace ?? props.namespace ?? selected);
  const [labels, setLabels] = React.useState(labelsText(existing?.metadata.labels));
  const [spec, setSpec] = React.useState<Spec>(() => structuredClone((existing?.spec as Spec) ?? props.initial ?? {}));
  const [errors, setErrors] = React.useState<Record<string, string>>({});
  const [failure, setFailure] = React.useState<Error>();
  const [busy, setBusy] = React.useState(false);
  const [review, setReview] = React.useState(false);
  const id = React.useId();
  const confirm = React.useRef<HTMLButtonElement>(null);
  const [namespaces, setNamespaces] = React.useState<string[]>([]);
  React.useEffect(() => {
    if (!resource.namespaced || existing) return;
    let stopped = false;
    kube.list<Namespace>(RESOURCES.namespaces).then(
      list => !stopped && setNamespaces(list.items.map(item => item.metadata.name).sort()),
      () => undefined
    );
    return () => {
      stopped = true;
    };
  }, [kube, resource, existing]);
  const specSchema = schema.data?.properties?.spec;
  const hidden = typeof props.hidden === 'function' ? props.hidden(spec) : props.hidden;
  const verb = existing ? 'change' : 'create';

  // What is hidden is not sent: a connector of type mcp carries no ssh block the user cannot see.
  const visibleSpec = React.useMemo(() => {
    const copy = { ...spec };
    for (const path of hidden ?? []) if (!path.includes('.')) delete copy[path];
    const pruned = (prune(copy) ?? {}) as Spec;
    return complete ? complete(pruned) : pruned;
  }, [spec, hidden, complete]);

  const metadata = () => {
    const parsed = parseLabels(labels).labels;
    const withLabels = props.labels && Object.keys(parsed).length > 0 ? { labels: parsed } : {};
    if (existing) return { name: existing.metadata.name, namespace: existing.metadata.namespace, ...withLabels };
    return {
      ...(name ? { name } : { generateName: props.generateName!(spec) }),
      ...(resource.namespaced ? { namespace } : {}),
      ...withLabels,
    };
  };
  const object = () => ({
    apiVersion: `${resource.group}/${resource.version}`,
    kind: resource.kind,
    metadata: metadata(),
    spec: visibleSpec,
  });

  const toReview = (event: React.FormEvent) => {
    event.preventDefault();
    if (!specSchema) return;
    const schemaErrors = validate(specSchema, visibleSpec);
    // Inside a field the dialog renders itself, the custom checks speak: pruning empty rows shifts the
    // list positions the schema's errors would point at.
    for (const key of Object.keys(schemaErrors)) {
      if (props.controlled?.some(field => key.startsWith(`${field}.`))) delete schemaErrors[key];
    }
    const found = { ...schemaErrors, ...(props.check?.(visibleSpec, namespace, spec) ?? {}) };
    if (!existing) {
      if (!name && !props.generateName) found['metadata.name'] = 'Required';
      if (name && !NAME_PATTERN.test(name)) found['metadata.name'] = 'Lower case letters, digits, "-" and "."';
      if (resource.namespaced && !namespace) found['metadata.namespace'] = 'Required';
    }
    const invalid = props.labels ? parseLabels(labels).invalid : undefined;
    if (invalid) found['metadata.labels'] = `Not a label: “${invalid}”. Write key=value, one per line.`;
    setErrors(found);
    setFailure(undefined);
    if (Object.keys(found).length > 0) {
      // Take the user to the first field that needs fixing.
      requestAnimationFrame(() => document.getElementById(`${id}-form`)?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
      return;
    }
    setReview(true);
  };

  // Focus follows the step: the first field when the form arrives (the schema is read after the dialog
  // opens), the confirmation when the YAML appears, the form again when the user goes back.
  const firstField = React.useCallback(() => {
    const form = document.getElementById(`${id}-form`);
    return form?.querySelector<HTMLElement>('input:not([readonly]), select, textarea') ?? null;
  }, [id]);
  const ready = !!specSchema;
  React.useEffect(() => {
    // Only if the user has not already moved somewhere inside the form.
    if (ready && !document.activeElement?.closest('form')) firstField()?.focus();
  }, [ready, firstField]);
  const reviewed = React.useRef(false);
  React.useEffect(() => {
    if (review) confirm.current?.focus();
    else if (reviewed.current) firstField()?.focus();
    reviewed.current = review;
  }, [review, firstField]);

  const apply = async () => {
    setBusy(true);
    setFailure(undefined);
    try {
      let done: KubeObject;
      if (existing) {
        const before = existing.metadata.labels ?? {};
        const patch: Record<string, FormValue> = { spec: mergePatchFor(existing.spec as FormValue, visibleSpec) };
        if (props.labels) {
          const labelPatch = mergePatchFor(before, parseLabels(labels).labels) as Record<string, FormValue>;
          if (Object.keys(labelPatch).length > 0) patch.metadata = { labels: labelPatch };
        }
        done = await kube.patch<KubeObject>(resource, existing.metadata.namespace, existing.metadata.name, patch);
      } else {
        done = await kube.create<KubeObject>(resource, resource.namespaced ? namespace : undefined, object());
      }
      props.onDone(done);
    } catch (error) {
      setFailure(error as Error);
      setBusy(false);
    }
  };

  const formId = `${id}-form`;
  const applyLabel = existing ? 'Apply changes' : 'Create';
  return (
    <Dialog
      title={props.title}
      onClose={props.onClose}
      wide
      footer={
        review ? (
          <>
            <Button onClick={() => setReview(false)} disabled={busy}>
              Back to the form
            </Button>
            <Button variant="primary" ref={confirm} disabled={busy} onClick={apply}>
              {busy ? 'Applying…' : applyLabel}
            </Button>
          </>
        ) : (
          <>
            <Button onClick={props.onClose}>Cancel</Button>
            <Button variant="primary" type="submit" form={formId} disabled={!specSchema}>
              Review YAML
            </Button>
          </>
        )
      }
    >
      {schema.loading && <Loading what="the form" />}
      {schema.error && (
        <Notice tone="danger" title="The form could not be built">
          {explainKubeError(schema.error, `read the schema of ${resource.kind}`).detail}
        </Notice>
      )}
      {specSchema && review && (
        <div className="at-form">
          <p style={{ margin: 0 }} id={`${id}-review`}>
            This is the object the console will {existing ? 'apply' : 'create'} with your account. Nothing has been sent
            yet.
          </p>
          {/* Scrollable region: reachable by keyboard. */}
          {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
          <pre className="at-yaml" tabIndex={0} aria-labelledby={`${id}-review`}>
            {toYaml(object())}
          </pre>
          {failure && <KubeErrorNotice error={failure} action={`${verb} ${props.what}`} />}
        </div>
      )}
      {specSchema && (
        <form id={formId} className="at-form" onSubmit={toReview} noValidate hidden={review}>
          {props.note}
          {resource.namespaced && (
            <div className="at-field">
              <label htmlFor={`${id}-namespace`}>
                Namespace{' '}
                {!existing && (
                  <span className="at-required" aria-hidden="true">
                    *
                  </span>
                )}
              </label>
              <input
                id={`${id}-namespace`}
                className="at-input"
                value={namespace}
                readOnly={!!existing}
                list={`${id}-namespaces`}
                autoComplete="off"
                aria-required={existing ? undefined : 'true'}
                aria-invalid={errors['metadata.namespace'] ? true : undefined}
                aria-describedby={errors['metadata.namespace'] ? `${id}-namespace-error` : undefined}
                onChange={event => setNamespace(event.target.value.trim())}
              />
              {/* The namespaces the user may list are offered; any other can still be typed. */}
              <datalist id={`${id}-namespaces`}>
                {namespaces.map(item => (
                  <option key={item} value={item} />
                ))}
              </datalist>
              {errors['metadata.namespace'] && (
                <div className="at-error-text" id={`${id}-namespace-error`}>
                  {errors['metadata.namespace']}
                </div>
              )}
            </div>
          )}
          <div className="at-field">
            <label htmlFor={`${id}-name`}>
              Name{' '}
              {!props.generateName && !existing && (
                <span className="at-required" aria-hidden="true">
                  *
                </span>
              )}
            </label>
            <input
              id={`${id}-name`}
              className="at-input"
              value={name}
              readOnly={!!existing}
              placeholder={props.generateName ? 'Generated if left empty' : undefined}
              aria-required={props.generateName || existing ? undefined : 'true'}
              aria-invalid={errors['metadata.name'] ? true : undefined}
              aria-describedby={existing ? `${id}-name-help` : errors['metadata.name'] ? `${id}-name-error` : undefined}
              onChange={event => setName(event.target.value.trim())}
            />
            {existing && (
              <div className="at-help" id={`${id}-name-help`}>
                The name and the namespace of an object cannot change.
              </div>
            )}
            {errors['metadata.name'] && (
              <div className="at-error-text" id={`${id}-name-error`}>
                {errors['metadata.name']}
              </div>
            )}
          </div>
          {props.labels && (
            <div className="at-field">
              <label htmlFor={`${id}-labels`}>Labels</label>
              <textarea
                id={`${id}-labels`}
                className="at-textarea"
                rows={2}
                value={labels}
                placeholder="key=value, one per line"
                aria-invalid={errors['metadata.labels'] ? true : undefined}
                aria-describedby={`${id}-labels-help`}
                onChange={event => setLabels(event.target.value)}
              />
              <div id={`${id}-labels-help`}>
                {errors['metadata.labels'] && <div className="at-error-text">{errors['metadata.labels']}</div>}
                <div className="at-help">Grants, policy bindings and budgets select agents by their labels.</div>
              </div>
            </div>
          )}
          {props.custom?.({ spec, setSpec, namespace, errors, idPrefix: id, editing: !!existing })}
          <SchemaForm
            schema={specSchema}
            value={spec}
            onChange={setSpec}
            overrides={typeof props.overrides === 'function' ? props.overrides(namespace, spec) : props.overrides}
            hidden={[...(hidden ?? []), ...(props.controlled ?? [])]}
            errors={errors}
            idPrefix={id}
          />
          {Object.keys(errors).length > 0 && (
            <div className="at-error-text" role="alert">
              {Object.keys(errors).length === 1 ? 'One field needs' : `${Object.keys(errors).length} fields need`} your
              attention before the object can be reviewed.
            </div>
          )}
        </form>
      )}
    </Dialog>
  );
}

/** Confirms and deletes an object. Deleting is always its own, explicit step. */
export function DeleteDialog(props: {
  resource: Resource;
  object: KubeObject;
  /** What deleting it means, in a sentence. */
  consequence: React.ReactNode;
  onClose(): void;
  onDeleted(): void;
}) {
  const { kube } = useHost();
  const { resource, object } = props;
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<Error>();
  const where = object.metadata.namespace ? ` in ${object.metadata.namespace}` : '';

  const remove = async () => {
    setBusy(true);
    setFailure(undefined);
    try {
      await kube.remove(resource, object.metadata.namespace, object.metadata.name);
      props.onDeleted();
    } catch (error) {
      setFailure(error as Error);
      setBusy(false);
    }
  };

  return (
    <Dialog
      title={`Delete ${resource.kind} ${object.metadata.name}?`}
      onClose={props.onClose}
      footer={
        <>
          <Button onClick={props.onClose}>Keep it</Button>
          <Button variant="danger" disabled={busy} onClick={remove}>
            {busy ? 'Deleting…' : `Delete ${object.metadata.name}`}
          </Button>
        </>
      }
    >
      <p style={{ margin: 0 }}>
        <code>{object.metadata.name}</code>
        {where} will be deleted. {props.consequence} This cannot be undone.
      </p>
      {failure && <KubeErrorNotice error={failure} action={`delete ${object.metadata.name}`} />}
    </Dialog>
  );
}

/**
 * Edit and Delete for one object of a list. The buttons say why they are
 * disabled when RBAC does not let the user change the object.
 */
export function ResourceActions(props: {
  resource: Resource;
  object: KubeObject;
  what: string;
  consequence: React.ReactNode;
  labels?: boolean;
  overrides?: Record<string, FieldOverride>;
  hidden?: string[] | ((spec: Spec) => string[]);
  onDeleted?(): void;
} & FormCustomization) {
  const { resource, object } = props;
  const host = useHost();
  const [open, setOpen] = React.useState<'edit' | 'delete'>();
  const [canEdit, setCanEdit] = React.useState<boolean>();
  const [canDelete, setCanDelete] = React.useState<boolean>();
  const namespace = object.metadata.namespace;

  // Asked once per resource and namespace, however many rows the table has (see useCanI).
  React.useEffect(() => {
    let stopped = false;
    void cachedCanI(host.kube, 'patch', resource, namespace).then(value => !stopped && setCanEdit(value));
    void cachedCanI(host.kube, 'delete', resource, namespace).then(value => !stopped && setCanDelete(value));
    return () => {
      stopped = true;
    };
  }, [host.kube, resource, namespace]);

  const denied = (verb: string) =>
    `Your account is not allowed to ${verb} ${resource.plural}${namespace ? ` in ${namespace}` : ''}`;
  return (
    <span className="at-row-actions">
      <Button
        disabled={canEdit === false}
        title={canEdit === false ? denied('patch') : undefined}
        aria-label={`Edit ${object.metadata.name}`}
        onClick={() => setOpen('edit')}
      >
        Edit
      </Button>
      <Button
        variant="danger"
        disabled={canDelete === false}
        title={canDelete === false ? denied('delete') : undefined}
        aria-label={`Delete ${object.metadata.name}`}
        onClick={() => setOpen('delete')}
      >
        Delete
      </Button>
      {open === 'edit' && (
        <ResourceDialog
          resource={resource}
          existing={object}
          title={`Edit ${resource.kind} ${object.metadata.name}`}
          what={props.what}
          labels={props.labels}
          overrides={props.overrides}
          hidden={props.hidden}
          controlled={props.controlled}
          custom={props.custom}
          check={props.check}
          complete={props.complete}
          onClose={() => setOpen(undefined)}
          onDone={() => setOpen(undefined)}
        />
      )}
      {open === 'delete' && (
        <DeleteDialog
          resource={resource}
          object={object}
          consequence={props.consequence}
          onClose={() => setOpen(undefined)}
          onDeleted={() => {
            setOpen(undefined);
            props.onDeleted?.();
          }}
        />
      )}
    </span>
  );
}
