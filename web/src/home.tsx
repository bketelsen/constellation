import type { DeliverySummary, Home } from "@constellation/schema/api";
import { useLayoutEffect, useRef, useState } from "react";
import type { Actions } from "./actions.ts";
import { Order } from "./offers.tsx";
import { Notifications } from "./push.tsx";
import { Proposals } from "./proposals.tsx";
import { Refining } from "./refine.tsx";
import { Taps } from "./taps.tsx";
import { Card, Link, type Now, Time } from "./card.tsx";
import { clean, groups, others, pullState, sentence, standstill } from "./words.ts";

export function HomePage({ value: home, now, actions }: { value: Home; now: Now; actions: Actions }) {
  const all = groups(home);
  return (
    <main>
      <p className="summary" role="status">{sentence(all, (home.proposals?.length ?? 0) + (home.taps?.length ?? 0))}</p>
      {home.drain.on && (
        <p className="notice">
          The Hub drains and starts no task until {home.drain.until && <Time at={home.drain.until} now={now} />}: {clean(home.drain.reason ?? "")}. Still running: {home.drain.running}.
        </p>
      )}
      {standstill(home).map((reason) => <p className="notice" key={reason}>{reason}</p>)}
      <Taps list={home.taps ?? []} now={now} actions={actions} />
      <Proposals list={home.proposals ?? []} now={now} />
      <Group title="Needs you" list={all.needsYou} now={now} />
      <Refining list={home.refinements ?? []} />
      {home.ideas && <p><a href="#ideas">{home.ideas === 1 ? "1 idea" : `${home.ideas} ideas`}</a> <span className="quiet">of the stewards</span></p>}
      <p><a href="#logs">Hub log</a></p>
      {(home.movesDeliveries || home.chief || home.chat) && (
        <p>
          {home.movesDeliveries && <><a href="#issues" className="button">Start an issue</a>{" "}</>}
          {home.chat && <><a href="#chat" className="button">Talk with the chief</a>{" "}</>}
          {home.chief && !home.chat && <><a href="#chief" className="button">Ask the chief</a>{" "}</>}
          {home.movesDeliveries && <><a href="#rules">Merge rules</a>{" "}<a href="#stewards">Stewards</a></>}
        </p>
      )}
      {home.chiefOrder && <Order order={home.chiefOrder} deliveries={home.deliveries} now={now} actions={actions} />}
      <Group title="Moving" list={all.moving} now={now} actions={home.movesDeliveries ? actions : undefined} />
      {home.movesDeliveries && <OtherPulls home={home} now={now} />}
      <Group title="Recent" list={all.recent} now={now} />
      {home.movesDeliveries && <Notifications />}
    </main>
  );
}

/** So many are there before the owner asks for all of them. */
const few = 10;

/** The Hub reads these in the background, so they have a time of their own. */
function OtherPulls({ home, now }: { home: Home; now: Now }) {
  const [whole, setWhole] = useState(false);
  const list = useRef<HTMLUListElement>(null);
  // The button is gone then, so the focus goes to the first one that it has shown.
  useLayoutEffect(() => {
    if (whole) list.current?.children[few]?.querySelector("a")?.focus();
  }, [whole]);
  const repos = home.otherPulls;
  if (!repos) return <h2>Other pull requests <span className="quiet">not read yet</span></h2>;
  const all = others(home);
  const oldest = repos.map((r) => r.at).filter((at) => at !== undefined).sort((a, b) => Date.parse(a) - Date.parse(b))[0];
  const notes = repos.filter((r) => r.error || r.more);
  return (
    <section>
      <h2>Other pull requests <span className="quiet">{all.length || "nothing"}{oldest && <>, as of <Time at={oldest} now={now} /></>}</span></h2>
      {all.length > 0 && (
        <ul className="steps pulls" ref={list}>
          {(whole ? all : all.slice(0, few)).map((p) => (
            <li key={`${p.repo}#${p.number}`}>
              <Link to={`https://github.com/${p.repo}/pull/${p.number}`}>{clean(p.title)}</Link>
              <span className="quiet about">{p.repo}#{p.number} by {clean(p.by)}, <Time at={p.createdAt} now={now} />: {pullState(p)}</span>
            </li>
          ))}
        </ul>
      )}
      {all.length > few && !whole && <p><button type="button" className="plain" onClick={() => setWhole(true)}>Show all {all.length}</button></p>}
      {notes.map((r) => (
        <p className={r.error ? "notice text" : "quiet"} key={r.repo ?? `project ${r.project}`}>
          {r.error ? `The pull requests of ${r.repo ?? `the project ${r.project}`} cannot be read now: ${clean(r.error)}` : <>Only the newest of <Link to={`https://github.com/${r.repo}/pulls`}>{r.repo}</Link> are here.</>}
        </p>
      ))}
    </section>
  );
}

/** With actions, the owner can change the order of the list. */
function Group({ title, list, now, actions }: { title: string; list: DeliverySummary[]; now: Now; actions?: Actions | undefined }) {
  if (list.length === 0) return <h2>{title} <span className="quiet">nothing</span></h2>;
  return (
    <section>
      <h2>{title} <span className="quiet">{list.length}</span></h2>
      {list.map((d, i) => <Card key={d.id} d={d} now={now}>{actions && <First id={d.id} is={i === 0} fresh={now !== undefined} actions={actions} />}</Card>)}
    </section>
  );
}

function First({ id, is, fresh, actions }: { id: string; is: boolean; fresh: boolean; actions: Actions }) {
  const key = `first ${id}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  return (
    <>
      {!is && <p><button type="button" className="plain" disabled={!fresh || waits} aria-describedby={`title-${id}`} onClick={() => void actions.ask(key, `/v1/deliveries/${id}/first`, {})}>Do this first</button></p>}
      {action && action.state !== "done" && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"} role="status">{clean(action.text)}</p>}
    </>
  );
}
