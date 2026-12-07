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

// Forms generated from the OpenAPI schema the API server publishes for a CRD.
// A new field in a CRD appears in the consoles without touching this code;
// what the schema cannot express (which agents exist, for example) comes in
// through `overrides`.

import React from 'react';
import { JsonSchema } from '../kube/types';

export type FormValue = unknown;

export interface FieldOverride {
  /** Offer these values in a select instead of a free text field. */
  options?: string[];
  label?: string;
  help?: string;
  multiline?: boolean;
  placeholder?: string;
  /** Show an optional group expanded even when it is empty. */
  open?: boolean;
  /** Not required in the form although the schema requires it: the dialog fills it in when left empty. */
  optional?: boolean;
}

export interface SchemaFormProps {
  schema: JsonSchema;
  value: Record<string, FormValue>;
  onChange(value: Record<string, FormValue>): void;
  /** Keyed by dotted path under the schema root: `agent`, `limits.maxDuration`. */
  overrides?: Record<string, FieldOverride>;
  /** Paths left out of the form. */
  hidden?: string[];
  /** Errors by dotted path, as returned by `validate`. */
  errors?: Record<string, string>;
  idPrefix: string;
}

/** `maxDuration` -> "Max duration", `baseURL` -> "Base URL", `mcp` -> "MCP". */
function label(name: string): string {
  const spaced = name
    .replace(/[_-]/g, ' ')
    .replace(/([a-z0-9])([A-Z])(?=[a-z])/g, (_match, before: string, letter: string) => `${before} ${letter.toLowerCase()}`)
    .replace(/([a-z0-9])([A-Z])/g, '$1 $2');
  const words = spaced.replace(/\b(url|mcp|ssh|http|ttl|api|cidrs?)\b/gi, word => word.toUpperCase());
  return words.charAt(0).toUpperCase() + words.slice(1);
}

function isEmpty(value: FormValue): boolean {
  if (value === undefined || value === null || value === '') return true;
  if (Array.isArray(value)) return value.length === 0;
  if (typeof value === 'object') return Object.keys(value as object).length === 0;
  return false;
}

/** Drops empty strings, empty lists and empty objects, so optional fields are simply absent. */
export function prune(value: FormValue): FormValue {
  if (Array.isArray(value)) {
    const items = value.map(prune).filter(item => !isEmpty(item));
    return items.length > 0 ? items : undefined;
  }
  if (value && typeof value === 'object') {
    const out: Record<string, FormValue> = {};
    for (const [key, item] of Object.entries(value)) {
      const pruned = prune(item);
      if (!isEmpty(pruned)) out[key] = pruned;
    }
    return Object.keys(out).length > 0 ? out : undefined;
  }
  return value === '' ? undefined : value;
}

/** Checks what the schema states: required fields, patterns, lengths and ranges. */
export function validate(schema: JsonSchema, value: FormValue, path = ''): Record<string, string> {
  const errors: Record<string, string> = {};
  const at = (name: string) => (path ? `${path}.${name}` : name);
  if (schema.type === 'object' && schema.properties) {
    const object = (value ?? {}) as Record<string, FormValue>;
    for (const name of schema.required ?? []) {
      if (isEmpty(object[name])) errors[at(name)] = 'Required';
    }
    for (const [name, child] of Object.entries(schema.properties)) {
      if (!isEmpty(object[name])) Object.assign(errors, validate(child, object[name], at(name)));
    }
    return errors;
  }
  if (schema.type === 'array' && Array.isArray(value)) {
    if (schema.minItems !== undefined && value.length < schema.minItems) errors[path] = `At least ${schema.minItems}`;
    if (schema.maxItems !== undefined && value.length > schema.maxItems) errors[path] = `At most ${schema.maxItems}`;
    if (schema.items) value.forEach((item, index) => Object.assign(errors, validate(schema.items!, item, `${path}.${index}`)));
    return errors;
  }
  if (schema.type === 'string' && typeof value === 'string') {
    if (schema.minLength !== undefined && value.length < schema.minLength) errors[path] = `At least ${schema.minLength} characters`;
    if (schema.maxLength !== undefined && value.length > schema.maxLength) errors[path] = `At most ${schema.maxLength} characters`;
    if (schema.pattern) {
      try {
        if (!new RegExp(schema.pattern).test(value)) errors[path] = `Must match ${schema.pattern}`;
      } catch {
        // RE2 syntax the browser cannot compile: the API server validates it.
      }
    }
  }
  if ((schema.type === 'integer' || schema.type === 'number') && typeof value === 'number') {
    if (schema.minimum !== undefined && value < schema.minimum) errors[path] = `Minimum ${schema.minimum}`;
    if (schema.maximum !== undefined && value > schema.maximum) errors[path] = `Maximum ${schema.maximum}`;
  }
  return errors;
}

