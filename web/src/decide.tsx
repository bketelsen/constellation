import type { Delivery } from "@constellation/schema/api";
import { useState } from "preact/hooks";
import type { Actions } from "./actions.ts";
import { change } from "./hub.ts";
import { clean } from "./words.ts";

/** What the owner can do with a delivery now. */
export function Decide({ value: d, fresh, actions }: { value: Delivery; fresh: boolean; actions: Actions }) {
  const { id, status } = d.summary;
  const [note, setNote] = useState(actions.notes.get(id) ?? "");
  const [sure, setSure] = useState(false);
  const action = actions.get(id);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const off = !fresh || waits;
  const write = (text: string) => {
    actions.notes.set(id, text);
    setNote(text);
  };
  const retry = () => void actions.ask(id, (body, signal) => change(`/v1/deliveries/${id}/retry`, { ...body, note }, signal)).then(() => setNote(actions.notes.get(id) ?? ""));
  const cancel = () => {
    setSure(false);
    void actions.ask(id, (body, signal) => change(`/v1/deliveries/${id}/cancel`, body, signal));
  };
  const said = action && <p class={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"} role="status">{clean(action.text)}</p>;
  if (status.waitsFor === "nothing") return said ? <section>{said}</section> : null;
  const ready = status.state === "ready";
  const who = d.plan || ready ? "the coder" : "the agent";
  return (
    <section class="decide">
      {status.waitsFor === "owner" && (
        <>
          <label for="note">{ready ? "What must change?" : `A note for ${who}, if it needs one`}</label>
          <textarea id="note" rows={3} maxLength={10_000} value={note} disabled={waits} onInput={(e) => write(e.currentTarget.value)} />
          <p class="quiet">This starts a full set of coding rounds.</p>
          <p><button type="button" disabled={off || (ready && note.trim() === "")} onClick={retry}>{ready ? "Send it back" : "Let it go on"}</button></p>
        </>
      )}
      {sure
        ? (
          <>
            <p>Cancel this delivery? Its work stops, and a pull request stays open.</p>
            <p>
              <button type="button" class="bad" disabled={off} onClick={cancel}>Yes, cancel it</button>{" "}
              <button type="button" class="plain" onClick={() => setSure(false)}>No</button>
            </p>
          </>
        )
        : <p><button type="button" class="plain" disabled={off} onClick={() => setSure(true)}>Cancel this delivery</button></p>}
      {said}
    </section>
  );
}
