// What is around every page: whether the browser is let in and connected, and the page itself.
import type { ReactNode } from "react";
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
  children: (value: T, now: Now) => ReactNode;
}

export function Frame<T extends { at: string }>({ shown, notice, back, missing, children }: Props<T>) {
  return (
    <>
      <header>{back ? <nav><a href={back.to}>← {back.text}</a></nav> : <h1 tabIndex={-1}>Constellation</h1>}</header>
      <div role="status">{notice && <p className="notice">{notice}</p>}</div>
      {shown.refused ? <Refused {...shown.refused} missing={missing} Heading={back ? "h1" : "h2"} /> : <Connection shown={shown} />}
      {shown.value && children(shown.value, shown.fresh ? shown.value.at : undefined)}
      <Footer />
    </>
  );
}

/** Its place is always there, because a screen reader says only what changes in one that it knows. */
function Connection({ shown }: { shown: Shown<unknown> }) {
  const text = shown.asked === undefined ? "Asking the Hub." : `Not connected to the Hub. This is from ${clock(shown.asked)}.`;
  return <div className="bar" role="status">{!shown.fresh && <p className="notice">{text}</p>}</div>;
}

/** Its title is the one of the page, when the page has no other. */
export function Refused({ code, text, missing, Heading }: { code: number; text: string; missing: string | undefined; Heading: "h1" | "h2" }) {
  if (code === 404) return <main><Heading className="problem" tabIndex={-1}>{missing}</Heading></main>;
  if (code === 502) return <main><Heading className="problem" tabIndex={-1}>GitHub does not answer</Heading><p className="text">{clean(text)}</p></main>;
  return (
    <main>
      <Heading className="problem" tabIndex={-1}>{code === 401 ? "This browser is not paired" : "The Hub does not let this browser in"}</Heading>
      {code === 401
        ? <p>On the Hub's machine, run <code>hubd browser NAME</code> with a name for this browser, and open the link that it prints here.</p>
        : <p>{text}</p>}
    </main>
  );
}

/** The page has the version of the hubd that serves it, so that the owner can tell which one runs. */
function Footer() {
  const version = document.querySelector<HTMLMetaElement>("meta[name=hubd-version]")?.content;
  return version ? <footer className="quiet">hubd {version}</footer> : null;
}
