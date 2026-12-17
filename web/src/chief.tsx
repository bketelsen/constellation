import type { Chief, ChiefTurn } from "@constellation/schema/api";
import { useState } from "react";
import type { Actions } from "./actions.ts";
import { Card, Link, type Now, Time } from "./card.tsx";
import { Offers, Order, Said } from "./offers.tsx";
import { Proposal, title } from "./proposals.tsx";
import { type Ref, answerParts, clean, opens, states, turnCost, turnState } from "./words.ts";

const turns = "/v1/chief/turns";

/** The owner's questions and what the chief says, the newest first. */
export function ChiefPage({ value, now, actions }: { value: Chief; now: Now; actions: Actions }) {
  const all = value.turns;
  const [fresh, setFresh] = useState(false);
  const question = actions.note("chief");
  const action = actions.get("chief");
  const sends = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const open = all.some(opens);
  const ask = async () => {
    await actions.ask("chief", turns, { question, fresh });
    if (actions.get("chief")?.state !== "refused") setFresh(false);
  };
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>Ask the chief</h1>
      <label htmlFor="question">It reads what the Hub has. It can change the order of the work. All else waits for your tap.</label>
      <textarea id="question" rows={3} maxLength={8000} value={question} disabled={sends} onChange={(e) => actions.write("chief", e.currentTarget.value)} />
      {all.length > 0 && (
        <p><label className="choice"><input type="checkbox" checked={fresh} disabled={sends} onChange={(e) => setFresh(e.currentTarget.checked)} /> Start anew, without what was said before</label></p>
      )}
      <p><button type="button" disabled={now === undefined || sends || open || question.trim() === ""} onClick={() => void ask()}>Ask</button></p>
      <Said action={action} />
      {all.map((turn, i) => <Turn key={turn.id} turn={turn} chief={value} now={now} actions={actions} busy={open || sends} newest={i === 0} />)}
    </main>
  );
}

function Turn({ turn, chief, now, actions, busy, newest }: { turn: ChiefTurn; chief: Chief; now: Now; actions: Actions; busy: boolean; newest: boolean }) {
  const key = `chief ${turn.id}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const state = turnState(turn, chief.runner);
  const cost = turnCost(turn);
  return (
    <article className={`turn ${turn.state}`}>
      <p className="quiet">You, <Time at={turn.at} now={now} />{turn.fresh && ", starting anew"}</p>
      <h2 className="text">{clean(turn.question)}</h2>
      <Answer turn={turn} chief={chief} now={now} />
      {turn.order && <Order order={turn.order} deliveries={chief.deliveries} now={now} actions={actions} />}
      <Offers turn={turn} chief={chief} now={now} actions={actions} newest={newest} />
      <div role="status">{state && <p className={turn.state === "failed" ? "bad text" : "quiet"}>{clean(state)}</p>}</div>
      {turn.retryAt && <p className="quiet">Try again <Time at={turn.retryAt} now={now} />. Until then the Hub does not ask it.</p>}
      {cost && <p className="quiet">{clean(cost)}</p>}
      {opens(turn) && <p><button type="button" className="plain" disabled={waits} onClick={() => void actions.ask(key, `${turns}/${turn.id}/stop`, {})}>Stop</button></p>}
      {turn.state === "failed" && (
        <p><button type="button" className="plain" disabled={now === undefined || waits || busy} onClick={() => void actions.ask(key, turns, { question: turn.question, fresh: turn.fresh })}>Ask again</button></p>
      )}
      <Said action={action} />
    </article>
  );
}

/** What the chief says, with the records that it names as they are now. */
function Answer({ turn, chief, now }: { turn: ChiefTurn; chief: Chief; now: Now }) {
  // A Hub from before the references has checked none in its answers, and sends no records.
  const checked = (chief.deliveries as unknown) !== undefined;
  const parts = checked ? answerParts(turn.text) : [{ text: [turn.text] }];
  const names = parts.some((p) => "card" in p || p.text.some((t) => typeof t !== "string"));
  return (
    <>
      {parts.map((part, i) => {
        if (!("card" in part)) return <p key={i} className="text answer">{part.text.map((t) => (typeof t === "string" ? clean(t) : <Name r={t} chief={chief} />))}</p>;
        const r = part.card;
        const d = r.kind === "delivery" && chief.deliveries.find((d) => d.id === r.id);
        if (d) return <Card key={i} d={d} now={now} within={`${turn.id}-${i}-`} />;
        const p = r.kind === "proposal" && chief.proposals.find((p) => p.id === r.id);
        if (p) return <Proposal key={i} p={p} now={now} />;
        return <p key={i}><Name r={r} chief={chief} /></p>;
      })}
      {checked && turn.state === "done" && !names && !turn.offers && !turn.order && <p className="quiet">This answer names no record of the Hub.</p>}
    </>
  );
}

/** A record inside of a sentence. */
function Name({ r, chief }: { r: Ref; chief: Chief }) {
  if (r.kind === "pull") return <Link to={`https://github.com/${r.repo}/pull/${r.number}`}>{r.repo}#{r.number}</Link>;
  if (r.kind === "issue") return <a href={`#issue/${r.project}/${r.number}`}>{r.project}#{r.number}</a>;
  if (r.kind === "project") return <>{r.project}</>;
  if (r.kind === "proposal") {
    const p = chief.proposals.find((p) => p.id === r.id);
    return <a href={`#proposal/${r.id}`}>{p ? title(p) : "A change of a project that does not wait any more"}</a>;
  }
  const d = chief.deliveries.find((d) => d.id === r.id);
  return d ? <><a href={`#delivery/${d.id}`}>{d.repo}#{d.issue} {clean(d.title)}</a> ({states[d.status.state]})</> : <>a delivery that the Hub does not have</>;
}
