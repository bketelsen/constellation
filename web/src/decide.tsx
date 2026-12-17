import type { Delivery } from "@constellation/schema/api";
import { useLayoutEffect, useRef, useState } from "react";
import type { Actions } from "./actions.ts";
import { clean } from "./words.ts";

/** What the owner can do with a delivery now. */
export function Decide({ value: d, fresh, actions }: { value: Delivery; fresh: boolean; actions: Actions }) {
  const { id, status } = d.summary;
  const note = actions.note(id);
  const [sure, setSure] = useState(false);
  const action = actions.get(id);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const off = !fresh || waits;
  const retry = () => void actions.ask(id, `/v1/deliveries/${id}/retry`, { note });
  const reopen = () => void actions.ask(id, `/v1/deliveries/${id}/reopen`, { note });
  const cancel = () => {
    setSure(false);
    void actions.ask(id, `/v1/deliveries/${id}/cancel`, {});
  };
  // The button that was pressed goes away, so the focus goes to what comes instead of it.
  const question = useRef<HTMLParagraphElement>(null);
  const first = useRef<HTMLButtonElement>(null);
  const whole = useRef<HTMLElement>(null);
  const was = useRef(false);
  useLayoutEffect(() => {
    if (sure) question.current?.focus();
    else if (was.current) (first.current && !first.current.disabled ? first : whole).current?.focus();
    was.current = sure;
  }, [sure]);
  const said = <div role="status">{action && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>;
  if (status.waitsFor === "nothing") {
    // A merge cannot be taken back. A cancel or a closed pull request can: the work is still on its branch.
    if (status.state === "merged") return <section ref={whole} tabIndex={-1}>{said}</section>;
    return (
      <section className="decide" ref={whole} tabIndex={-1}>
        <label htmlFor="note">What must be done differently?</label>
        <textarea id="note" rows={3} maxLength={10_000} value={note} disabled={waits} onChange={(e) => actions.write(id, e.currentTarget.value)} />
        <p className="quiet">The coder goes on from the branch and the pull request, with this note and a full set of coding rounds.</p>
        <p><button type="button" disabled={off || note.trim() === ""} onClick={reopen}>Take it up again</button></p>
        {said}
      </section>
    );
  }
  const ready = status.state === "ready";
  const who = d.plan || ready ? "the coder" : "the agent";
  return (
    <section className="decide" ref={whole} tabIndex={-1}>
      {status.waitsFor === "owner" && (
        <>
          <label htmlFor="note">{ready ? "What must change?" : `A note for ${who}, if it needs one`}</label>
          <textarea id="note" rows={3} maxLength={10_000} value={note} disabled={waits} onChange={(e) => actions.write(id, e.currentTarget.value)} />
          <p className="quiet">This starts a full set of coding rounds.</p>
          <p><button type="button" disabled={off || (ready && note.trim() === "")} onClick={retry}>{ready ? "Send it back" : "Let it go on"}</button></p>
        </>
      )}
      {sure
        ? (
          <>
            <p ref={question} tabIndex={-1}>Cancel this delivery? Its work stops, and a pull request stays open.</p>
            <p>
              <button type="button" className="bad" disabled={off} onClick={cancel}>Yes, cancel it</button>{" "}
              <button type="button" className="plain" onClick={() => setSure(false)}>No</button>
            </p>
          </>
        )
        : <p><button type="button" className="plain" ref={first} disabled={off} onClick={() => setSure(true)}>Cancel this delivery</button></p>}
      {said}
    </section>
  );
}
