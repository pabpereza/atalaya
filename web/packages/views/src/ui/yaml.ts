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

// A small YAML writer for the objects the console is about to apply. It covers
// what JSON can hold (maps, lists, strings, numbers, booleans, null) and quotes
// every string that YAML could read as something else, so that the text shown
// is exactly the object sent. No parser: the console never reads YAML.

const PLAIN = /^[A-Za-z_/][A-Za-z0-9_./-]*$/;
const RESERVED = /^(true|false|yes|no|on|off|null|~)$/i;

function scalar(value: unknown): string {
  if (value === null || value === undefined) return 'null';
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  const text = String(value);
  if (PLAIN.test(text) && !RESERVED.test(text)) return text;
  return JSON.stringify(text);
}

const isMap = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

function lines(value: unknown, indent: string): string[] {
  if (Array.isArray(value)) {
    if (value.length === 0) return [`${indent}[]`];
    return value.flatMap(item => {
      if (isMap(item) || Array.isArray(item)) {
        const inner = lines(item, `${indent}  `);
        // The first line of the item goes next to the dash.
        return [`${indent}- ${inner[0].trimStart()}`, ...inner.slice(1)];
      }
      return [`${indent}- ${scalar(item)}`];
    });
  }
  if (isMap(value)) {
    const entries = Object.entries(value).filter(([, item]) => item !== undefined);
    if (entries.length === 0) return [`${indent}{}`];
    return entries.flatMap(([key, item]) => {
      const name = scalar(key);
      if (Array.isArray(item) && item.length > 0) return [`${indent}${name}:`, ...lines(item, indent)];
      if (isMap(item) && Object.keys(item).length > 0) return [`${indent}${name}:`, ...lines(item, `${indent}  `)];
      if (Array.isArray(item)) return [`${indent}${name}: []`];
      if (isMap(item)) return [`${indent}${name}: {}`];
      return [`${indent}${name}: ${scalar(item)}`];
    });
  }
  return [`${indent}${scalar(value)}`];
}

export function toYaml(value: unknown): string {
  return lines(value, '').join('\n') + '\n';
}
