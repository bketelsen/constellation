// The stewards: each looks after a group of projects, and has a notebook that its agents get (ADR-0037).
import type { Look, Notebook, StewardList, StewardPage as Value, SuggestedLine } from "@constellation/schema/api";
import { useEffect, useRef, useState } from "react";
import { type Action, type Actions, unsure } from "./actions.ts";
import { type Now, Time } from "./card.tsx";
import { StepLine } from "./delivery.tsx";
import { Taps } from "./taps.tsx";
import { clean } from "./words.ts";

const waits = (a: Action | undefined) => a?.state === "sending" || a?.state === "late" || a?.state === "done";

/** Its place is always there, because a screen reader says only what changes in one that it knows. */
function Said({ action }: { action: Action | undefined }) {
  return <div role="status">{action && action.state !== "done" && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>;
}

export function StewardsPage({ value: list, now, actions }: { value: StewardList; now: Now; actions: Actions }) {
  const [name, setName] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const key = "steward new";
  const action = actions.get(key);
  const right = /^[a-z0-9][a-z0-9-]{0,39}$/.test(name);
  const taken = list.stewards.some((s) => s.name === name);
  const projects = chosen.filter((p) => list.free.includes(p));
  const make = async () => {
    if (await actions.ask(key, `/v1/stewards/${name}`, { join: projects, leave: [] })) location.hash = `#steward/${name}`;
  };
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>Who looks after which repositories?</h1>
      <p className="quiet">A steward is a group of projects with a notebook. The agents that plan and check a change at L1 or L2 get the notebook of its project. It looks at their code when you ask, and brings <a href="#ideas">ideas</a>.</p>
      {list.stewards.length === 0 && <p>There is no steward yet.</p>}
      {list.stewards.length > 0 && (
        <ul className="steps">
          {list.stewards.map((s) => (
            <li key={s.name}>
              <a href={`#steward/${s.name}`}>{s.name}</a>
              <span className="quiet about">{s.projects.join(", ") || "no project"}{s.notebook.at ? <>. Notebook changed <Time at={s.notebook.at} now={now} /></> : ". Its notebook is empty"}</span>
            </li>
          ))}
        </ul>
      )}
      <section className="decide">
        <h2>A new steward</h2>
        {list.free.length === 0 ? <p className="quiet">Each project at GitHub has one.</p> : (
          <>
            <label htmlFor="name">Its name</label>
            <input id="name" type="text" value={name} maxLength={40} autoCapitalize="none" autoComplete="off" spellCheck={false} disabled={waits(action)} onChange={(e) => setName(e.currentTarget.value)} />
            {name !== "" && !right && <p className="quiet">Small letters, digits and -.</p>}
            {taken && <p className="quiet">There is one with this name.</p>}
            <Projects all={list.free} chosen={projects} off={waits(action)} choose={setChosen} />
            <p><button type="button" disabled={now === undefined || waits(action) || !right || taken || projects.length === 0} onClick={() => void make()}>Make it</button></p>
          </>
        )}
        <Said action={action} />
      </section>
    </main>
  );
}

function Projects({ all, chosen, off, choose }: { all: string[]; chosen: string[]; off: boolean; choose: (projects: string[]) => void }) {
  return (
    <fieldset disabled={off}>
      <legend>Its projects</legend>
      {all.map((p) => (
        <div key={p}>
          <label className="choice"><input type="checkbox" checked={chosen.includes(p)} onChange={(e) => choose(e.currentTarget.checked ? [...chosen, p].sort() : chosen.filter((c) => c !== p))} /> {p}</label>
        </div>
      ))}
    </fieldset>
  );
}

export function StewardPage({ value, now, actions }: { value: Value; now: Now; actions: Actions }) {
  const { steward } = value;
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>{steward.name}</h1>
      <p className="quiet">It looks after {steward.kind} repositories.</p>
      <Taps list={value.taps ?? []} now={now} actions={actions} />
      <Text name={steward.name} notebook={steward.notebook} now={now} actions={actions} />
      <Suggested name={steward.name} list={value.lines ?? []} seen={steward.notebook.version} now={now} actions={actions} />
      <Looks value={value} now={now} actions={actions} />
      <Group value={value} now={now} actions={actions} />
      {value.older.length > 0 && (
        <section>
          <h2>Older notebooks</h2>
          {value.older.map((n) => (
            <details key={n.version}>
              <summary>Version {n.version}{n.at && <>, <Time at={n.at} now={now} /></>}</summary>
              {n.text === "" ? <p className="quiet">It was empty.</p> : <p className="text">{clean(n.text)}</p>}
            </details>
          ))}
        </section>
      )}
    </main>
  );
}

