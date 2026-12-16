// What the pages share: a delivery's state in one place, times and links.
import type { ComponentChildren } from "preact";
import type { DeliverySummary } from "@constellation/schema/api";
import { clean, distance, states } from "./words.ts";

/** What a time on the page is compared with: the Hub's time, or nothing when the answer is old. */
export type Now = string | undefined;

export const clock = (at: string | number): string => new Date(at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

// A distance is only right while the answer is fresh. After that the page shows the time itself.
export function Time({ at, now }: { at: string; now: Now }) {
  return <time dateTime={at} title={clock(at)}>{now ? distance(at, now) : clock(at)}</time>;
}

export function Link({ to, button, children }: { to: string; button?: boolean; children: ComponentChildren }) {
  return <a href={to} class={button ? "button" : undefined} target="_blank" rel="noreferrer">{children}</a>;
}

/** Where a delivery is. On the home page its title leads to its own page. */
export function Card({ d, now, whole, children }: { d: DeliverySummary; now: Now; whole?: boolean; children?: ComponentChildren }) {
  const { state, reason, pull, level, round, until } = d.status;
  const github = `https://github.com/${d.repo}`;
  const title = clean(d.title);
  const notes = d.notes === 1 ? "1 note" : `${d.notes} notes`;
  return (
    <article class={state}>
      <p class="top">
        <span class="state">{states[state]}</span>
        <Link to={`${github}/issues/${d.issue}`}>{d.repo}#{d.issue}</Link>
        {pull !== undefined && state !== "ready" && <Link to={`${github}/pull/${pull}`}>Pull request {pull}</Link>}
        {level && <span class="quiet">{level}</span>}
      </p>
      {whole ? <h2>{title}</h2> : <h3><a href={`#delivery/${d.id}`}>{title}</a></h3>}
      {state === "ready" && pull !== undefined
        ? (
          <>
            <p><Link to={`${github}/pull/${pull}`} button>Open pull request {pull}</Link></p>
            {/* More than the button says: why a merge rule has left it to the owner. */}
            {reason && reason !== `a decision on pull request ${pull}` && <p class="text">Next: {clean(reason)}</p>}
          </>
        )
        : reason && <p class="text">{state === "needs_owner" ? "" : "Next: "}{clean(reason)}</p>}
      {d.notes !== undefined && !whole && <p class="quiet">{notes} to read before you merge</p>}
      {d.task && (
        <p class="quiet">Task {d.task.state}{d.task.model && ` with ${clean(d.task.model)}`}{d.task.reason && `: ${clean(d.task.reason)}`}</p>
      )}
      {state === "needs_owner" && !whole && <p><a href={`#delivery/${d.id}`} class="button">Decide</a></p>}
      <p class="quiet">
        {round > 0 && `Coding round ${round}. `}Changed <Time at={d.updatedAt} now={now} />.
        {until && <> Needs you if nothing comes: <Time at={until} now={now} />.</>}
      </p>
      {children}
    </article>
  );
}
