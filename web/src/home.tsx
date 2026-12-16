import type { DeliverySummary, Home } from "@constellation/schema/api";
import type { Actions } from "./actions.ts";
import { Card, type Now, Time } from "./card.tsx";
import { clean, groups, sentence, standstill } from "./words.ts";

export function HomePage({ value: home, now, actions }: { value: Home; now: Now; actions: Actions }) {
  const all = groups(home);
  return (
    <main>
      <p class="summary" role="status">{sentence(all)}</p>
      {home.drain.on && (
        <p class="notice">
          The Hub drains and starts no task until {home.drain.until && <Time at={home.drain.until} now={now} />}: {clean(home.drain.reason ?? "")}. Still running: {home.drain.running}.
        </p>
      )}
      {standstill(home).map((reason) => <p class="notice" key={reason}>{reason}</p>)}
      {home.movesDeliveries && <p><a href="#issues" class="button">Start an issue</a></p>}
      <Group title="Needs you" list={all.needsYou} now={now} />
      <Group title="Moving" list={all.moving} now={now} actions={home.movesDeliveries ? actions : undefined} />
      <Group title="Recent" list={all.recent} now={now} />
    </main>
  );
}

/** With actions, the owner can change the order of the list. */
function Group({ title, list, now, actions }: { title: string; list: DeliverySummary[]; now: Now; actions?: Actions | undefined }) {
  if (list.length === 0) return <h2>{title} <span class="quiet">nothing</span></h2>;
  return (
    <section>
      <h2>{title} <span class="quiet">{list.length}</span></h2>
      {list.map((d, i) => <Card key={d.id} d={d} now={now}>{actions && <First id={d.id} is={i === 0} fresh={now !== undefined} actions={actions} />}</Card>)}
    </section>
  );
}

function First({ id, is, fresh, actions }: { id: string; is: boolean; fresh: boolean; actions: Actions }) {
  const key = `first ${id}`;
  const action = actions.get(key);
  const waits = action?.state === "sending" || action?.state === "late" || action?.state === "done";
  return (
    <>
      {!is && <p><button type="button" class="plain" disabled={!fresh || waits} onClick={() => void actions.ask(key, `/v1/deliveries/${id}/first`, {})}>Do this first</button></p>}
      {action && action.state !== "done" && <p class={action.state === "refused" || action.state === "unknown" ? "bad text" : "quiet"} role="status">{clean(action.text)}</p>}
    </>
  );
}
