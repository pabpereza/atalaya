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

// The user signs in with a Kubernetes token. The console keeps it in
// sessionStorage only: it lasts as long as the tab, is never written to disk
// storage shared between tabs, and is sent only to this origin.

const TOKEN_KEY = 'atalaya.token';

export interface Session {
  token: string;
  /** Name the API server knows the user by. */
  username: string;
}

export function storedToken(): string | null {
  try {
    return window.sessionStorage.getItem(TOKEN_KEY);
  } catch {
    return null;
  }
}

export function storeToken(token: string | null): void {
  try {
    if (token) window.sessionStorage.setItem(TOKEN_KEY, token);
    else window.sessionStorage.removeItem(TOKEN_KEY);
  } catch {
    // Without storage the session lasts until the page is reloaded.
  }
}

export class SignInError extends Error {}

/**
 * Checks a token against the API server and returns who it belongs to. The
 * SelfSubjectReview is answered for any authenticated user, whatever their RBAC.
 */
export async function signIn(token: string, fetcher: typeof fetch = fetch): Promise<Session> {
  // fetch throws on a header it cannot send, which would read as an
  // unreachable API: a token with spaces or other characters is said to be one.
  if (!/^[\x21-\x7e]+$/.test(token)) {
    throw new SignInError('The token has characters a Kubernetes token cannot have: paste it again, in one piece.');
  }
  let response: Response;
  try {
    response = await fetcher('/k8s/apis/authentication.k8s.io/v1/selfsubjectreviews', {
      method: 'POST',
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({ apiVersion: 'authentication.k8s.io/v1', kind: 'SelfSubjectReview' }),
    });
  } catch {
    throw new SignInError('The Kubernetes API cannot be reached from the console.');
  }
  if (response.status === 401) throw new SignInError('The API server rejected the token: it is not valid or has expired.');
  if (!response.ok) throw new SignInError(`The API server answered ${response.status} while checking the token.`);
  let username = '';
  try {
    const review = await response.json();
    username = review?.status?.userInfo?.username ?? '';
  } catch {
    throw new SignInError('The Kubernetes API did not answer as expected. Is the console served behind its backend?');
  }
  if (!username) throw new SignInError('The API server did not say who the token belongs to.');
  return { token, username };
}
