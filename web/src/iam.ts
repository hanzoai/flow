/**
 * Sign-in through Hanzo IAM (OIDC authorization code + PKCE) and the /v1/flow
 * client that carries its bearer. The canvas is the browser half of Hanzo
 * Factory, so it signs in as Factory's client, hanzo-git, with a code bound by
 * PKCE and no secret; discovery, token, refresh and userinfo all go to
 * api.hanzo.ai. The SDK keeps the session in localStorage (`hanzo_iam_*`).
 */
import { IAM } from '@hanzo/iam/browser';

import { API, client } from './api.ts';
import { BASE } from './route.tsx';

export const CALLBACK = '/callback';

let sdk: IAM | null = null;

function iam(): IAM {
  sdk ??= new IAM({
    serverUrl: API,
    clientId: 'hanzo-git',
    organization: 'hanzo',
    redirectUri: location.origin + BASE + CALLBACK,
    proxyBaseUrl: API,
    scope: 'openid profile email',
  });
  return sdk;
}

/** Leave for IAM's sign-in; it returns to CALLBACK. */
export async function signIn(): Promise<void> {
  location.replace(await iam().getSigninUrl());
}

/** Finish the sign-in IAM returned to this page with. */
export async function complete(): Promise<void> {
  await iam().handleCallback();
}

/** The access token, refreshed when expired; null when signed out. */
export function token(): Promise<string | null> {
  return iam().getValidAccessToken();
}

export function signOut(): Promise<void> {
  return iam().logout();
}

const REAUTH = 'hanzo_flow_reauth';
const REAUTH_WINDOW = 60_000;

/**
 * The API refused the bearer: drop it and sign in again. A token minted within
 * the last minute that is refused too is not retried, so a server that never
 * accepts the token shows its 401 instead of redirecting in a loop.
 */
function reauth(): void {
  const last = Number(sessionStorage.getItem(REAUTH) ?? 0);
  if (Date.now() - last < REAUTH_WINDOW) return;
  sessionStorage.setItem(REAUTH, String(Date.now()));
  iam().clearTokens();
  signIn().catch((e: unknown) => console.error('sign-in failed', e));
}

/** The /v1/flow API as the signed-in user. */
export const flow = client({ token, fetch, unauthorized: reauth });
