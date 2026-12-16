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
      <h2>Changes of projects <span class="quiet">{list.length}</span></h2>
      {list.map((p) => (
        <div class="proposal" key={p.id}>
          <h3><a href={`#proposal/${p.id}`}>{title(p)}</a></h3>
          <Why p={p} />
          <p class="quiet">Asked for by {clean(p.author)}, <Time at={p.createdAt} now={now} />.</p>
          <p><a href={`#proposal/${p.id}`} class="button">Decide</a></p>
        </div>
      ))}
    </section>
  );
}

const title = (p: ProjectProposal): string => (p.baseVersion === 0 ? `A new project: ${p.project}` : `A change of ${p.project}`);

function Why({ p }: { p: ProjectProposal }) {
  return <ul>{p.weakens.map((w) => <li key={w.field}><code>{clean(w.field)}</code>: {clean(w.why)}</li>)}</ul>;
}

/** One change, as the owner reads it and decides. Its id stands for exactly this text. */
export function ProposalPage({ value, now, actions }: { value: ProjectProposalPage; now: Now; actions: Actions }) {
  const { proposal: p, state } = value;
  const key = `proposal ${p.id}`;
  const action = actions.get(key);
  const off = now === undefined || action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const decide = (what: "approve" | "reject") => void actions.ask(key, `${path(p.id)}/${what}`, {});
  return (
    <main>
      <p class="summary">{title(p)}</p>
      <p class="quiet">Asked for by {clean(p.author)}, <Time at={p.createdAt} now={now} />.</p>
      <p class="text">{p.reason ? clean(p.reason) : "No reason was given."}</p>
      <h2>Why it needs you</h2>
      <Why p={p} />
      <h2>All that changes {p.baseVersion > 0 && <span class="quiet">since version {p.baseVersion}</span>}</h2>
      <pre class="diff">{clean(value.diff)}</pre>
      {state === "open" && (
        <section class="decide">
          <p class="quiet">This approves exactly the change above. Tasks that already have a runner keep the version that they have.</p>
          <p>
            <button type="button" disabled={off} onClick={() => decide("approve")}>Approve this change</button>{" "}
            <button type="button" class="plain" disabled={off} onClick={() => decide("reject")}>Reject it</button>
          </p>
        </section>
      )}
      {state === "outdated" && <p class="notice">The project has got another version since, so nobody can approve this any more. It must be asked for again.</p>}
      {(state === "approved" || state === "rejected") && (
        <p class="notice">
          {state === "approved" ? `Approved by ${clean(value.decidedBy!)}. It is version ${value.version} now` : `Rejected by ${clean(value.decidedBy!)}`}, <Time at={value.decidedAt!} now={now} />.
        </p>
      )}
      {action && action.state !== "done" && <p class={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"} role="status">{clean(action.text)}</p>}
    </main>
  );
}