/** The notebook, which the owner changes in place. */
function Text({ name, notebook, now, actions }: { name: string; notebook: Notebook; now: Now; actions: Actions }) {
  const key = `notebook ${name}`;
  const action = actions.get(key);
  const typed = actions.written(key);
  // The version that the owner began to change, also after the page was loaded again. Another one that comes meanwhile must not get lost.
  const from = actions.written(`${key} from`);
  const writes = from !== undefined;
  const text = typed ?? notebook.text;
  const moved = writes && Number(from) !== notebook.version && !waits(action);
  const begin = (version: number) => actions.write(`${key} from`, String(version));
  const field = useRef<HTMLTextAreaElement>(null);
  const top = useRef<HTMLHeadingElement>(null);
  const wrote = useRef(writes);
  useEffect(() => {
    if (wrote.current === writes) return;
    wrote.current = writes;
    (writes ? field : top).current?.focus();
  }, [writes]);
  return (
    <section>
      <h2 ref={top} tabIndex={-1}>Notebook</h2>
      {writes
        ? (
          <>
            {moved && <p className="notice" role="status">The notebook has been changed since you began: <button type="button" className="plain" onClick={() => begin(notebook.version)}>Keep mine in its place</button> It says now:</p>}
            {moved && <p className="text quiet">{clean(notebook.text) || "(nothing)"}</p>}
            <label htmlFor="notebook">What agents should know here: what you prefer, the goals, what was tried, what breaks often</label>
            <textarea id="notebook" ref={field} rows={12} maxLength={8_000} value={text} disabled={waits(action)} onChange={(e) => actions.write(key, e.currentTarget.value)} />
            <p>
              <button type="button" disabled={now === undefined || waits(action) || moved || text === notebook.text} onClick={() => void actions.ask(key, `/v1/stewards/${name}/notebook`, { text, seen: Number(from) })}>Save it</button>{" "}
              <button type="button" className="plain" disabled={waits(action)} onClick={() => actions.forget(key)}>Leave it as it was</button>
            </p>
          </>
        )
        : (
          <>
            {notebook.text === "" ? <p className="quiet">It is empty.</p> : <p className="text">{clean(notebook.text)}</p>}
            {notebook.at && <p className="quiet">Saved <Time at={notebook.at} now={now} /> in the browser {clean(notebook.browser ?? "")}.</p>}
            <p><button type="button" className="plain" disabled={now === undefined || waits(action)} onClick={() => begin(notebook.version)}>Change it</button></p>
          </>
        )}
      <Said action={action} />
    </section>
  );
}

/** What the looks want the notebook to say. Each goes in, or away, with a tap. */
function Suggested({ name, list, seen, now, actions }: { name: string; list: SuggestedLine[]; seen: number; now: Now; actions: Actions }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>Lines that a look suggests <span className="quiet">{list.length}</span></h2>
      {list.map((l) => {
        const key = `line ${l.id}`;
        const action = actions.get(key);
        const off = now === undefined || waits(action);
        const decide = (add: boolean) => () => void actions.ask(key, `/v1/stewards/${name}/lines/${l.id}`, { add, seen });
        return (
          <article key={l.id}>
            <p className="text" id={`line-${l.id}`}>{clean(l.text)}</p>
            <p className="quiet">From a look at {l.project}, <Time at={l.at} now={now} /></p>
            <p>
              <button type="button" disabled={off} aria-describedby={`line-${l.id}`} onClick={decide(true)}>Add it to the notebook</button>{" "}
              <button type="button" className="plain" disabled={off} aria-describedby={`line-${l.id}`} onClick={decide(false)}>No</button>
            </p>
            <Said action={action} />
          </article>
        );
      })}
    </section>
  );
}

