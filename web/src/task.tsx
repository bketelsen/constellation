import type { DeliveryTaskRun } from "@constellation/schema/api";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { follow } from "./sse.ts";
import { duration } from "./steps.ts";
import { type Item, Transcript } from "./transcript.ts";
import { clean } from "./words.ts";

const ended = (t: DeliveryTaskRun) => t.state === "done" || t.state === "failed" || t.state === "cancelled";

/** What the agent of a task wrote and did. It follows a task that runs. */
export function TaskTranscript({ task }: { task: DeliveryTaskRun }) {
  const [, draw] = useState(0);
  // The transcript outlives the connections, which end while nobody looks at the page.
  const kept = useRef({ transcript: new Transcript(), last: "", seen: new Set<string>() }).current;
  const whole = !task.lastEvent || kept.seen.has(task.lastEvent);
  const complete = ended(task) && whole;

  useEffect(() => {
    if (complete) return;
    let stop: AbortController | undefined;
    let drawing: ReturnType<typeof setTimeout> | undefined;
    // The first events come in a rush, so many of them become one drawing.
    const soon = () => (drawing ??= setTimeout(() => ((drawing = undefined), draw((n) => n + 1)), 100));
    const reader = {
      get last() { return kept.last; },
      set last(id: string) { kept.last = id; },
      event: (data: string, id: string) => {
        kept.transcript.apply(JSON.parse(data));
        kept.seen.add(id);
        soon();
      },
      reset: () => {
        kept.seen.clear();
        kept.transcript.clear();
        soon();
      },
    };
    const front = () => {
      stop?.abort();
      stop = undefined;
      if (document.hidden) return;
      stop = new AbortController();
      void follow(`/v1/events?stream=task/${task.id}`, reader, stop.signal, {
        fetch: (path, init) => fetch(path, init), setTimer: (f, ms) => setTimeout(f, ms), clearTimer: (t) => clearTimeout(t as number),
      });
    };
    document.addEventListener("visibilitychange", front);
    front();
    return () => {
      document.removeEventListener("visibilitychange", front);
      stop?.abort();
      clearTimeout(drawing);
    };
  }, [task.id, complete]);

  // It stays at the end until the owner scrolls up.
  const box = useRef<HTMLDivElement>(null);
  const atEnd = useRef(!ended(task));
  useLayoutEffect(() => {
    if (atEnd.current && box.current) box.current.scrollTop = box.current.scrollHeight;
  });
  const scrolled = () => {
    const b = box.current!;
    atEnd.current = b.scrollHeight - b.scrollTop - b.clientHeight < 40;
  };
  return (
    <>
      <div className="transcript" role="region" aria-label="Transcript" tabIndex={0} ref={box} onScroll={scrolled}>
        {kept.transcript.items.map((item) => <Line key={item.key} item={item} />)}
      </div>
      {!whole && <p className="quiet" role="status">The transcript is not complete yet.</p>}
    </>
  );
}

function Line({ item }: { item: Item }) {
  if (item.kind === "turn") return <p className="quiet">The agent starts</p>;
  if (item.kind === "text") return <p className="text">{clean(item.text)}</p>;
  const args = clean(item.args);
  return (
    <details className="tool">
      <summary>{item.status && item.status !== "ok" && <span className="bad">{item.status} </span>}<code>{clean(item.name)} {args.split("\n", 1)[0]!.slice(0, 120)}</code></summary>
      <pre>{args}</pre>
      {item.output && <pre>{clean(item.output)}</pre>}
      <p className="quiet">{item.status ? `${item.status}${item.ms ? `, ${duration(item.ms)}` : ""}` : "has not ended"}</p>
    </details>
  );
}
