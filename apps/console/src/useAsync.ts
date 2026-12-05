import { useCallback, useEffect, useState } from "react";

interface AsyncState<T> {
  data?: T;
  error: string;
  loading: boolean;
}

// Minimal fetch-on-deps hook: no cache, no retries, an explicit reload counter.
// The console is a live operations surface, so stale-while-revalidate would be
// a liability; every panel shows its own loading and error state.
export function useAsync<T>(load: () => Promise<T>, deps: unknown[]) {
  const [state, setState] = useState<AsyncState<T>>({ error: "", loading: true });
  const [nonce, setNonce] = useState(0);

  const reload = useCallback(() => setNonce((n) => n + 1), []);

  useEffect(() => {
    let alive = true;
    setState((prev) => ({ ...prev, loading: true, error: "" }));
    load().then(
      (data) => {
        if (alive) setState({ data, error: "", loading: false });
      },
      (err: unknown) => {
        if (!alive) return;
        setState({
          data: undefined,
          error: err instanceof Error ? err.message : String(err),
          loading: false,
        });
      },
    );
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  return { ...state, reload };
}
