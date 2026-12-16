// The log of hubd, streamed from the Hub, newest line first.
import { useEffect, useRef, useState } from "preact/hooks";
import { LogFeed, type LogLine, logsPath } from "./logs.ts";
import { follow } from "./sse.ts";
import { clean } from "./words.ts";

const deps = {
  fetch: (path: string, init: RequestInit) => fetch(path, init),
  setTimer: (f: () => void, ms: number) => setTimeout(f, ms),
  clearTimer: (timer: unknown) => clearTimeout(timer as number | undefined),
};

export function LogsPage() {
  const [lines, setLines] = useState<LogLine[]>([]);
  const [paused, setPaused] = useState(false);
  const feed = useRef<LogFeed | undefined>(undefined);
  feed.current ??= new LogFeed(() => setLines(feed.current!.lines));
  // While it does not pause, the page reads the stream. A new reading goes on after the last line.
  useEffect(() => {
    if (paused) return;
    const stop = new AbortController();
    void follow(logsPath, feed.current!, stop.signal, deps);
    return () => stop.abort();
  }, [paused]);
  return (
    <>
      <header><nav><a href="#">← All deliveries</a></nav></header>
      <main>
        <h1 tabIndex={-1}>Hub log</h1>
        <p>
          {paused
            ? <button type="button" onClick={() => setPaused(false)}>Resume</button>
            : <button type="button" class="plain" onClick={() => setPaused(true)}>Pause</button>}{" "}
          <span class="quiet" role="status">{paused ? "Paused: new lines wait at the Hub." : "Streaming, newest line first."}</span>
        </p>
        {lines.length === 0 ? <p class="quiet">No line yet.</p> : <pre class="log" tabIndex={0} aria-label="Log lines">{lines.map((l) => `${clean(l.text)}\n`).join("")}</pre>}
      </main>
    </>
  );
}
