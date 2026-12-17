// What the pages share: a delivery's state in one place, times and links.
import type { ReactNode } from "react";
import type { DeliverySummary } from "@constellation/schema/api";
import { clean, distance, states } from "./words.ts";

/** What a time on the page is compared with: the Hub's time, or nothing when the answer is old. */
export type Now = string | undefined;

// Short, so that a line keeps its height when a distance becomes a time.
export function clock(at: string | number): string {
  const time = new Date(at);
  const year = time.getFullYear() === new Date().getFullYear() ? undefined : "numeric";
  return time.toLocaleString(undefined, { year, month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
}

// A distance is only right while the answer is fresh. After that the page shows the time itself.
export function Time({ at, now }: { at: string; now: Now }) {
  return <time dateTime={at} title={clock(at)}>{now ? distance(at, now) : clock(at)}</time>;
}

export function Link({ to, button, children }: { to: string; button?: boolean; children: ReactNode }) {
  return <a href={to} className={button ? "button" : undefined} target="_blank" rel="noreferrer">{children}</a>;
}

/** Where a delivery is. Its title leads to its own page, but on that. A page that can have it more than once says where this one is. */
export function Card({ d, now, whole, within = "", children }: { d: DeliverySummary; now: Now; whole?: boolean; within?: string; children?: ReactNode }) {
  const name = `title-${within}${d.id}`;
  const { state, reason, pull, level, round, until } = d.status;
  const github = `https://github.com/${d.repo}`;
  const title = clean(d.title);
  const notes = d.notes === 1 ? "1 note" : `${d.notes} notes`;
  return (
    <article className={state}>
      <p className="top">
        <span className="state">{states[state]}</span>
        <Link to={`${github}/issues/${d.issue}`}>{d.repo}#{d.issue}</Link>
        {pull !== undefined && state !== "ready" && <Link to={`${github}/pull/${pull}`}>Pull request {pull}</Link>}
        {level && <span className="quiet">{level}</span>}
      </p>
      {whole ? <h1 tabIndex={-1}>{title}</h1> : <h3 id={name}><a href={`#delivery/${d.id}`}>{title}</a></h3>}
      {state === "ready" && pull !== undefined
        ? (
          <>
            <p><Link to={`${github}/pull/${pull}`} button>Open pull request {pull}</Link></p>
            {/* More than the button says: why a merge rule has left it to the owner. */}
            {reason && reason !== `a decision on pull request ${pull}` && <p className="text">Next: {clean(reason)}</p>}
          </>
        )
        : reason && <p className="text">{state === "needs_owner" ? "" : "Next: "}{clean(reason)}</p>}
      {d.notes !== undefined && !whole && <p className="quiet">{notes} to read before you merge</p>}
      {d.task && (
        <p className="quiet">Task {d.task.state}{d.task.model && ` with ${clean(d.task.model)}`}{d.task.reason && `: ${clean(d.task.reason)}`}</p>
      )}
      {state === "needs_owner" && !whole && <p><a href={`#delivery/${d.id}`} className="button" aria-describedby={name}>Decide</a></p>}
      <p className="quiet">
        {round > 0 && `Coding round ${round}. `}Changed <Time at={d.updatedAt} now={now} />.
        {until && <> Needs you if nothing comes: <Time at={until} now={now} />.</>}
      </p>
      {children}
    </article>
  );
}
