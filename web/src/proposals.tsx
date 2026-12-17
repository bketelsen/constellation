// The changes of projects that weaken them, and so wait for the owner (ADR-0031).
import type { ProjectProposal, ProjectProposalPage } from "@constellation/schema/api";
import type { Actions } from "./actions.ts";
import { type Now, Time } from "./card.tsx";
import type { Answer } from "./view.ts";
import { clean } from "./words.ts";

const path = (id: string): string => `/v1/project-proposals/${id}`;

/** The proposal that an address names after its #. */
export function proposalIn(hash: string): string | undefined {
  return /^#proposal\/([0-9A-Z]{26})$/.exec(hash)?.[1];
}

export async function proposal(id: string, signal: AbortSignal): Promise<Answer<ProjectProposalPage>> {
  const response = await fetch(path(id), { cache: "no-store", signal });
  if (response.ok) return { status: "ok", value: (await response.json()) as ProjectProposalPage };
  const text = (await response.text()).trim();
  if ([401, 403, 404].includes(response.status)) return { status: "refused", code: response.status, text };
  throw new Error(`the Hub answers ${response.status}: ${text}`);
}

/** On the home page: each change that waits, with the way to its own page. */
export function Proposals({ list, now }: { list: ProjectProposal[]; now: Now }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>Changes of projects <span className="quiet">{list.length}</span></h2>
      {list.map((p) => <Proposal key={p.id} p={p} now={now} />)}
    </section>
  );
}

/** A change that waits. */
export function Proposal({ p, now }: { p: ProjectProposal; now: Now }) {
  return (
    <div className="proposal">
      <h3><a href={`#proposal/${p.id}`}>{title(p)}</a></h3>
      <Why p={p} />
      <p className="quiet">Asked for by {clean(p.author)}, <Time at={p.createdAt} now={now} />.</p>
      <p><a href={`#proposal/${p.id}`} className="button">Decide</a></p>
    </div>
  );
}

export const title = (p: ProjectProposal): string => (p.baseVersion === 0 ? `A new project: ${p.project}` : `A change of ${p.project}`);

function Why({ p }: { p: ProjectProposal }) {
  return <ul>{p.weakens.map((w) => <li key={`${w.field} ${w.why}`}><code>{clean(w.field)}</code>: {clean(w.why)}</li>)}</ul>;
}

const changes: Record<string, string> = { "+": "added", "-": "removed" };

/**
 * A difference, line by line. The sign has a column of its own, and the whole line has its color, so
 * no text of a client can look like a sign or like a line of its own, wherever the screen breaks it.
 */
export function Diff({ text }: { text: string }) {
  // Without the names of the two versions. Each line is cleaned by itself, so nothing in one of them begins another one.
  const lines = text.replace(/\n$/, "").split("\n").slice(2).map((line) => clean(line.replaceAll("\r", "\\u000d")));
  return (
    <div className="diff">
      {lines.map((line, i) => {
        const sign = line.charAt(0);
        if (sign === "@") return i > 0 && <p key={i} className="quiet">Lines that stay are left out here.</p>;
        const rest = line.slice(1);
        const deep = `${Math.min(rest.search(/[^ ]|$/), 16) + 2}ch`; // what wraps is deeper than its line
        return (
          <div key={i} className={changes[sign]}>
            <span className="sign" aria-hidden="true">{sign}</span>
            {changes[sign] && <span className="spoken">{changes[sign]}: </span>}
            <code style={{ paddingLeft: deep, textIndent: `-${deep}` }}>{blanks(rest)}</code>
          </div>
        );
      })}
    </div>
  );
}

/** Many spaces could push the rest of a line out of sight, so they are counted. */
const blanks = (text: string) =>
  text.split(/(\t+| {17,})/).map((part, i) => (i % 2 === 0 ? part : <mark key={i}>{part.length} {part.startsWith("\t") ? "tab" : "space"}{part.length > 1 && "s"}</mark>));

/** One change, as the owner reads it and decides. Its id stands for exactly this text. */
export function ProposalPage({ value, now, actions }: { value: ProjectProposalPage; now: Now; actions: Actions }) {
  const { proposal: p, state } = value;
  const key = `proposal ${p.id}`;
  const action = actions.get(key);
  const off = now === undefined || action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const decide = (what: "approve" | "reject") => void actions.ask(key, `${path(p.id)}/${what}`, {});
  return (
    <main>
      <h1 className="summary" tabIndex={-1}>{title(p)}</h1>
      <p className="quiet">Asked for by {clean(p.author)}, <Time at={p.createdAt} now={now} />.</p>
      {p.reason === "" ? <p className="quiet">They gave no reason.</p> : (
        <figure>
          <figcaption className="quiet">Their reason, in their words:</figcaption>
          <blockquote className="text">{clean(p.reason)}</blockquote>
        </figure>
      )}
      <h2>Why it needs you</h2>
      <Why p={p} />
      <h2>All that changes {p.baseVersion > 0 && <span className="quiet">since version {p.baseVersion}</span>}</h2>
      <Diff text={value.diff} />
      {state === "open" && (
        <section className="decide">
          <p className="quiet">This approves exactly the change above. Tasks that already have a runner keep the version that they have.</p>
          <p>
            <button type="button" disabled={off} onClick={() => decide("approve")}>Approve this change</button>{" "}
            <button type="button" className="plain" disabled={off} onClick={() => decide("reject")}>Reject it</button>
          </p>
        </section>
      )}
      {state === "outdated" && <p className="notice">The project has got another version since, so nobody can approve this any more. It must be asked for again.</p>}
      {(state === "approved" || state === "rejected") && (
        <p className="notice">
          {state === "approved" ? `Approved by ${clean(value.decidedBy!)}. It is version ${value.version} now` : `Rejected by ${clean(value.decidedBy!)}`}, <Time at={value.decidedAt!} now={now} />.
        </p>
      )}
      <div role="status">{action && action.state !== "done" && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>
    </main>
  );
}
