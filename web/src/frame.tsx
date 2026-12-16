// What is around every page: whether the browser is let in and connected, and the page itself.
import type { ComponentChildren } from "preact";
import { clock, type Now } from "./card.tsx";
import type { Shown } from "./view.ts";

interface Props<T> {
  shown: Shown<T>;
  notice: string | undefined;
  /** The page is not the first one. */
  inner: boolean;
  children: (value: T, now: Now) => ComponentChildren;
}

export function Frame<T extends { at: string }>({ shown, notice, inner, children }: Props<T>) {
  return (
    <>
      <header><h1>{inner ? <a href="#">← All deliveries</a> : "Constellation"}</h1></header>
      {notice && <p class="notice" role="status">{notice}</p>}
      {shown.refused ? <Refused {...shown.refused} /> : <Connection shown={shown} />}
      {shown.value && children(shown.value, shown.fresh ? shown.value.at : undefined)}
    </>
  );
}

function Connection({ shown }: { shown: Shown<unknown> }) {
  if (shown.fresh) return null;
  const text = shown.asked === undefined ? "Asking the Hub." : `Not connected to the Hub. This is from ${clock(shown.asked)}.`;
  return <p class="notice bar" role="status">{text}</p>;
}

function Refused({ code, text }: { code: number; text: string }) {
  if (code === 404) return <main><h2>The Hub does not have this delivery</h2></main>;
  return (
    <main>
      <h2>{code === 401 ? "This browser is not paired" : "The Hub does not let this browser in"}</h2>
      {code === 401
        ? <p>On the Hub's machine, run <code>hubd browser NAME</code> with a name for this browser, and open the link that it prints here.</p>
        : <p>{text}</p>}
    </main>
  );
}
