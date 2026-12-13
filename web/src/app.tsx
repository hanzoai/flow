/**
 * The shell: theme, sign-in gate, header and the three routes —
 * `/` workflows, `/w/{id}` editor, `/callback` sign-in completion — all under
 * factory.hanzo.ai/flow (route.tsx BASE).
 */
import { GuiProvider, Text, Theme, XStack, YStack } from '@hanzo/gui';
import { Button } from '@hanzo/ui/primitives/Button';
import { Spinner } from '@hanzo/ui/primitives/Spinner';
import { useEffect, useState, useSyncExternalStore, type ReactNode } from 'react';

import config from '../gui.config.ts';
import { describe } from './api.ts';
import { Editor } from './editor.tsx';
import { CALLBACK, complete, signIn, signOut, token } from './iam.ts';
import { Link, navigate, usePath } from './route.tsx';
import { Workflows } from './workflows.tsx';

type Scheme = 'dark' | 'light';

const light = matchMedia('(prefers-color-scheme: light)');

/** The OS colour scheme, dark unless the OS asks for light (as index.html decides before paint). */
function useScheme(): Scheme {
  const scheme = useSyncExternalStore(
    (l) => {
      light.addEventListener('change', l);
      return () => light.removeEventListener('change', l);
    },
    (): Scheme => (light.matches ? 'light' : 'dark'),
  );
  useEffect(() => {
    const root = document.documentElement.classList;
    root.toggle('dark', scheme === 'dark');
    root.toggle('light', scheme === 'light');
  }, [scheme]);
  return scheme;
}

export function App() {
  const scheme = useScheme();
  return (
    <GuiProvider config={config} defaultTheme={scheme}>
      <Theme name={scheme}>
        <Screen scheme={scheme} />
      </Theme>
    </GuiProvider>
  );
}

function Screen({ scheme }: { scheme: Scheme }) {
  const path = usePath();
  if (path === CALLBACK) return <Callback />;
  return (
    <Gate>
      <YStack height="100%" bg="$background">
        <XStack height={48} px="$4" items="center" justify="space-between" borderBottomWidth={1} borderColor="$edge">
          <Link to="/" className="brand">
            Hanzo Factory · Flow
          </Link>
          <Button variant="ghost" size="sm" onClick={() => void signOut()}>
            Sign out
          </Button>
        </XStack>
        <YStack flex={1} minH={0}>
          <Route path={path} scheme={scheme} />
        </YStack>
      </YStack>
    </Gate>
  );
}

function Route({ path, scheme }: { path: string; scheme: Scheme }) {
  if (path === '/') return <Workflows />;
  const w = /^\/w\/([^/]+)$/.exec(path);
  if (w) return <Editor key={w[1]} id={decodeURIComponent(w[1])} scheme={scheme} />;
  return (
    <Center>
      <Text color="$dim">Nothing at {path}.</Text>
      <Link to="/">Back to workflows</Link>
    </Center>
  );
}

function Center({ children }: { children: ReactNode }) {
  return (
    <YStack flex={1} height="100%" items="center" justify="center" gap="$3" p="$6">
      {children}
    </YStack>
  );
}

/** Renders its children once a token is held; otherwise leaves for IAM's sign-in. */
function Gate({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    token()
      .then((t) => {
        if (!live) return;
        if (t) setReady(true);
        else return signIn();
      })
      .catch((e: unknown) => live && setError(describe(e)));
    return () => {
      live = false;
    };
  }, []);
  if (ready) return children;
  if (error) {
    return (
      <Center>
        <Text>Could not sign in: {error}</Text>
        <Button onClick={() => location.reload()}>Try again</Button>
      </Center>
    );
  }
  return (
    <Center>
      <Spinner size={20} />
      <Text color="$dim">Signing in</Text>
    </Center>
  );
}

/** Exchanges the code IAM returned with, then opens the workflows. */
function Callback() {
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    complete().then(
      () => navigate('/', true),
      (e: unknown) => setError(describe(e)),
    );
  }, []);
  if (error) {
    return (
      <Center>
        <Text>Sign-in did not complete: {error}</Text>
        <Button onClick={() => signIn().catch((e: unknown) => setError(describe(e)))}>Sign in again</Button>
      </Center>
    );
  }
  return (
    <Center>
      <Spinner size={20} />
      <Text color="$dim">Signing in</Text>
    </Center>
  );
}
