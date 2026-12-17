import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { flushSync } from "react-dom";
import type { Chat, Chief, Delivery, Home, IdeaList, IdeaPage as IdeaValue, Issue, IssueList, MergeRules, ProjectProposalPage, Refinement, StewardList, StewardPage as StewardValue } from "@constellation/schema/api";
import { Actions } from "./actions.ts";
import { chatIn } from "./chat.ts";
import { ChatPage } from "./chat.tsx";
import { ChiefPage } from "./chief.tsx";
import { DeliveryPage } from "./delivery.tsx";
import { Frame } from "./frame.tsx";
import { HomePage } from "./home.tsx";
import { IdeaPage, IdeasPage } from "./ideas.tsx";
import { IssuePage, IssuesPage } from "./issues.tsx";
import { LogsPage } from "./logs.tsx";
import { ProposalPage, proposal, proposalIn } from "./proposals.tsx";
import { RefinePage } from "./refine.tsx";
import { RulesPage } from "./rules.tsx";
import { StewardPage, StewardsPage } from "./stewards.tsx";
import { type Answer, type Shown, View } from "./view.ts";
import { Signals, change, chat, chief, delivery, env, home, idea, ideas, issue, issues, pair, refinement, rules, steward, stewards } from "./hub.ts";
import { badge, opened } from "./push.tsx";
import { clean, deliveryIn, groups, ideaIn, issueIn, opens, pairingCode, refinementIn, stewardIn } from "./words.ts";

const root = document.getElementById("app")!;
const tree = createRoot(root);

let notice: string | undefined;
/** The version of the app that this page has loaded. */
const version = document.querySelector<HTMLMetaElement>("meta[name=version]")!.content;
let view: Pick<View<unknown>, "open" | "close" | "signal" | "ask"> | undefined;
let draw = () => {};
/** Each answer about issues is a question to GitHub, and no event tells of the chief, so these pages ask only at intervals. */
let signalled = true;
/** Another page was opened, and the focus is not on it yet. */
let moved = false;
const actions = new Actions(env, sessionStorage, change, () => draw(), () => view?.ask());

/** Makes the view of a page, which then gets the answers and the signals. While moves says so, it asks again after a second. */
function show<T extends { app: string }>(ask: (signal: AbortSignal) => Promise<Answer<T>>, page: (shown: Shown<T>) => ReactNode, title: (value: T) => string, moves?: (value: T) => boolean): void {
  view?.close();
  let shown: Shown<T> = { fresh: false };
  const turns = new WeakMap<T, number>();
  const inTurn = async (signal: AbortSignal) => {
    const turn = actions.turn();
    const answer = await ask(signal);
    // What is on the page stays while GitHub does not answer.
    if (answer.status === "refused" && answer.code === 502 && shown.value) throw new Error(answer.text);
    if (answer.status === "ok") turns.set(answer.value, turn);
    return answer;
  };
  const mine = new View<T>(inTurn, env, (next) => {
    if (view !== mine) return; // another page is open
    shown = next;
    // The Hub has another version of the app: this page is old. A Hub without the app has none.
    // It waits while the owner writes, or while the outcome of an action is not known.
    if (next.value?.app && next.value.app !== version && !actions.busy) location.reload();
    if (next.value) actions.answered(turns.get(next.value)!);
    if (next.refused && next.refused.code !== 404 && next.refused.code !== 502) signals.close();
    else if (next.fresh && !document.hidden) signals.open(); // also after a browser gave up on the stream
    if (next.value && next.fresh && moves?.(next.value)) mine.signal();
    draw();
  });
  view = mine;
  draw = () => {
    document.title = shown.value ? title(shown.value) : "Constellation";
    flushSync(() => tree.render(page(shown))); // the focus below needs what it draws
    // What had the focus went away with the page before. Without this a screen reader says nothing.
    if (moved && (shown.value || shown.refused)) {
      moved = false;
      if (document.activeElement === document.body) root.querySelector("h1")?.focus({ preventScroll: true });
    }
  };
}

