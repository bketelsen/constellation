import type { Refinement, RefinementLine } from "@constellation/schema/api";
import { useState } from "react";
import type { Action, Actions } from "./actions.ts";
import { Card, Link, type Now, Time } from "./card.tsx";
import { issuePath } from "./hub.ts";
import { clean, refinementStates, rows } from "./words.ts";

/** What the owner and an agent say about one issue, and the new text of it (ADR-0034). */
export function RefinePage({ value: r, now, actions }: { value: Refinement; now: Now; actions: Actions }) {
  const draft = r.rounds.findLast((n) => n.title !== undefined);
  const open = r.state !== "updated" && r.state !== "ended";
  return (
    <main>
      <article>
        <p className="top">
          <Link to={`https://github.com/${r.repo}/issues/${r.number}`}>{r.repo}#{r.number}</Link>
          <span className="quiet">{clean(r.by)}</span>
        </p>
        <h1 tabIndex={-1}>{clean(r.title)}</h1>
        <details open={!draft}>
          <summary>The issue when this began</summary>
          {r.body === "" ? <p className="quiet">It has no text.</p> : <p className="text">{clean(r.body)}</p>}
        </details>
      </article>
      <p className="summary" role="status">{refinementStates[r.state]}</p>
      {r.state === "working" && <p className="quiet">{r.waits ? `It waits: ${clean(r.waits)}.` : "It reads the code, which takes some minutes."} You can leave this page: the home page links here.</p>}
      {r.state === "updated" && !r.delivery && <p><a href={`#issue/${r.project}/${r.number}`} className="button">Show the issue</a></p>}
      {r.state === "ended" && <p>{r.unsure ? "GitHub's answer to an update got lost, so look whether the issue has the new text." : "The issue was left as it was."} <a href={`#issue/${r.project}/${r.number}`}>Show the issue</a></p>}
      {r.delivery && <Card d={r.delivery} now={now} />}
      {r.rounds.map((n, i) => (
        <section key={i} className="round">
          {n.note !== undefined && <article className="mine"><p className="quiet">You, <Time at={n.at} now={now} /></p><p className="text">{clean(n.note)}</p></article>}
          {n.questions !== undefined && <article><p className="quiet">The agent asks</p><p className="text">{clean(n.questions)}</p></article>}
          {n.failed !== undefined && <p className="notice text">This brought nothing: {clean(n.failed)}</p>}
          {n.title !== undefined && n !== draft && <Earlier name={`refine ${r.id} ${i}`} title={n.title} text={n.text ?? ""} actions={actions} />}
          {n === draft && (!open || r.state === "working") && <article><p className="quiet">The draft of the agent</p><h2>{clean(n.title!)}</h2><p className="text">{clean(n.text ?? "")}</p></article>}
        </section>
      ))}
      {open && r.state !== "working" && draft && <Draft key={r.rounds.indexOf(draft)} r={r} round={r.rounds.indexOf(draft)} now={now} actions={actions} />}
      {open && r.state !== "working" && <Answer r={r} draft={draft !== undefined} changed={draft !== undefined && changes(r, draft, actions)} now={now} actions={actions} />}
      {open && <End r={r} now={now} actions={actions} />}
    </main>
  );
}

/** A draft that another one has replaced. What the owner had changed in it is still there to copy. */
function Earlier({ name, title, text, actions }: { name: string; title: string; text: string; actions: Actions }) {
  const changed = actions.written(name) !== undefined || actions.written(`${name} title`) !== undefined;
  return (
    <details>
      <summary>An earlier draft{changed && ", as you changed it"}: {clean(actions.written(`${name} title`) ?? title)}</summary>
      <p className="text">{clean(actions.written(name) ?? text)}</p>
    </details>
  );
}

const pending = (a: Action | undefined): boolean => a?.state === "sending" || a?.state === "late" || a?.state === "done";

