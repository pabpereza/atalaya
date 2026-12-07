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

// The namespace filter is shared by every view and survives navigation. Each
// route of the Headlamp plugin mounts the views separately, so the choice is
// kept in sessionStorage rather than only in React state.

const STORAGE_KEY = 'atalaya.namespace';

interface NamespaceState {
  /** Selected namespace; empty means every namespace the user can list. */
  namespace: string;
  setNamespace(namespace: string): void;
}

const NamespaceContext = React.createContext<NamespaceState>({ namespace: '', setNamespace: () => undefined });

function stored(): string {
  try {
    return window.sessionStorage.getItem(STORAGE_KEY) ?? '';
  } catch {
    return '';
  }
}

export function NamespaceProvider(props: { children: React.ReactNode }) {
  const [namespace, setValue] = React.useState(stored);
  const setNamespace = React.useCallback((value: string) => {
    setValue(value);
    try {
      window.sessionStorage.setItem(STORAGE_KEY, value);
    } catch {
      // Storage may be disabled; the choice then lasts as long as the view.
    }
  }, []);
  const state = React.useMemo(() => ({ namespace, setNamespace }), [namespace, setNamespace]);
  return <NamespaceContext.Provider value={state}>{props.children}</NamespaceContext.Provider>;
}

export function useNamespace(): NamespaceState {
  return React.useContext(NamespaceContext);
}