const lookStates: Record<Look["state"], string> = { waiting: "waits", working: "reads the repository", done: "done", failed: "failed", dropped: "did not begin" };

function Looks({ value, now, actions }: { value: Value; now: Now; actions: Actions }) {
  const { name, projects, ideas } = value.steward;
  const looks = value.looks ?? [];
  const key = `look ${name}`;
  const action = actions.get(key);
  const runs = looks.some((l) => l.state === "waiting" || l.state === "working");
  return (
    <section>
      <h2>Looks</h2>
      <p>{ideas ? <a href="#ideas">{ideas === 1 ? "1 open idea" : `${ideas} open ideas`}</a> : <span className="quiet">No open idea.</span>}</p>
      {projects.length > 0 && !runs && (
        <>
          <p className="quiet">An agent reads each repository and brings ideas for work, at most 5 each time. It changes nothing.</p>
          <p><button type="button" disabled={now === undefined || waits(action)} onClick={() => void actions.ask(key, `/v1/stewards/${name}/look`, {})}>Look now</button></p>
        </>
      )}
      {runs && <p><button type="button" className="plain" disabled={now === undefined || waits(action)} onClick={() => void actions.ask(key, `/v1/stewards/${name}/look`, { stop: true })}>Stop looking</button></p>}
      <Said action={action} />
      {looks.map((l) => (
        <div key={l.id}>
          <p>
            {l.project} <span className={l.state === "failed" ? "bad" : ""}>{lookStates[l.state]}</span>{l.state === "done" && `, ${l.ideas === 0 ? "no new idea" : l.ideas === 1 ? "1 new idea" : `${l.ideas} new ideas`}`}
            <span className="quiet">, <Time at={l.endedAt ?? l.at} now={now} />, asked for by {clean(l.by)}</span>
          </p>
          {l.why && <p className="quiet text">{clean(l.why)}</p>}
          {l.tasks.length > 0 && <ol className="steps">{l.tasks.map((t) => <StepLine key={t.id} step={{ key: t.id, name: l.tasks.length > 1 ? `Try ${t.round}` : "Agent", outcome: t.state, good: t.state === "done" ? true : t.state === "failed" ? false : undefined, task: t, at: t.createdAt }} at={value.at} now={now} />)}</ol>}
        </div>
      ))}
    </section>
  );
}

function Group({ value, now, actions }: { value: Value; now: Now; actions: Actions }) {
  const { steward, repos, free } = value;
  const [chosen, setChosen] = useState<string[]>();
  const key = `steward ${steward.name}`;
  const action = actions.get(key);
  // Only what the owner has changed, so a change from elsewhere meanwhile stays.
  const [before, setBefore] = useState<string[]>([]);
  const save = async (after: string[]) => {
    const [join, leave] = [after.filter((p) => !before.includes(p)), before.filter((p) => !after.includes(p))];
    if (await actions.ask(key, `/v1/stewards/${steward.name}`, { join, leave })) setChosen(undefined);
  };
  return (
    <section>
      <h2>Repositories</h2>
      {repos.length === 0 && <p className="quiet">It has no project.</p>}
      {repos.map((r) => (
        <div key={r.project}>
          <p>{r.project} <span className="quiet">{r.repo}</span></p>
          {r.without && <p className="notice">Its agents do not get the notebook: {clean(r.without)}.</p>}
        </div>
      ))}
      {chosen
        ? (
          <>
            <Projects all={[...new Set([...steward.projects, ...free])].sort()} chosen={chosen} off={waits(action)} choose={setChosen} />
            <p>
              <button type="button" disabled={now === undefined || waits(action)} onClick={() => void save(chosen)}>Save the group</button>{" "}
              <button type="button" className="plain" disabled={waits(action)} onClick={() => setChosen(undefined)}>Leave it as it was</button>
            </p>
          </>
        )
        : <p><button type="button" className="plain" disabled={now === undefined || waits(action) || unsure(action)} onClick={() => { setBefore(steward.projects); setChosen(steward.projects); }}>Change the group</button></p>}
      <Said action={action} />
    </section>
  );
}