/** The new title and text, which the owner can change, with all that the issue then has. */
function Draft({ r, round, now, actions }: { r: Refinement; round: number; now: Now; actions: Actions }) {
  const path = `/v1/refinements/${r.id}/update`;
  const name = `refine ${r.id} ${round}`;
  const action = actions.get(name);
  const waits = pending(action);
  const title = actions.written(`${name} title`) ?? r.rounds[round]!.title ?? "";
  const text = actions.written(name) ?? r.rounds[round]!.text ?? "";
  const send = (start: boolean) => void actions.ask(name, path, { title, text, start });
  const off = now === undefined || waits || r.delivery !== undefined || title.trim() === "";
  return (
    <section className="decide new">
      <h2 id={name}>The new text</h2>
      <label htmlFor={`${name} title`}>Title</label>
      <input id={`${name} title`} type="text" maxLength={256} value={title} disabled={waits} onChange={(e) => actions.write(`${name} title`, clean(e.currentTarget.value))} />
      <label htmlFor={`${name} text`}>Text. The agent wrote it, and you can change it</label>
      <textarea id={`${name} text`} rows={rows(text)} maxLength={60_000} value={text} disabled={waits} onChange={(e) => actions.write(name, clean(e.currentTarget.value))} />
      {r.keeps !== undefined && <><p className="quiet">This stays below it, because somebody else has written in the issue:</p><p className="text kept">{clean(r.keeps.trim())}</p></>}
      {r.delivery
        ? <p>This issue has a delivery now, so its text stays as it is until that has ended.</p>
        : <p className="quiet">Nothing has changed yet. Your tap replaces the title and the text at GitHub, if nobody else has changed them since.</p>}
      <p>
        <button type="button" disabled={off} aria-describedby={name} onClick={() => send(true)}>Update and start</button>{" "}
        <button type="button" className="plain" disabled={off} aria-describedby={name} onClick={() => send(false)}>Only update</button>
      </p>
      <Said action={action} />
    </section>
  );
}

/** Whether the owner has changed the draft, which the agent does not see. */
function changes(r: Refinement, draft: Refinement["rounds"][number], actions: Actions): boolean {
  const name = `refine ${r.id} ${r.rounds.indexOf(draft)}`;
  return (actions.written(name) ?? draft.text) !== draft.text || (actions.written(`${name} title`) ?? draft.title) !== draft.title;
}

function Answer({ r, draft, changed, now, actions }: { r: Refinement; draft: boolean; changed: boolean; now: Now; actions: Actions }) {
  const name = `answer ${r.id} ${r.rounds.length}`;
  const action = actions.get(name);
  const waits = pending(action);
  const note = actions.note(name);
  const failed = r.state === "failed";
  return (
    <section className="decide">
      <label htmlFor={name}>{r.state === "asks" ? "Your answer" : draft ? "Or say what the agent should change" : "What the agent should know"}</label>
      <textarea id={name} rows={3} maxLength={10_000} value={note} disabled={waits} onChange={(e) => actions.write(name, e.currentTarget.value)} />
      {changed && <p className="quiet">The agent does not get what you changed in the draft. Update the issue with it, or say here what matters.</p>}
      <p><button type="button" className={draft && !failed ? "plain" : ""} disabled={now === undefined || waits || (!failed && note.trim() === "")} onClick={() => void actions.ask(name, `/v1/refinements/${r.id}/answer`, { round: r.rounds.length, note })}>{failed ? "Try again" : "Send"}</button></p>
      <Said action={action} />
    </section>
  );
}

function End({ r, now, actions }: { r: Refinement; now: Now; actions: Actions }) {
  const name = `end ${r.id}`;
  const action = actions.get(name);
  const [sure, setSure] = useState(false);
  return (
    <section>
      {sure
        ? <p>Stop this? The issue stays as it is. <button type="button" className="bad" disabled={now === undefined || pending(action)} onClick={() => void actions.ask(name, `/v1/refinements/${r.id}/end`, {})}>Yes, stop it</button></p>
        : <p><button type="button" className="plain" onClick={() => setSure(true)}>Stop refining</button></p>}
      <Said action={action} />
    </section>
  );
}

function Said({ action }: { action: Action | undefined }) {
  return <div role="status">{action && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>;
}

/** The way from an issue into its refinement. */
export function Refine({ project, number, digest, line, off, actions }: { project: string; number: number; digest: string; line: RefinementLine | undefined; off: boolean; actions: Actions }) {
  const name = `refine ${project}#${number}`;
  const action = actions.get(name);
  const begin = async () => {
    const here = location.hash;
    const made = (await actions.ask(name, `${issuePath(project, number)}/refine`, { digest })) as RefinementLine | undefined;
    if (made && location.hash === here) location.hash = `#refine/${made.id}`;
  };
  return (
    <section>
      {line && <p><a href={`#refine/${line.id}`} className="button">Go on refining</a> <span className="quiet">{refinementStates[line.state]}</span></p>}
      {!line && (
        <>
          <p><button type="button" className="plain" disabled={off || pending(action)} onClick={begin}>Refine this first</button></p>
          <p className="quiet">An agent reads the code, asks you what it cannot find out, and drafts a clearer text. Nothing changes before your tap.</p>
        </>
      )}
      <Said action={action} />
    </section>
  );
}

/** The issues that are being refined, on the home page. */
export function Refining({ list }: { list: RefinementLine[] }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>Refining <span className="quiet">{list.length}</span></h2>
      <ul className="steps">
        {list.map((l) => (
          <li key={l.id}>
            <a href={`#refine/${l.id}`}>{clean(l.title)}</a>
            <span className="quiet about">{l.project}#{l.number}. {refinementStates[l.state]}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
