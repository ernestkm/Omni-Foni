import { useCallback, useEffect, useState } from "react";

export interface Page<T> {
  items: T[];
  next: string;
}

// Cursor pagination with an accumulated row set. The first page resets
// whenever the filter deps change; "more" appends. Errors keep the rows that
// already loaded visible, which matters for an operations console.
export function usePaged<T>(
  fetchPage: (cursor: string) => Promise<Page<T>>,
  deps: unknown[],
) {
  const [rows, setRows] = useState<T[]>([]);
  const [next, setNext] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [nonce, setNonce] = useState(0);

  const reload = useCallback(() => setNonce((n) => n + 1), []);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    setError("");
    fetchPage("").then(
      (page) => {
        if (!alive) return;
        setRows(page.items);
        setNext(page.next);
        setLoading(false);
      },
      (err: unknown) => {
        if (!alive) return;
        setRows([]);
        setNext("");
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      },
    );
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  const more = useCallback(async () => {
    if (!next || loading) return;
    setLoading(true);
    setError("");
    try {
      const page = await fetchPage(next);
      setRows((prev) => [...prev, ...page.items]);
      setNext(page.next);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [next, loading, fetchPage]);

  return { rows, next, loading, error, reload, more };
}