interface FieldProps {
  name: string;
  path: string;
  schema: JsonSchema;
  value: FormValue;
  required: boolean;
  onChange(value: FormValue): void;
  form: SchemaFormProps;
}

function describe(schema: JsonSchema, override?: FieldOverride): string | undefined {
  const text = override?.help ?? schema.description;
  if (!text) return undefined;
  const hint = schema.default !== undefined ? ` Default: ${String(schema.default)}.` : '';
  return text.split('\n')[0] + hint;
}

function isSimpleMap(schema: JsonSchema): boolean {
  const values = schema.additionalProperties;
  return (
    schema.type === 'object' &&
    !schema.properties &&
    typeof values === 'object' &&
    // Labels and environment (strings), and quantities such as cpu and memory (integer or string).
    (values.type === 'string' || values['x-kubernetes-int-or-string'] === true)
  );
}

const isObjectList = (schema: JsonSchema) =>
  schema.type === 'array' && schema.items?.type === 'object' && !!schema.items.properties;

const SECRET_REF_NOTE =
  'A reference to where the secret is kept, never its value: the console cannot read or write secrets.';

function Field(props: FieldProps) {
  const { schema, path, form } = props;
  // Overrides are keyed without list positions: `allow.hosts` applies to every item of `allow`.
  const override = form.overrides?.[path] ?? form.overrides?.[path.replace(/\.\d+(?=\.|$)/g, '')];
  const id = `${form.idPrefix}-${path.replace(/\./g, '-')}`;
  const helpId = `${id}-help`;
  const error = form.errors?.[path];
  const help = describe(schema, override);
  const title = override?.label ?? label(props.name);
  const required = props.required && !override?.optional;
  // An optional group starts open when it has something in it; after that only the user opens or closes
  // it, so that it never folds while a field inside it is being cleared.
  const [startsOpen] = React.useState(() => !isEmpty(prune(props.value)) || !!override?.open);

  // Hidden paths too: `deny.connector` hides that field in every item of `deny`.
  if (form.hidden?.includes(path) || form.hidden?.includes(path.replace(/\.\d+(?=\.|$)/g, ''))) return null;

  if (isObjectList(schema)) {
    return <ObjectListField {...props} required={required} id={id} title={title} help={help} error={error} />;
  }

  // Nested object: its own group. Optional groups start collapsed to keep the form short.
  if (schema.type === 'object' && schema.properties) {
    const object = (props.value ?? {}) as Record<string, FormValue>;
    const children = Object.entries(schema.properties).map(([name, child]) => (
      <Field
        key={name}
        name={name}
        path={`${path}.${name}`}
        schema={child}
        value={object[name]}
        required={schema.required?.includes(name) ?? false}
        onChange={value => props.onChange({ ...object, [name]: value })}
        form={form}
      />
    ));
    if (required) {
      return (
        <fieldset className="at-fieldset">
          <legend>{title}</legend>
          {help && <div className="at-help">{help}</div>}
          {props.name === 'secretRef' && <div className="at-help">{SECRET_REF_NOTE}</div>}
          {children}
        </fieldset>
      );
    }
    return (
      <details className="at-details" open={startsOpen || undefined}>
        <summary>{title} (optional)</summary>
        <div className="at-fieldset">
          {help && <div className="at-help">{help}</div>}
          {props.name === 'secretRef' && <div className="at-help">{SECRET_REF_NOTE}</div>}
          {children}
        </div>
      </details>
    );
  }

  const common = {
    id,
    'aria-describedby': help || error ? helpId : undefined,
    'aria-invalid': error ? true : undefined,
    'aria-required': required || undefined,
  };
  let control: React.ReactNode;

  const options = override?.options ?? (schema.enum as string[] | undefined);
  if (schema.type === 'string' && options) {
    control = (
      <select
        {...common}
        className="at-select"
        value={(props.value as string) ?? ''}
        onChange={event => props.onChange(event.target.value || undefined)}
      >
        <option value="">{schema.default !== undefined ? `Default (${String(schema.default)})` : 'Select…'}</option>
        {options.map(option => (
          <option key={option} value={option}>
            {option}
          </option>
        ))}
      </select>
    );
  } else if (schema.type === 'string' || (!schema.type && schema['x-kubernetes-int-or-string'])) {
    control = override?.multiline ? (
      <textarea
        {...common}
        className="at-textarea"
        rows={4}
        placeholder={override?.placeholder}
        value={(props.value as string) ?? ''}
        onChange={event => props.onChange(event.target.value)}
      />
    ) : (
      <input
        {...common}
        className="at-input"
        type="text"
        placeholder={override?.placeholder ?? (schema.default !== undefined ? String(schema.default) : undefined)}
        value={(props.value as string) ?? ''}
        onChange={event => props.onChange(event.target.value)}
      />
    );
  } else if (schema.type === 'integer' || schema.type === 'number') {
    control = (
      <input
        {...common}
        className="at-input"
        type="number"
        min={schema.minimum}
        max={schema.maximum}
        step={schema.type === 'integer' ? 1 : 'any'}
        placeholder={schema.default !== undefined ? String(schema.default) : undefined}
        value={props.value === undefined ? '' : String(props.value)}
        onChange={event => props.onChange(event.target.value === '' ? undefined : Number(event.target.value))}
      />
    );
  } else if (schema.type === 'boolean') {
    return (
      <div className="at-field">
        <label className="at-check" htmlFor={id}>
          <input
            {...common}
            type="checkbox"
            checked={props.value === true}
            onChange={event => props.onChange(event.target.checked ? true : undefined)}
          />
          {title}
        </label>
        {help && (
          <div className="at-help" id={helpId}>
            {help}
          </div>
        )}
      </div>
    );
  } else if (schema.type === 'array' && schema.items && ['string', 'integer', 'number'].includes(schema.items.type ?? '')) {
    control = <LinesControl common={common} numeric={schema.items.type !== 'string'} value={props.value} onChange={props.onChange} />;
  } else if (isSimpleMap(schema)) {
    // String maps (labels, environment): one key=value per line.
    const object = (props.value ?? {}) as Record<string, string>;
    control = (
      <textarea
        {...common}
        className="at-textarea"
        rows={3}
        placeholder="key=value, one per line"
        defaultValue={Object.entries(object)
          .map(([k, v]) => `${k}=${v}`)
          .join('\n')}
        onChange={event => {
          const next: Record<string, string> = {};
          for (const line of event.target.value.split('\n')) {
            const index = line.indexOf('=');
            if (index > 0) next[line.slice(0, index).trim()] = line.slice(index + 1).trim();
          }
          props.onChange(next);
        }}
      />
    );
  } else {
    // Anything the generator has no specific control for is edited as JSON, so no field is unreachable.
    return <JsonField {...props} required={required} id={id} title={title} help={help} error={error} />;
  }

  return (
    <div className="at-field">
      <label htmlFor={id}>
        {title}
        {required && (
          <span className="at-required" aria-hidden="true">
            {' '}
            *
          </span>
        )}
      </label>
      {control}
      {(help || error) && (
        <div id={helpId}>
          {error && <div className="at-error-text">{error}</div>}
          {help && <div className="at-help">{help}</div>}
        </div>
      )}
    </div>
  );
}

