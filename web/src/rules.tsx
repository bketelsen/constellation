// What the Hub may merge by itself (ADR-0025).
import type { DeliverySummary, MergeBranch, MergeLevel, MergeRules, MergeTry } from "@constellation/schema/api";
import { useLayoutEffect, useRef, useState } from "react";
import { type Actions, unsure } from "./actions.ts";
import { type Now, Time } from "./card.tsx";
import { clean } from "./words.ts";

const levels: Record<MergeLevel, string> = { L3: "L3 and L4", L4: "L4" };

export function RulesPage({ value: rules, now, actions }: { value: MergeRules; now: Now; actions: Actions }) {
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>What may the Hub merge by itself?</h1>
      <p className="quiet">
        Without a rule, nothing. With one, the Hub merges what becomes ready from then on, after the gates, the checks, the review and CI, when
        nobody at GitHub asks for changes. L1 and L2 are always yours. So is a commit that no coder made, and a change when a label on its issue or pull request asks for a stricter level than the rule. The Hub cannot tell what a check tests, so let GitHub require the ones that matter.
      </p>
      {rules.branches.length === 0 && <p>No project has a repository at GitHub. Add one with <code>hub project apply</code>.</p>}
      {rules.branches.map((b) => <Branch key={`${b.repo} ${b.base}`} b={b} now={now} actions={actions} />)}
    </main>
  );
}

function Branch({ b, now, actions }: { b: MergeBranch; now: Now; actions: Actions }) {
  const [wanted, setWanted] = useState<MergeLevel>();
  const key = `rule ${b.repo} ${b.base}`;
  const action = actions.get(key);
  const off = now === undefined || action?.state === "sending" || action?.state === "late" || action?.state === "done";
  // The button that was pressed goes away, so the focus goes to what comes instead of it.
  const whole = useRef<HTMLElement>(null);
  const question = useRef<HTMLParagraphElement>(null);
  const first = useRef<HTMLButtonElement>(null);
  const was = useRef(false);
  useLayoutEffect(() => {
    if (wanted) question.current?.focus();
    else if (was.current) (first.current && !first.current.disabled ? first : whole).current?.focus();
    was.current = wanted !== undefined;
  }, [wanted]);
  const set = (upTo?: MergeLevel) => {
    setWanted(undefined);
    whole.current?.focus();
    void actions.ask(key, "/v1/merge-rules", { repo: b.repo, base: b.base, ...(upTo && { upTo, seen: b.changes }) });
  };
  return (
    <section ref={whole} tabIndex={-1} aria-label={`${b.repo} ${clean(b.base)}`}>
      <h2>{b.repo} <span className="quiet">{clean(b.base)}</span></h2>
      {b.rule
        ? (
          <>
            <p><b className="bad">The Hub merges {levels[b.rule.upTo]}</b> into {clean(b.base)} without asking you. Turned on <Time at={b.rule.at} now={now} /> in the browser {clean(b.rule.browser)}.</p>
            {b.projects.length === 0 && <p className="quiet">No project has this branch now.</p>}
            <p><button type="button" disabled={off} onClick={() => set()}>Turn it off</button></p>
          </>
        )
        : wanted
        ? (
          <>
            <p ref={question} tabIndex={-1}>From now on the Hub merges {levels[wanted]} into {clean(b.base)} of {b.repo}, and nobody reads the change before. Turn this on?</p>
            <p>
              <button type="button" className="bad" disabled={off} onClick={() => set(wanted)}>Yes, turn it on</button>{" "}
              <button type="button" className="plain" onClick={() => setWanted(undefined)}>No</button>
            </p>
          </>
        )
        : (
          <>
            <p>{now === undefined || unsure(action) ? "Whether the Hub merges here is not known now." : "The Hub merges nothing here."}</p>
            <p>
              <button type="button" className="plain" ref={first} disabled={off} onClick={() => setWanted("L4")}>Let it merge L4</button>{" "}
              <button type="button" className="plain" disabled={off} onClick={() => setWanted("L3")}>Let it merge L3 and L4</button>
            </p>
          </>
        )}
      <div role="status">{action && action.state !== "done" && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>
    </section>
  );
}

/** What rules did about the commits of a delivery. */
export function Merges({ list, status, now }: { list: MergeTry[]; status: DeliverySummary["status"]; now: Now }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>Merging by rule</h2>
      <ul className="steps">
        {list.map((m) => (
          <li key={m.head}>
            <code>{m.head.slice(0, 12)}</code>: {m.askedAt ? <>the Hub asked GitHub to merge it <Time at={m.askedAt} now={now} /></> : m.refused || m.head !== status.head || status.state !== "verifying" ? "not merged by the Hub" : "the Hub is about to merge it"}
            {m.refused && <span className="text">{`. It is yours: ${clean(m.refused)}`}</span>}
            <span className="quiet about">By your rule for {levels[m.rule.upTo]}, turned on <Time at={m.rule.at} now={now} /> in the browser {clean(m.rule.browser)}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
