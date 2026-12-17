// What the chief has prepared or done (ADR-0030): the cards come from the records of the Hub and of GitHub, and
// a tap goes where the button of the other page goes.
import type { Chief, ChiefOffer, ChiefOrder, ChiefTurn, DeliverySummary, Issue } from "@constellation/schema/api";
import { useEffect, useState } from "preact/hooks";
import type { Actions } from "./actions.ts";
import { Card, Link, type Now, Time } from "./card.tsx";
import { env, issue } from "./hub.ts";
import { Approve } from "./issues.tsx";
import { type Shown, View } from "./view.ts";
import { clean } from "./words.ts";

/** The cards below an answer. Those of the newest one show the whole text of an issue at once. */
export function Offers({ turn, chief, now, actions, newest }: { turn: ChiefTurn; chief: Chief; now: Now; actions: Actions; newest: boolean }) {
  return (
    <>
      {turn.offers?.map((o, i) => {
        const d = chief.deliveries.find((d) => d.id === o.delivery);
        const within = `${turn.id}-offer-${i}-`;
        if (o.kind === "start" && !o.delivery) return <Start key={`${o.project}#${o.number}`} project={o.project!} number={o.number!} repo={o.repo} now={now} actions={actions} newest={newest} />;
        if (o.kind === "issue" && !o.delivery) {
          return o.number
            ? <Start key={o.id} project={o.project!} number={o.number} repo={o.repo} now={now} actions={actions} newest={newest} />
            : <NewIssue key={o.id} o={o} now={now} actions={actions} />;
        }
        if (!d) return <p key={i} class="quiet">The chief has prepared a change of a delivery that the Hub does not have any more.</p>;
        return (
          <Card key={d.id} d={d} now={now} within={within}>
            {o.kind === "start" || o.kind === "issue"
              ? <p class="quiet">This issue has a delivery now.</p>
              : o.open
                ? <Change o={o} d={d} about={`title-${within}${d.id}`} name={`offer ${turn.id} ${d.id}`} fresh={now !== undefined} actions={actions} />
                : <p class="quiet">What the chief has prepared for it does not fit any more.</p>}
          </Card>
        );
      })}
    </>
  );
}

function Change({ o, d, about, name, fresh, actions }: { o: ChiefOffer; d: DeliverySummary; about: string; name: string; fresh: boolean; actions: Actions }) {
  const action = actions.get(name);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const note = actions.written(name) ?? o.note ?? "";
  const ready = d.status.state === "ready";
  return (
    <section class="decide">
      {o.kind === "cancel"
        ? (
          <>
            <p>Cancel this delivery? Its work stops, and a pull request stays open.</p>
            <p><button type="button" class="bad" disabled={!fresh || waits} aria-describedby={about} onClick={() => void actions.ask(name, `/v1/deliveries/${d.id}/cancel`, {})}>Yes, cancel it</button></p>
          </>
        )
        : (
          <>
            <label for={name}>{o.note ? "What the agent gets from you. The chief wrote it, and you can change it" : "A note for the agent, if it needs one"}</label>
            <textarea id={name} rows={3} maxLength={10_000} value={note} disabled={waits} onInput={(e) => actions.write(name, e.currentTarget.value)} />
            <p class="quiet">This starts a full set of coding rounds.</p>
            <p><button type="button" disabled={!fresh || waits || (ready && note.trim() === "")} aria-describedby={about} onClick={() => void actions.ask(name, `/v1/deliveries/${d.id}/retry`, { note, updatedAt: d.updatedAt })}>{ready ? "Send it back" : "Let it go on"}</button></p>
          </>
        )}
      <Said action={action} />
    </section>
  );
}

/** So many rows show the whole text also on a phone, because the owner has to read all of what they approve. */
const rows = (text: string) => text.split("\n").reduce((n, line) => n + 1 + Math.floor(line.length / 36), 1);

/**
 * An issue that is not at GitHub yet. The owner reads it here, and nowhere else before it is public. So what they paste must not
 * hide anything either: the field shows it as the Hub then gets it.
 */
