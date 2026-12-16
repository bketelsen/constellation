// What is around every page: whether the browser is let in and connected, and the page itself.
import type { ComponentChildren } from "preact";
import { clock, type Now } from "./card.tsx";
import type { Shown } from "./view.ts";
import { clean } from "./words.ts";

interface Props<T> {
  shown: Shown<T>;
  notice: string | undefined;
  /** Where the page before this one is. The first one has none. */
  back?: { to: string; text: string };
  /** What the Hub does not have when it says 404. */
  missing?: string;
  children: (value: T, now: Now) => ComponentChildren;
}

export function Frame<T extends { at: string }>({ shown, notice, back, missing, children }: Props<T>) {
  return (
    <>
      <header><h1>{back ? <a href={back.to}>← {back.text}</a> : "Constellation"}</h1></header>
      {notice && <p class="notice" role="status">{notice}</p>}
      {shown.refused ? <Refused {...shown.refused} missing={missing} /> : <Connection shown={shown} />}
      {shown.value && children(shown.value, shown.fresh ? shown.value.at : undefined)}
    </>
  );
}

function Connection({ shown }: { shown: Shown<unknown> }) {
  if (shown.fresh) return null;
  const text = shown.asked === undefined ? "Asking the Hub." : `Not connected to the Hub. This is from ${clock(shown.asked)}.`;
  return <p class="notice bar" role="status">{text}</p>;
}

function Refused({ code, text, missing }: { code: number; text: string; missing: string | undefined }) {
  if (code === 404) return <main><h2>{missing}</h2></main>;
  if (code === 502) return <main><h2>GitHub does not answer</h2><p class="text">{clean(text)}</p></main>;
  return (
    <main>
      <h2>{code === 401 ? "This browser is not paired" : "The Hub does not let this browser in"}</h2>
      {code === 401
        ? <p>On the Hub's machine, run <code>hubd browser NAME</code> with a name for this browser, and open the link that it prints here.</p>
        : <p>{text}</p>}
    </main>
  );
}
