// What the looks of the stewards have brought (ADR-0037). An idea starts only with a tap below its whole text.
import type { Idea, IdeaList, IdeaPage as Value } from "@constellation/schema/api";
import { useLayoutEffect, useRef, useState } from "react";
import type { Action, Actions } from "./actions.ts";
import { Link, type Now, Time } from "./card.tsx";
import { Read, Said } from "./offers.tsx";
import { clean, ideaStates, rows } from "./words.ts";

const waits = (a: Action | undefined) => a?.state === "sending" || a?.state === "late" || a?.state === "done";
const worth = (i: Idea) => `${i.benefit} benefit, size ${i.size}`;

export function IdeasPage({ value: list, now }: { value: IdeaList; now: Now }) {
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>What could be done next?</h1>
      <p className="quiet">The <a href="#stewards">stewards</a> look at their repositories and bring these ideas. Nothing is done until you pick one.</p>
      {list.open.length === 0 ? <p>No idea is open.</p> : <Lines list={list.open} now={now} />}
      {list.parked.length > 0 && <section><h2>Later <span className="quiet">{list.parked.length}</span></h2><Lines list={list.parked} now={now} /></section>}
      {list.decided.length > 0 && <section><h2>Decided lately</h2><Lines list={list.decided} now={now} /></section>}
    </main>
  );
}

function Lines({ list, now }: { list: Idea[]; now: Now }) {
  return (
    <ul className="steps">
      {list.map((i) => (
        <li key={i.id}>
          <a href={`#idea/${i.id}`}>{clean(i.title)}</a>
          {(i.state === "open" || i.state === "parked") && <span className="about">{clean(i.why)}</span>}
          <span className="quiet about">{i.project}: {worth(i)}{i.weakness && ", names a weakness"}, <Time at={i.at} now={now} />{i.state !== "open" && i.state !== "parked" && `. ${ideaStates[i.state]}${i.reason ? `: ${clean(i.reason)}` : ""}`}</span>
        </li>
      ))}
    </ul>
  );
}

