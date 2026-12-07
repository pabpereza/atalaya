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
import { BffClient, BffForbiddenError, BffUnavailableError } from './types';

export interface BffResult<T> {
  data?: T;
  loading: boolean;
  /** The BFF does not serve this yet, or cannot be reached: show an empty state. */
  unavailable: boolean;
  /** The user may not reach the BFF (RBAC on its aggregated API, or its own per-namespace authorization). */
  forbidden: boolean;
  error?: Error;
  reload(): void;
}

/** Runs one BFF call and keeps its result; `deps` decide when it runs again. */
export function useBff<T>(call: (bff: BffClient) => Promise<T>, deps: React.DependencyList): BffResult<T> {
  const { bff } = useHost();
  const [generation, setGeneration] = React.useState(0);
  const [result, setResult] = React.useState<Omit<BffResult<T>, 'reload'>>({
    loading: true,
    unavailable: false,
    forbidden: false,
  });

  React.useEffect(() => {
    let stopped = false;
    setResult(previous => ({ ...previous, loading: true }));
    call(bff).then(
      data => !stopped && setResult({ data, loading: false, unavailable: false, forbidden: false }),
      (error: Error) =>
        !stopped &&
        setResult({
          loading: false,
          unavailable: error instanceof BffUnavailableError,
          forbidden: error instanceof BffForbiddenError,
          error,
        })
    );
    return () => {
      stopped = true;
    };
    // The caller lists what the call depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bff, generation, ...deps]);

  const reload = React.useCallback(() => setGeneration(value => value + 1), []);
  return { ...result, reload };
}