/** Lists of scalars: one value per line. The text is kept as typed; the list is derived from it. */
function LinesControl(props: {
  common: React.TextareaHTMLAttributes<HTMLTextAreaElement>;
  numeric: boolean;
  value: FormValue;
  onChange(value: FormValue): void;
}) {
  const [text, setText] = React.useState(() => (Array.isArray(props.value) ? props.value.join('\n') : ''));
  return (
    <textarea
      {...props.common}
      className="at-textarea"
      rows={3}
      placeholder="One value per line"
      value={text}
      onChange={event => {
        setText(event.target.value);
        const values = event.target.value
          .split('\n')
          .map(line => line.trim())
          .filter(Boolean);
        props.onChange(props.numeric ? values.map(Number).filter(n => !Number.isNaN(n)) : values);
      }}
    />
  );
}

let nextItemKey = 0;

/**
 * Lists of objects (the rules of a grant, the tool rules of an agent policy):
 * one group of fields per item, with buttons to add and remove them.
 */
function ObjectListField(props: FieldProps & { id: string; title: string; help?: string; error?: string }) {
  const { schema, path, form } = props;
  const items = Array.isArray(props.value) ? (props.value as Record<string, FormValue>[]) : [];
  // Keys that stay with their item when another one is removed, so that the text typed in a field is not moved.
  const [keys, setKeys] = React.useState<number[]>(() => items.map(() => nextItemKey++));
  const itemSchema = schema.items!;
  const add = React.useRef<HTMLButtonElement>(null);

  const change = (index: number, value: Record<string, FormValue>) =>
    props.onChange(items.map((item, at) => (at === index ? value : item)));

  return (
    <fieldset className="at-fieldset at-list">
      <legend>
        {props.title}
        {props.required && (
          <span className="at-required" aria-hidden="true">
            {' '}
            *
          </span>
        )}
      </legend>
      {props.help && <div className="at-help">{props.help}</div>}
      {props.error && (
        <div className="at-error-text" role="alert">
          {props.error}
        </div>
      )}
      {items.map((item, index) => (
        <div className="at-list-item" key={keys[index] ?? index} role="group" aria-label={`${props.title} ${index + 1}`}>
          <div className="at-list-item-head">
            <span className="at-muted">
              {props.title} {index + 1}
            </span>
            <button
              type="button"
              className="at-button"
              data-variant="default"
              onClick={() => {
                props.onChange(items.filter((_item, at) => at !== index));
                setKeys(keys.filter((_key, at) => at !== index));
                add.current?.focus();
              }}
            >
              Remove<span className="at-sr-only"> {props.title} {index + 1}</span>
            </button>
          </div>
          {Object.entries(itemSchema.properties ?? {}).map(([name, child]) => (
            <Field
              key={name}
              name={name}
              path={`${path}.${index}.${name}`}
              schema={child}
              value={item?.[name]}
              required={itemSchema.required?.includes(name) ?? false}
              onChange={value => change(index, { ...item, [name]: value })}
              form={form}
            />
          ))}
        </div>
      ))}
      <div>
        <button
          type="button"
          className="at-button"
          data-variant="default"
          ref={add}
          id={props.id}
          onClick={() => {
            props.onChange([...items, {}]);
            setKeys([...keys, nextItemKey++]);
          }}
        >
          Add to {props.title.toLowerCase()}
        </button>
      </div>
    </fieldset>
  );
}