function NewIssue({ o, now, actions }: { o: ChiefOffer; now: Now; actions: Actions }) {
  const name = `offer ${o.id}`;
  const action = actions.get(name);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const title = actions.written(`${name} title`) ?? o.title ?? "";
  const text = actions.written(name) ?? o.text ?? "";
  const send = () => void actions.ask(name, `/v1/issues/${o.project}`, { offer: o.id, repo: o.repo, title, text });
  return (
    <article class="new">
      <p class="top"><Link to={`https://github.com/${o.repo}/issues`}>{o.repo}</Link></p>
      <h3 id={name}>A new issue</h3>
      <label for={`${name} title`}>Title</label>
      <input id={`${name} title`} type="text" maxLength={256} value={title} disabled={waits} onInput={(e) => actions.write(`${name} title`, clean(e.currentTarget.value))} />
      <label for={`${name} text`}>Text. The chief wrote it, and you can change it</label>
      <textarea id={`${name} text`} rows={rows(text)} maxLength={60_000} value={text} disabled={waits} onInput={(e) => actions.write(name, clean(e.currentTarget.value))} />
      <p class="quiet">It opens at GitHub, for everybody who can see this repository. Agents get exactly this title and text, and work on it until a pull request is ready for you.</p>
      {o.unsure && <p class="bad">Nobody knows whether GitHub has opened this issue already. <Link to={`https://github.com/${o.repo}/issues`}>Look at its issues</Link> before you open it again.</p>}
      {o.open
        ? <p><button type="button" disabled={now === undefined || waits || title.trim() === ""} aria-describedby={name} onClick={send}>{o.unsure ? "Open it again and start it" : "Open it and start it"}</button></p>
        : <p class="quiet">The Hub has asked GitHub to open it, and waits for the answer.</p>}
      <Said action={action} />
    </article>
  );
}

/** An issue that has no delivery yet. The Hub reads it at GitHub each time, so an older one waits until the owner asks for it. */
function Start({ project, number, repo, now, actions, newest }: { project: string; number: number; repo?: string; now: Now; actions: Actions; newest: boolean }) {
  const [open, setOpen] = useState(newest);
  if (open) return <Read project={project} number={number} repo={repo} now={now} actions={actions} />;
  return (
    <article>
      <p>The chief has prepared the start of <a href={`#issue/${project}/${number}`}>{project}#{number}</a>.</p>
      <p><button type="button" class="plain" onClick={() => setOpen(true)}>Show the issue</button></p>
    </article>
  );
}

/** With a repository, the issue is one of that. The project can have another one since, with an issue of the same number. */
function Read({ project, number, repo, now, actions }: { project: string; number: number; repo?: string; now: Now; actions: Actions }) {
  const [shown, setShown] = useState<Shown<Issue>>({ fresh: false });
  useEffect(() => {
    let has = false;
    let gone = false;
    const view = new View<Issue>(async (signal) => {
      const answer = await issue(project, number, signal);
      // What is there stays while GitHub does not answer.
      if (answer.status === "refused" && answer.code === 502 && has) throw new Error(answer.text);
      has = answer.status === "ok";
      return answer;
    }, env, (next) => !gone && setShown(next));
    const front = () => (document.hidden ? view.close() : view.open());
    document.addEventListener("visibilitychange", front);
    front();
    return () => {
      gone = true;
      document.removeEventListener("visibilitychange", front);
      view.close();
    };
  }, [project, number]);
  const { value, refused } = shown;
  if (value && repo && value.repo.toLowerCase() !== repo.toLowerCase()) {
    return (
      <article>
        <p><Link to={`https://github.com/${repo}/issues/${number}`}>{repo}#{number}</Link></p>
        <p class="quiet">The project has another repository now, so this issue cannot start here.</p>
      </article>
    );
  }
  if (value) return <Approve value={value} now={shown.fresh ? now : undefined} actions={actions} small />;
  return (
    <article>
      <p>{repo ? <Link to={`https://github.com/${repo}/issues/${number}`}>{repo}#{number}</Link> : <a href={`#issue/${project}/${number}`}>{project}#{number}</a>}</p>
      <p class={refused ? "bad text" : "quiet"} role="status">
        {!refused ? "Reading the issue at GitHub." : refused.code === 404 ? "The project has no such open issue now. It is closed, or the project has another repository since." : clean(refused.text)}
      </p>
    </article>
  );
}

/** An order that the chief made, with the way back. */
export function Order({ order, deliveries, now, actions }: { order: ChiefOrder; deliveries: DeliverySummary[]; now: Now; actions: Actions }) {
  const key = `order ${order.turn}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  return (
    <div class="notice order">
      <p>The chief changed the order of the work, <Time at={order.at} now={now} />. It put {order.deliveries.length === 1 ? "this" : "these"} first:</p>
      <ol>
        {order.deliveries.map((id) => {
          const d = deliveries.find((d) => d.id === id);
          return <li key={id}>{d ? <a href={`#delivery/${id}`}>{d.repo}#{d.issue} {clean(d.title)}</a> : "a delivery that has ended"}</li>;
        })}
      </ol>
      {order.undo && <p><button type="button" class="plain" disabled={now === undefined || waits} onClick={() => void actions.ask(key, `/v1/chief/turns/${order.turn}/old-order`, {})}>Put the old order back</button></p>}
      {order.undoneAt && <p>The old order is back, <Time at={order.undoneAt} now={now} />.</p>}
      {!order.undo && !order.undoneAt && <p class="quiet">The old order cannot come back: it was changed again since, these have ended, or a day has passed.</p>}
      <Said action={action} />
    </div>
  );
}

/** Where a request is. One that is done shows in the records. */
export function Said({ action }: { action: ReturnType<Actions["get"]> }) {
  return (
    <div role="status">
      {action && action.state !== "done" && <p class={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}
    </div>
  );
}
