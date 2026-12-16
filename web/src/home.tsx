import type { DeliverySummary, Home } from "@constellation/schema/api";
import { Card, type Now, Time } from "./card.tsx";
import { clean, groups, sentence, standstill } from "./words.ts";

export function HomePage({ value: home, now }: { value: Home; now: Now }) {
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
      <Group title="Moving" list={all.moving} now={now} />
      <Group title="Recent" list={all.recent} now={now} />
    </main>
  );
}

function Group({ title, list, now }: { title: string; list: DeliverySummary[]; now: Now }) {
  if (list.length === 0) return <h2>{title} <span class="quiet">nothing</span></h2>;
  return (
    <section>
      <h2>{title} <span class="quiet">{list.length}</span></h2>
      {list.map((d) => <Card key={d.id} d={d} now={now} />)}
    </section>
  );
}
