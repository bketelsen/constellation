import type { Issue, IssueList } from "@constellation/schema/api";
import { useLayoutEffect, useRef, useState } from "react";
import type { Actions } from "./actions.ts";
import { Card, Link, type Now, Time } from "./card.tsx";
import { issuePath } from "./hub.ts";
import { Refine } from "./refine.tsx";
import { clean, refinementStates, states } from "./words.ts";

/** The open issues of the projects. */
export function IssuesPage({ value: list, now }: { value: IssueList; now: Now }) {
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>Which issue should start?</h1>
      {list.projects.length === 0 && <p>No project has a repository at GitHub. Add one with <code>hub project apply</code>.</p>}
      {list.projects.map((p) => (
        <section key={p.project}>
          <h2>{p.project} <span className="quiet">{p.repo}</span></h2>
          {p.error && <p className="notice text">{p.repo ? "GitHub does not answer for this one" : "The Hub cannot read this project"}: {clean(p.error)}</p>}
          {!p.error && p.issues.length === 0 && <p className="quiet">No open issue.</p>}
          {p.issues.length > 0 && (
            <ul className="steps">
              {p.issues.map((i) => (
                <li key={i.number}>
                  <a href={i.delivery ? `#delivery/${i.delivery.id}` : i.refinement ? `#refine/${i.refinement.id}` : `#issue/${p.project}/${i.number}`}>{clean(i.title)}</a>
                  <span className="quiet about">#{i.number}, <Time at={i.createdAt} now={now} />{i.delivery && `. It has a delivery: ${states[i.delivery.status.state]}`}{!i.delivery && i.refinement && `. ${refinementStates[i.refinement.state]}`}</span>
                </li>
              ))}
            </ul>
          )}
          {p.more && <p className="quiet">These are the newest {p.issues.length}. <Link to={`https://github.com/${p.repo}/issues`}>All issues</Link></p>}
        </section>
      ))}
    </main>
  );
}

/** One issue, as the owner reads it and starts it. */
export function IssuePage({ value, now, actions }: { value: Issue; now: Now; actions: Actions }) {
  return (
    <main>
      {value.delivery && <Card d={value.delivery} now={now} />}
      <Approve value={value} now={now} actions={actions} />
    </main>
  );
}

/** An issue with the button that starts exactly what is on the screen. It is small inside of another page. */
export function Approve({ value, now, actions, small }: { value: Issue; now: Now; actions: Actions; small?: boolean }) {
  // What the owner reads stays until they ask for the new text, so nobody starts a text that came
  // in the moment before.
  const [read, setRead] = useState(value);
  const title = useRef<HTMLHeadingElement>(null);
  const taken = useRef(false);
  const changed = read.digest !== value.digest;
  // Where it is and who wrote it belong to the text that is on the screen.
  const shown = changed ? read : value;
  const key = `issue ${value.project}#${value.number}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const start = () => void actions.ask(key, `${issuePath(value.project, value.number)}/start`, { digest: read.digest });
  const showNew = () => {
    setRead(value);
    taken.current = true;
  };
  // The button goes away, so the focus goes to the title, when that is the new one.
  useLayoutEffect(() => {
    if (taken.current) title.current?.focus();
  }, [read]);
  return (
    <>
      <article>
        <p className="top">
          <Link to={`https://github.com/${shown.repo}/issues/${shown.number}`}>{shown.repo}#{shown.number}</Link>
          <span className="quiet">{clean(shown.by)}, <Time at={shown.createdAt} now={now} /></span>
          {shown.level && <span className="quiet">{shown.level}</span>}
        </p>
        {small ? <h3 tabIndex={-1} ref={title}>{clean(shown.title)}</h3> : <h1 tabIndex={-1} ref={title}>{clean(shown.title)}</h1>}
        {shown.body === "" ? <p className="quiet">It has no text.</p> : <p className="text">{clean(shown.body)}</p>}
      </article>
      {changed && (
        <p className="notice" role="status">
          {read.repo === value.repo ? "This issue has changed since you opened it." : `The project has another repository since you opened this issue: ${value.repo}.`} <button type="button" className="plain" onClick={showNew}>Show the new text</button>
        </p>
      )}
      {!value.delivery && (
        <section className="decide">
          <p className="quiet">Agents get exactly this title and text, and work on it until a pull request is ready for you.</p>
          <p><button type="button" disabled={now === undefined || changed || waits} onClick={start}>Start this</button></p>
        </section>
      )}
      {!value.delivery && !small && <Refine project={value.project} number={value.number} digest={read.digest} line={value.refinement} off={now === undefined || changed} actions={actions} />}
      <div role="status">{action && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>
    </>
  );
}