export function IdeaPage({ value, now, actions }: { value: Value; now: Now; actions: Actions }) {
  const { idea, evidence } = value;
  const writes = idea.state === "open" && value.text !== undefined && idea.issue === undefined && !value.stops;
  return (
    <main>
      <article>
        <p className="top">
          <span className="state">{ideaStates[idea.state]}</span>
          <Link to={`https://github.com/${idea.repo}${idea.issue ? `/issues/${idea.issue}` : ""}`}>{idea.repo}{idea.issue && `#${idea.issue}`}</Link>
          <a href={`#steward/${idea.steward}`}>{idea.steward}</a>
        </p>
        <h1 tabIndex={-1}>{clean(idea.title)}</h1>
        <p className="text">{clean(idea.why)}</p>
        <p className="quiet">{worth(idea)}. A look brought it <Time at={idea.at} now={now} />.</p>
        {idea.reason && <p className="text">{ideaStates[idea.state]}: {clean(idea.reason)}</p>}
        {idea.delivery && <p><a href={`#delivery/${idea.delivery}`} className="button">Open its delivery</a></p>}
      </article>
      {evidence.length > 0 && (
        <section>
          <h2>What shows it</h2>
          <ul className="steps">
            {evidence.map((e, n) => (
              <li key={n}>
                {e.url ? <Link to={e.url}>{clean(e.place ?? "")}</Link> : e.place && <code>{clean(e.place)}</code>}
                <span className="about">{clean(e.note)}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
      {value.stops && <p className="notice">It cannot start now: {clean(value.stops)}.</p>}
      {writes && <Pick value={value} text={value.text!} now={now} actions={actions} />}
      {!writes && value.text !== undefined && <section><h2>The issue that it would be</h2><p className="text">{clean(value.text) || "(no text)"}</p></section>}
      {idea.state === "open" && idea.issue !== undefined && <Read project={idea.project} number={idea.issue} repo={idea.repo} now={now} actions={actions} />}
      <Decide value={value} now={now} actions={actions} />
    </main>
  );
}

/** The issue that the idea becomes, which the owner can change first. A text that comes meanwhile does not take the place of what they read. */
function Pick({ value, text, now, actions }: { value: Value; text: string; now: Now; actions: Actions }) {
  const { idea } = value;
  const key = `idea ${idea.id}`;
  const action = actions.get(key);
  const [read, setRead] = useState({ title: idea.title, text });
  const off = waits(action) || waits(actions.get(`${key} state`));
  const title = actions.written(`${key} title`) ?? clean(read.title);
  const body = actions.written(key) ?? clean(read.text);
  const changed = read.title !== idea.title || read.text !== text;
  const first = useRef<HTMLInputElement>(null);
  const taken = useRef(false);
  useLayoutEffect(() => {
    if (taken.current) first.current?.focus(); // the button is gone
    taken.current = false;
  }, [read]);
  const showNew = () => {
    taken.current = true;
    actions.forget(key);
    setRead({ title: idea.title, text });
  };
  return (
    <section>
      <h2 id="new">The issue that it becomes</h2>
      {changed && <p className="notice" role="status">The idea has another text since you opened it. <button type="button" className="plain" disabled={off} onClick={showNew}>Show the new text</button></p>}
      <label htmlFor="title">Title</label>
      <input id="title" ref={first} type="text" maxLength={256} value={title} disabled={off} onChange={(e) => actions.write(`${key} title`, clean(e.currentTarget.value))} />
      <label htmlFor="text">Text. An agent wrote it, and you can change it</label>
      <textarea id="text" rows={rows(body)} maxLength={60_000} value={body} disabled={off} onChange={(e) => actions.write(key, clean(e.currentTarget.value))} />
      <p className="quiet">It opens at GitHub, for everybody who can see this repository. Agents get exactly this title and text, and work on it until a pull request is ready for you.</p>
      {value.unsure && <p className="bad">Nobody knows whether GitHub has opened this issue already. <Link to={`https://github.com/${idea.repo}/issues`}>Look at its issues</Link> before you open it again.</p>}
      <p><button type="button" disabled={now === undefined || off || changed || title.trim() === ""} aria-describedby="new" onClick={() => void actions.ask(key, `/v1/ideas/${idea.id}/pick`, { title, text: body })}>{value.unsure ? "Open it again and start it" : "Do this"}</button></p>
      <Said action={action} />
    </section>
  );
}

/** Later, no, or back on the list. */
function Decide({ value, now, actions }: { value: Value; now: Now; actions: Actions }) {
  const { id, state } = value.idea;
  const key = `idea ${id} state`;
  const action = actions.get(key);
  const [asks, setAsks] = useState(false);
  const off = now === undefined || waits(action) || waits(actions.get(`idea ${id}`));
  const to = (next: "open" | "parked" | "declined", reason?: string) => async () => {
    if (await actions.ask(key, `/v1/ideas/${id}`, { state: next, ...(reason ? { reason } : {}) })) {
      actions.forget(key);
      setAsks(false);
    }
  };
  const field = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => {
    if (asks) field.current?.focus();
  }, [asks]);
  const reason = actions.note(key);
  if (state === "picked") return <Said action={action} />;
  return (
    <section className="decide">
      {asks && (state === "open" || state === "parked")
        ? (
          <>
            <label htmlFor="reason">Why not? The next looks read it, so they do not bring it again</label>
            <input id="reason" ref={field} type="text" maxLength={300} value={reason} disabled={off} onChange={(e) => actions.write(key, e.currentTarget.value)} />
            <p>
              <button type="button" disabled={off} onClick={to("declined", reason.trim())}>Say no</button>{" "}
              <button type="button" className="plain" disabled={off} onClick={() => setAsks(false)}>Back</button>
            </p>
          </>
        )
        : (
          <p>
            {state !== "open" && <><button type="button" className="plain" disabled={off} onClick={to("open")}>Put it back on the list</button>{" "}</>}
            {state === "open" && <><button type="button" className="plain" disabled={off} onClick={to("parked")}>Later</button>{" "}</>}
            {(state === "open" || state === "parked") && <button type="button" className="plain" disabled={off} onClick={() => setAsks(true)}>No</button>}
          </p>
        )}
      <Said action={action} />
    </section>
  );
}
