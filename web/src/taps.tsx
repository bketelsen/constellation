// What the chief has asked for and cannot be undone: a card that the Hub makes, and the owner's tap (ADR-0035).
import type { MergeLevel, Tap, TapPage } from "@constellation/schema/api";
import { useEffect, useState } from "react";
import type { Actions } from "./actions.ts";
import { Link, type Now, Time } from "./card.tsx";
import { Diff } from "./proposals.tsx";
import { clean } from "./words.ts";

/** A card that cannot be used yet looks again this often, and one that can only now and then, because GitHub counts the questions. */
const again = { waits: 20_000, ready: 60_000 };
const levels: Record<MergeLevel, string> = { L3: "L3 and L4", L4: "L4" };
const checks = { passed: "checks passed", failed: "a check failed", running: "checks run" };

/** Each thing that waits for a tap. */
export function Taps({ list, now, actions }: { list: Tap[]; now: Now; actions: Actions }) {
  if (list.length === 0) return null;
  return (
    <section>
      <h2>The chief asks <span className="quiet">{list.length}</span></h2>
      {list.map((t) => <TapCard key={t.id} tap={t} now={now} actions={actions} />)}
    </section>
  );
}

export function TapCard({ tap, now, actions }: { tap: Tap; now: Now; actions: Actions }) {
  const [page, setPage] = useState<TapPage>();
  const [away, setAway] = useState(false);
  const key = `tap ${tap.id}`;
  const action = actions.get(key);
  // GitHub says more with time, such as that the checks have passed, and no event tells of that.
  useEffect(() => {
    const end = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const look = async () => {
      clearTimeout(timer);
      if (document.hidden) return;
      const response = await fetch(`/v1/taps/${tap.id}`, { cache: "no-store", signal: end.signal }).catch(() => undefined);
      const next = response?.ok ? ((await response.json().catch(() => undefined)) as TapPage | undefined) : undefined;
      if (end.signal.aborted) return;
      if (next) setPage(next);
      setAway(!next);
      if (!next?.outdated) timer = setTimeout(() => void look(), next && !next.hindrance ? again.ready : again.waits);
    };
    void look();
    document.addEventListener("visibilitychange", look);
    return () => {
      end.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", look);
    };
  }, [tap.id, action?.state]);
  const sends = now === undefined || action?.state === "sending" || action?.state === "late" || action?.state === "done";
  const may = page !== undefined && !away && !page.hindrance && page.tap.state === "open";
  const pull = page?.pull;
  const decide = (what: "approve" | "reject") => void actions.ask(key, `/v1/taps/${tap.id}/${what}`, what === "approve" && pull ? { level: pull.level } : {});
  return (
    <article className="tap" aria-label={tap.kind === "notebook" ? `Notebook of ${tap.steward}` : tap.kind === "merge" ? `Merge ${tap.repo}#${tap.pull}` : `Merge rule of ${tap.repo}`}>
      {tap.kind === "merge"
        ? (
          <>
            <p className="top"><span className="state">Merge?</span> <Link to={`https://github.com/${tap.repo}/pull/${tap.pull}`}>{tap.repo}#{tap.pull}</Link></p>
            <h3>{clean(tap.title ?? "")}</h3>
            {pull && <p>{pull.level}, {pull.files} {pull.files === 1 ? "file" : "files"}, +{pull.additions} −{pull.removed}, {pull.checks ? checks[pull.checks] : "no checks"}</p>}
            <p className="quiet">Commit <code>{tap.head?.slice(0, 12)}</code>{pull && <> by {clean(pull.by)}</>}, into {clean(tap.base ?? "")}</p>
          </>
        )
        : tap.kind === "notebook"
        ? (
          <>
            <p className="top"><span className="state">Notebook?</span> <a href={`#steward/${tap.steward}`}>{tap.steward}</a></p>
            <h3>Agents that plan and check get this from now on</h3>
            {page?.diff && <Diff text={page.diff} />}
          </>
        )
        : (
          <>
            <p><span className="state">Merge rule?</span> {tap.repo}, {clean(tap.base ?? "")}</p>
            <h3>{tap.upTo ? `From now on the Hub merges ${levels[tap.upTo]} without asking you` : "The Hub merges nothing by itself any more"}</h3>
            {page && !page.outdated && <p className="quiet">Now it merges {page.now ? levels[page.now] : "nothing"} by itself.</p>}
          </>
        )}
      {page?.hindrance && <p className="notice">{page.outdated ? "This cannot be done any more" : "Not yet"}: {clean(page.hindrance)}.</p>}
      {away && <p className="notice">{tap.kind === "notebook" ? "The Hub cannot show it now." : "What GitHub says of it cannot be read now."}</p>}
      <p>
        {/* A button with another level is another button, so a finger that is down already does not tap it. */}
        {!page?.outdated && <><button key={pull?.level ?? page?.now} type="button" disabled={sends || !may} onClick={() => decide("approve")}>{tap.kind === "notebook" ? "Save it" : tap.kind === "merge" ? "Merge" : tap.upTo ? "Turn it on" : "Turn it off"}</button>{" "}</>}
        <button type="button" className="plain" disabled={sends} onClick={() => decide("reject")}>{page?.outdated ? "Put it away" : "No"}</button>
      </p>
      <p className="quiet">Asked for by the chief, <Time at={tap.createdAt} now={now} />.</p>
      <div role="status">{action && action.state !== "done" && <p className={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"}>{clean(action.text)}</p>}</div>
    </article>
  );
}
