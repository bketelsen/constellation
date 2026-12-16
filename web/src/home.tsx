import type { ComponentChildren } from "preact";
import type { DeliverySummary, Home } from "@constellation/schema/api";
import type { Shown } from "./view.ts";
import { clean, distance, groups, sentence, standstill, states } from "./words.ts";

/** What a time on the page is compared with: the Hub's time, or nothing when the answer is old. */
type Now = string | undefined;

const clock = (at: string | number): string => new Date(at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

// A distance is only right while the answer is fresh. After that the page shows the time itself.
function Time({ at, now }: { at: string; now: Now }) {
  return <time dateTime={at} title={clock(at)}>{now ? distance(at, now) : clock(at)}</time>;
}

export function HomePage({ shown, notice }: { shown: Shown<Home>; notice: string | undefined }) {
  return (
    <>
      <header><h1>Constellation</h1></header>
      {notice && <p class="notice" role="status">{notice}</p>}
      {shown.refused ? <Refused {...shown.refused} /> : <Connection shown={shown} />}
      {shown.value && <Main home={shown.value} now={shown.fresh ? shown.value.at : undefined} />}
    </>
  );
}

function Connection({ shown }: { shown: Shown<Home> }) {
  if (shown.fresh) return null;
  const text = shown.asked === undefined ? "Asking the Hub." : `Not connected to the Hub. This is from ${clock(shown.asked)}.`;
  return <p class="notice bar" role="status">{text}</p>;
}

function Refused({ code, text }: { code: number; text: string }) {
  return (
    <main>
      <h2>{code === 401 ? "This browser is not paired" : "The Hub does not let this browser in"}</h2>
      {code === 401
        ? <p>On the Hub's machine, run <code>hubd browser NAME</code> with a name for this browser, and open the link that it prints here.</p>
        : <p>{text}</p>}
    </main>
  );
}

function Main({ home, now }: { home: Home; now: Now }) {
  const all = groups(home);
  return (
    <main>
      <p class="summary" role="status">{sentence(all)}</p>
      {home.drain.on && (
        <p class="notice">
          The Hub drains and starts no task until {home.drain.until && <Time at={home.drain.until} now={now} />}: {clean(home.drain.reason ?? "")}. Still running: {home.drain.running}.
        </p>
      )}
      {standstill(home).map((reason) => <p class="notice" key={reason}>{reason}</p>)}
      <Group title="Needs you" list={all.needsYou} now={now} />
      <Group title="Moving" list={all.moving} now={now} />
      <Group title="Recent" list={all.recent} now={now} />
    </main>
  );
}

function Group({ title, list, now }: { title: string; list: DeliverySummary[]; now: Now }) {
  if (list.length === 0) return <h2>{title} <span class="quiet">nothing</span></h2>;
  return (
    <section>
      <h2>{title} <span class="quiet">{list.length}</span></h2>
      {list.map((d) => <Card key={d.id} d={d} now={now} />)}
    </section>
  );
}

function Card({ d, now }: { d: DeliverySummary; now: Now }) {
  const { state, reason, pull, level, round, until } = d.status;
  const github = `https://github.com/${d.repo}`;
  const name = `${d.project}#${d.issue}`;
  return (
    <article class={state}>
      <p class="top">
        <span class="state">{states[state]}</span>
        <Link to={`${github}/issues/${d.issue}`}>{d.repo}#{d.issue}</Link>
        {pull !== undefined && state !== "ready" && <Link to={`${github}/pull/${pull}`}>Pull request {pull}</Link>}
        {level && <span class="quiet">{level}</span>}
      </p>
      <h3>{clean(d.title)}</h3>
      {state === "ready" && pull !== undefined
        ? <p><Link to={`${github}/pull/${pull}`} button>Open pull request {pull}</Link></p>
        : reason && <p class="reason">{state === "needs_owner" ? "" : "Next: "}{clean(reason)}</p>}
      {d.notes !== undefined && <p class="quiet">{d.notes === 1 ? "1 note" : `${d.notes} notes`}, see <code>hub delivery show {name}</code></p>}
      {d.task && (
        <p class="quiet">Task {d.task.state}{d.task.model && ` with ${clean(d.task.model)}`}{d.task.reason && `: ${clean(d.task.reason)}`}</p>
      )}
      {state === "needs_owner" && <p class="quiet">To go on: <code>hub delivery retry -note "…" {name}</code></p>}
      <p class="quiet">
        {round > 0 && `Coding round ${round}. `}Changed <Time at={d.updatedAt} now={now} />.
        {until && <> Needs you if nothing comes: <Time at={until} now={now} />.</>}
      </p>
    </article>
  );
}

function Link({ to, button, children }: { to: string; button?: boolean; children: ComponentChildren }) {
  return <a href={to} class={button ? "button" : undefined} target="_blank" rel="noreferrer">{children}</a>;
}
