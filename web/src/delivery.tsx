import type { Delivery } from "@constellation/schema/api";
import type { Finding } from "@constellation/schema/runner";
import type { ReactNode } from "react";
import { useState } from "react";
import type { Actions } from "./actions.ts";
import { Card, type Now, Time } from "./card.tsx";
import { Decide } from "./decide.tsx";
import { Merges } from "./rules.tsx";
import { codings, costs, duration, rounds, type Step, tokens } from "./steps.ts";
import { TaskTranscript } from "./task.tsx";
import { clean } from "./words.ts";

/** One delivery: what is the decision, what was done, what did it cost. */
export function DeliveryPage({ value: d, now, actions }: { value: Delivery; now: Now; actions: Actions }) {
  const cost = costs(d);
  const begun = codings(d);
  return (
    <main>
      <Card d={d.summary} now={now} whole />
      <Decide value={d} fresh={now !== undefined} actions={actions} />
      <Findings title="Open findings" list={d.findings} />
      <Findings title="Notes of the reviews that passed" list={d.notes} />
      <Merges list={d.merges ?? []} status={d.summary.status} now={now} />
      {rounds(d).map(({ round, again, steps }) => (
        <section key={steps[0]!.key}>
          <h2>{round > 0 ? `Round ${round}${again ? ", after a retry" : ""}` : again ? "After a retry" : "Before the first round"}</h2>
          <ol className="steps">{steps.map((s) => <StepLine key={s.key} step={s} at={d.at} now={now} />)}</ol>
        </section>
      ))}
      <section>
        <h2>What was asked</h2>
        <Folded title={`The issue, as ${clean(d.approvedBy)} approved it`} text={d.body} />
        <Folded title="The plan" text={d.plan} />
        <Folded title="The coder's text" text={d.pullBody} />
      </section>
      <section>
        <h2>What it took</h2>
        {cost.length === 0 && <p className="quiet">No task has run.</p>}
        {cost.map((c) => (
          <p key={c.model}>{clean(c.model)}: {c.tasks === 1 ? "1 task" : `${c.tasks} tasks`}, {duration(c.ms)}, {tokens(c.tokens, c.complete)}</p>
        ))}
        <p className="quiet">Started <Time at={d.summary.createdAt} now={now} />, {begun === 1 ? "1 coding round" : `${begun} coding rounds`}. Most tokens of an agent are read again from a cache.</p>
      </section>
    </main>
  );
}

export function StepLine({ step: s, at, now }: { step: Step; at: string; now: Now }) {
  const t = s.task;
  const took = t?.startedAt && duration(Date.parse(t.endedAt ?? at) - Date.parse(t.startedAt));
  const about = [t && (clean(t.model) || "unknown model"), took, t?.startedAt && tokens(t.tokens.total, t.tokensComplete)].filter(Boolean).join(", ");
  const findings = s.result?.findings ?? [];
  const line = (
    <>
      <b>{s.name}</b> <span className={s.good === false ? "bad" : s.good ? "good" : ""}>{s.outcome}</span>
      <span className="quiet about">{about || <Time at={s.at} now={now} />}</span>
    </>
  );
  if (!t?.lastEvent && findings.length === 0 && !t?.reason) return <li>{line}</li>;
  return (
    <li>
      <Fold title={line}>
        {() => (
          <>
            {t?.reason && <p className="text">{clean(t.reason)}</p>}
            <Findings list={findings} />
            {t?.transcriptRemoved
              ? <p className="quiet">The Hub has removed the transcript, because this work ended long ago.</p>
              : t?.lastEvent && <TaskTranscript task={t} />}
          </>
        )}
      </Fold>
    </li>
  );
}

/** Makes what is in it only while it is open. */
function Fold({ title, children }: { title: ReactNode; children: () => ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <details open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>{title}</summary>
      {open && children()}
    </details>
  );
}

function Folded({ title, text }: { title: string; text: string | undefined }) {
  if (!text) return null;
  return <Fold title={title}>{() => <p className="text">{clean(text)}</p>}</Fold>;
}

function Findings({ title, list }: { title?: string; list: Finding[] }) {
  if (list.length === 0) return null;
  return (
    <section>
      {title && <h2>{title} <span className="quiet">{list.length}</span></h2>}
      {list.map((f, i) => (
        <article key={i}>
          <h3>{clean(f.title)}</h3>
          {f.path && <p className="quiet"><code>{clean(f.path)}{f.line ? `:${f.line}` : ""}</code></p>}
          {f.detail && <p className="text">{clean(f.detail)}</p>}
        </article>
      ))}
    </section>
  );
}
