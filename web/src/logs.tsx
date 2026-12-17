// The log of hubd, streamed from the Hub, newest line first.
import { useEffect, useRef, useState } from "react";
import { LogFeed, type LogLine, connectionText, logsPath } from "./logs.ts";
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
  const [, setSeen] = useState(0);
  const feed = useRef<LogFeed | undefined>(undefined);
  feed.current ??= new LogFeed(() => {
    setLines(feed.current!.lines);
    setSeen((n) => n + 1);
  });
  // While it does not pause, the page reads the stream. A new reading goes on after the last line.
  useEffect(() => {
    if (paused) return;
    feed.current!.state("connecting");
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
            : <button type="button" className="plain" onClick={() => setPaused(true)}>Pause</button>}{" "}
          <span className="quiet" role="status" aria-live="polite">{paused ? "Paused: new lines wait at the Hub." : connectionText(feed.current!.connection)}</span>
        </p>
        {lines.length === 0 ? <p className="quiet">{feed.current!.connection === "open" ? "No line yet." : ""}</p> : <pre className="log" tabIndex={0} aria-label="Log lines">{lines.map((l) => `${clean(l.text)}\n`).join("")}</pre>}
      </main>
    </>
  );
}