function open(): void {
  const id = deliveryIn(location.hash);
  const one = issueIn(location.hash);
  const change = proposalIn(location.hash);
  const refined = refinementIn(location.hash);
  const talk = chatIn(location.hash);
  const keeper = stewardIn(location.hash);
  const thought = ideaIn(location.hash);
  document.body.className = talk === undefined ? "page" : "";
  signalled = !one && talk === undefined && location.hash !== "#issues" && location.hash !== "#chief" && location.hash !== "#logs";
  if (location.hash === "#logs") {
    // It reads its own stream, so it has no view and takes no signals.
    view?.close();
    view = undefined;
    draw = () => {
      document.title = "Hub log";
      flushSync(() => tree.render(<LogsPage key="logs" />)); // the focus below needs what it draws
      if (moved) {
        moved = false;
        if (document.activeElement === document.body) root.querySelector("h1")?.focus({ preventScroll: true });
      }
    };
  } else if (id) {
    show<Delivery>(
      (signal) => delivery(id, signal),
      (shown) => (
        <Frame key={id} shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }} missing="The Hub does not have this delivery">
          {(value, now) => <DeliveryPage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      ({ summary }) => `#${summary.issue} ${clean(summary.title)}`,
    );
  } else if (change) {
    show<ProjectProposalPage>(
      (signal) => proposal(change, signal),
      (shown) => (
        <Frame key={change} shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }} missing="This change does not wait any more: its client has replaced it or taken it back">
          {(value, now) => <ProposalPage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      (value) => `A change of ${value.proposal.project}`,
    );
  } else if (refined) {
    show<Refinement>(
      (signal) => refinement(refined, signal),
      (shown) => (
        <Frame key={refined} shown={shown} notice={notice} back={{ to: "#issues", text: "Open issues" }} missing="The Hub does not have this refinement">
          {(value, now) => <RefinePage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      (value) => `Refine #${value.number} ${clean(value.title)}`,
    );
  } else if (talk !== undefined) {
    let there = talk;
    show<Chat>(
      chat,
      (shown) => {
        // Without a name it is the conversation that works, or the newest, or a new one.
        const state = shown.value?.state;
        there ||= state ? (state.works ?? state.conversations[0]?.id ?? crypto.randomUUID()) : "";
        return <ChatPage shown={shown} id={there} notice={notice} actions={actions} ask={() => view?.ask()} />;
      },
      () => "Chief",
    );
  } else if (one) {
    show<Issue>(
      (signal) => issue(one.project, one.number, signal),
      (shown) => (
        <Frame key={location.hash} shown={shown} notice={notice} back={{ to: "#issues", text: "Open issues" }} missing="There is no such open issue">
          {(value, now) => <IssuePage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      (value) => `#${value.number} ${clean(value.title)}`,
    );
  } else if (location.hash === "#issues") {
    show<IssueList>(
      issues,
      (shown) => <Frame key="issues" shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }}>{(value, now) => <IssuesPage value={value} now={now} />}</Frame>,
      () => "Open issues",
    );
  } else if (location.hash === "#chief") {
    show<Chief>(
      chief,
      (shown) => (
        <Frame key="chief" shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }} missing="This Hub has no chief: its settings name no model for it">
          {(value, now) => <ChiefPage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      () => "Chief",
      (value) => value.turns.some(opens),
    );
  } else if (keeper) {
    show<StewardValue>(
      (signal) => steward(keeper, signal),
      (shown) => (
        <Frame key={location.hash} shown={shown} notice={notice} back={{ to: "#stewards", text: "Stewards" }} missing="The Hub does not have this steward">
          {(value, now) => <StewardPage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      (value) => `Steward ${value.steward.name}`,
    );
  } else if (thought) {
    show<IdeaValue>(
      (signal) => idea(thought, signal),
      (shown) => (
        <Frame key={location.hash} shown={shown} notice={notice} back={{ to: "#ideas", text: "Ideas" }} missing="The Hub does not have this idea">
          {(value, now) => <IdeaPage value={value} now={now} actions={actions} />}
        </Frame>
      ),
      (value) => clean(value.idea.title),
    );
  } else if (location.hash === "#ideas") {
    show<IdeaList>(
      ideas,
      (shown) => <Frame key="ideas" shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }} missing="This Hub runs no deliveries">{(value, now) => <IdeasPage value={value} now={now} />}</Frame>,
      () => "Ideas",
    );
  } else if (location.hash === "#stewards") {
    show<StewardList>(
      stewards,
      (shown) => <Frame key="stewards" shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }} missing="This Hub runs no deliveries">{(value, now) => <StewardsPage value={value} now={now} actions={actions} />}</Frame>,
      () => "Stewards",
    );
  } else if (location.hash === "#rules") {
    show<MergeRules>(
      rules,
      (shown) => <Frame key="rules" shown={shown} notice={notice} back={{ to: "#", text: "All deliveries" }}>{(value, now) => <RulesPage value={value} now={now} actions={actions} />}</Frame>,
      () => "Merge rules",
    );
  } else {
    show<Home>(
      home,
      (shown) => <Frame key="home" shown={shown} notice={notice}>{(value, now) => <HomePage value={value} now={now} actions={actions} />}</Frame>,
      (value) => {
        const waiting = groups(value).needsYou.length;
        badge(waiting); // as a notification sets it, which counts deliveries only
        const needs = waiting + (value.proposals?.length ?? 0) + (value.taps?.length ?? 0);
        return needs > 0 ? `(${needs}) Constellation` : "Constellation";
      },
    );
  }
  scrollTo(0, 0);
  draw();
}

const signals = new Signals(() => signalled && view?.signal(), () => signalled && view?.ask());

function front(): void {
  if (document.hidden) {
    signals.close();
    view?.close();
  } else {
    signals.open(); // before the first request, so that nothing falls between the two
    view?.open();
  }
}

// A link from hubd browser: trade its code for a session, and take the code out of the address.
let starts = 0;
/** The last pairing. The next one waits for it, so that the browser keeps the session of the newer link. */
let pairing: Promise<unknown> = Promise.resolve();

async function start(): Promise<void> {
  const mine = ++starts;
  const code = pairingCode(location.hash);
  if (code) history.replaceState(null, "", "/");
  notice = undefined;
  open();
  if (code) {
    signals.close();
    notice = "Pairing this browser.";
    draw();
    try {
      await pairing;
      if (mine !== starts) return; // another link, or another page, was opened since
      const asked = pair(code);
      pairing = asked.catch(() => {});
      const answer = await asked;
      if (mine !== starts) return view?.ask();
      notice = answer.status === "ok" ? `This browser is paired, as ${answer.value.name}.` : `Not paired: ${answer.text}`;
      if (answer.status === "ok") {
        const said = notice;
        setTimeout(() => {
          if (notice !== said) return;
          notice = undefined;
          draw();
        }, 10_000);
      }
    } catch {
      if (mine !== starts) return;
      notice = "The Hub did not answer, so this browser may not be paired. If it is not, make a new link with hubd browser.";
    }
  }
  front();
}

document.addEventListener("visibilitychange", front);
opened((to) => (location.hash = to));
window.addEventListener("online", () => view?.ask());
window.addEventListener("hashchange", () => {
  moved = true;
  void start();
});
void start();
actions.resume();
