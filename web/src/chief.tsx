import type { Chief, ChiefTurn } from "@constellation/schema/api";
import { useState } from "preact/hooks";
import type { Actions } from "./actions.ts";
import { type Now, Time } from "./card.tsx";
import { clean, opens, turnCost, turnState } from "./words.ts";

const turns = "/v1/chief/turns";

/** The owner's questions and what the chief says, the newest first. */
export function ChiefPage({ value: { turns: all, runner }, now, actions }: { value: Chief; now: Now; actions: Actions }) {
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
      <h1 class="summary" tabIndex={-1}>Ask the chief</h1>
      <label for="question">It knows what the home page shows, and changes nothing.</label>
      <textarea id="question" rows={3} maxLength={8000} value={question} disabled={sends} onInput={(e) => actions.write("chief", e.currentTarget.value)} />
      {all.length > 0 && (
        <p><label class="choice"><input type="checkbox" checked={fresh} disabled={sends} onChange={(e) => setFresh(e.currentTarget.checked)} /> Start anew, without what was said before</label></p>
      )}
      <p><button type="button" disabled={now === undefined || sends || open || question.trim() === ""} onClick={() => void ask()}>Ask</button></p>
      <Said action={action} />
      {all.map((turn) => <Turn key={turn.id} turn={turn} runner={runner} now={now} actions={actions} busy={open || sends} />)}
    </main>
  );
}

function Turn({ turn, runner, now, actions, busy }: { turn: ChiefTurn; runner: boolean; now: Now; actions: Actions; busy: boolean }) {
  const key = `chief ${turn.id}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const state = turnState(turn, runner);
  const cost = turnCost(turn);
  return (
    <article class={`turn ${turn.state}`}>
      <p class="quiet">You, <Time at={turn.at} now={now} />{turn.fresh && ", starting anew"}</p>
      <h2 class="text">{clean(turn.question)}</h2>
      {turn.text !== "" && <p class="text answer">{clean(turn.text)}</p>}
      <div role="status">{state && <p class={turn.state === "failed" ? "bad text" : "quiet"}>{clean(state)}</p>}</div>
      {turn.retryAt && <p class="quiet">Try again <Time at={turn.retryAt} now={now} />. Until then the Hub does not ask it.</p>}
      {cost && <p class="quiet">{clean(cost)}</p>}
      {opens(turn) && <p><button type="button" class="plain" disabled={waits} onClick={() => void actions.ask(key, `${turns}/${turn.id}/stop`, {})}>Stop</button></p>}
      {turn.state === "failed" && (
        <p><button type="button" class="plain" disabled={now === undefined || waits || busy} onClick={() => void actions.ask(key, turns, { question: turn.question, fresh: turn.fresh })}>Ask again</button></p>
      )}
      <Said action={action} />
    </article>
  );
}

/** Where a request is. One that is done shows in the conversation. */
function Said({ action }: { action: ReturnType<Actions["get"]> }) {
  return (
    <div role="status">
      {action && action.state !== "done" && <p class={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}
    </div>
  );
}