function JsonField(props: FieldProps & { id: string; title: string; help?: string; error?: string }) {
  const [text, setText] = React.useState(() => (isEmpty(props.value) ? '' : JSON.stringify(props.value, null, 2)));
  const [invalid, setInvalid] = React.useState(false);
  const helpId = `${props.id}-help`;
  return (
    <details className="at-details" open={text !== ''}>
      <summary>
        {props.title} ({props.required ? 'JSON' : 'optional, JSON'})
      </summary>
      <div className="at-field">
        <label htmlFor={props.id} className="at-sr-only">
          {props.title}
        </label>
        <textarea
          id={props.id}
          className="at-textarea at-mono"
          rows={4}
          aria-describedby={helpId}
          aria-invalid={invalid || props.error ? true : undefined}
          value={text}
          onChange={event => {
            setText(event.target.value);
            if (event.target.value.trim() === '') {
              setInvalid(false);
              props.onChange(undefined);
              return;
            }
            try {
              props.onChange(JSON.parse(event.target.value));
              setInvalid(false);
            } catch {
              setInvalid(true);
            }
          }}
        />
        <div id={helpId}>
          {(invalid || props.error) && <div className="at-error-text">{invalid ? 'Not valid JSON' : props.error}</div>}
          {props.help && <div className="at-help">{props.help}</div>}
        </div>
      </div>
    </details>
  );
}

/** Renders the fields of an object schema (usually a kind's `spec`). */
export function SchemaForm(props: SchemaFormProps) {
  const properties = props.schema.properties ?? {};
  const names = Object.keys(properties);
  const required = props.schema.required ?? [];
  // Required fields first, then the rest in the schema's order.
  names.sort((a, b) => Number(required.includes(b)) - Number(required.includes(a)));
  return (
    <>
      {names.map(name => (
        <Field
          key={name}
          name={name}
          path={name}
          schema={properties[name]}
          value={props.value[name]}
          required={required.includes(name)}
          onChange={value => props.onChange({ ...props.value, [name]: value })}
          form={props}
        />
      ))}
    </>
  );
}

/**
 * The JSON merge patch that turns `before` into `after`: changed values, and
 * `null` for what is no longer there. Lists are replaced whole, as merge patch does.
 */
export function mergePatchFor(before: FormValue, after: FormValue): FormValue {
  const isMap = (value: FormValue): value is Record<string, FormValue> =>
    typeof value === 'object' && value !== null && !Array.isArray(value);
  if (!isMap(before) || !isMap(after)) return after;
  const patch: Record<string, FormValue> = {};
  for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
    if (!(key in after) || after[key] === undefined) patch[key] = null;
    else if (JSON.stringify(before[key]) !== JSON.stringify(after[key])) patch[key] = mergePatchFor(before[key], after[key]);
  }
  return patch;
}
