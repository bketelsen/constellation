// The chat with the chief. The Hub passes it between this page and the chief's service, so all that comes from there is
// shown as text (docs/design/chief-session.md).
import type { Chat, ChatEvent } from "@constellation/schema/api";
import { ArrowUpIcon, HistoryIcon, PlusIcon, SquareIcon, TerminalIcon } from "lucide-react";
import { type ReactNode, memo, useEffect, useLayoutEffect, useRef, useState } from "react";
import Markdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { Bubble, BubbleContent } from "@/components/ui/bubble";
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupTextarea } from "@/components/ui/input-group";
import { Message, MessageContent } from "@/components/ui/message";
import { MessageScroller, MessageScrollerButton, MessageScrollerContent, MessageScrollerItem, MessageScrollerProvider, MessageScrollerViewport, useMessageScroller } from "@/components/ui/message-scroller";
import { Trace, TraceCollapsible, TraceCollapsibleContent, TraceCollapsibleTrigger, TraceIcon, TraceLine, TraceTitle } from "@/components/ui/trace";
import type { Actions } from "./actions.ts";
import { clock } from "./card.tsx";
import { type Call, Conversation, type Item, about, shown as input } from "./chat.ts";
import { Refused } from "./frame.tsx";
import { change } from "./hub.ts";
import { Proposals } from "./proposals.tsx";
import { follow } from "./sse.ts";
import { Taps } from "./taps.tsx";
import type { Shown } from "./view.ts";
import { clean } from "./words.ts";

/** Words that the service may not have yet. */
interface Sent {
  id: string;
  text: string;
}

const resend = 5_000;
const patience = 15_000;

export function ChatPage({ shown, id, notice, actions, ask }: { shown: Shown<Chat>; id: string; notice: string | undefined; actions: Actions; ask: () => void }) {
  if (shown.refused) return <div className="page mx-auto max-w-[46rem] p-4"><Refused {...shown.refused} missing="This Hub has no service of the chief" Heading="h1" /></div>;
  const state = shown.value?.state;
  return (
    <div className="mx-auto flex h-dvh max-w-3xl flex-col pt-[env(safe-area-inset-top)] pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)]">
      <header className="flex items-center gap-1 border-b px-4">
        <h1 className="sr-only" tabIndex={-1}>Chief</h1>
        <nav className="mr-auto"><a href="#" className="inline-flex h-11 items-center text-sm font-semibold text-primary">← Constellation</a></nav>
        {state && <Model state={state} ask={ask} />}
        <Others state={state} id={id} />
        <a href={`#chat/${crypto.randomUUID()}`} aria-label="New conversation" title="New conversation" className={icon}><PlusIcon /></a>
      </header>
      <div role="status">
        {notice && <p className={note}>{notice}</p>}
        {!shown.fresh && <p className={note}>{shown.asked === undefined ? "Asking the Hub." : `Not connected to the chief. This is from ${clock(shown.asked)}.`}</p>}
        {state?.limit && state.limit.status !== "allowed" && <p className={note}>{limit(state.limit)}</p>}
      </div>
      {id && <Talk key={id} id={id} known={state?.conversations.some((c) => c.id === id) ?? false} elsewhere={state?.works !== undefined && state.works !== id ? state.works : undefined} ask={ask}>
        {shown.value && (shown.value.taps || shown.value.proposals) && (
          <div className="page waits">
            <Taps list={shown.value.taps ?? []} now={shown.fresh ? shown.value.at : undefined} actions={actions} />
            <Proposals list={shown.value.proposals ?? []} now={shown.fresh ? shown.value.at : undefined} />
          </div>
        )}
      </Talk>}
    </div>
  );
}

const icon = "inline-flex size-11 items-center justify-center rounded-md text-muted-foreground hover:bg-muted [&_svg]:size-5";
const note = "mx-4 mt-2 rounded-md border border-destructive bg-card px-3 py-2 text-sm";

function limit({ status, used, until }: NonNullable<Chat["state"]["limit"]>): string {
  const when = until ? ` It starts anew ${new Date(until).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })}.` : "";
  return status === "reached" ? `The limit of the plan is reached.${when}` : `${used === undefined ? "Most" : `${Math.round(used * 100)}%`} of the plan's limit is used.${when}`;
}

function Model({ state, ask }: { state: Chat["state"]; ask: () => void }) {
  const [wanted, setWanted] = useState<string>();
  const [wrong, setWrong] = useState(false);
  const now = wanted ?? state.model;
  const names = [...new Set(["opus", "sonnet", "haiku", now])];
  const set = async (model: string) => {
    setWanted(model);
    const answer = await change("/v1/chat/model", { model }, AbortSignal.timeout(patience)).catch(() => undefined);
    setWrong(!answer?.ok);
    setWanted(undefined);
    ask();
  };
  return (
    <select aria-label="Model" aria-invalid={wrong} title={wrong ? "The model was not changed" : "Model"} className="h-11 rounded-md bg-transparent px-2 text-sm text-muted-foreground capitalize aria-invalid:text-destructive" value={now} disabled={wanted !== undefined} onChange={(e) => void set(e.currentTarget.value)}>
      {names.map((name) => <option key={name} value={name}>{name}</option>)}
    </select>
  );
}

function Others({ state, id }: { state: Chat["state"] | undefined; id: string }) {
  const all = state?.conversations.filter((c) => c.id !== id) ?? [];
  const list = useRef<HTMLDetailsElement>(null);
  if (all.length === 0) return null;
  return (
    <details ref={list} className="relative" onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) e.currentTarget.open = false; }}>
      <summary aria-label="Other conversations" title="Other conversations" className={`${icon} cursor-pointer list-none [&::-webkit-details-marker]:hidden`}><HistoryIcon /></summary>
      <ul className="absolute right-0 z-10 max-h-[60dvh] w-[min(20rem,80vw)] overflow-y-auto rounded-lg border bg-card p-1 shadow-lg">
        {all.map((c) => (
          <li key={c.id}>
            <a href={`#chat/${c.id}`} className="block rounded-md px-3 py-2.5 text-sm hover:bg-muted">
              <span className="line-clamp-2">{clean(c.title) || "Without words"}</span>
              <span className="text-xs text-muted-foreground">{state!.works === c.id ? "works now" : new Date(c.at).toLocaleString([], { dateStyle: "medium", timeStyle: "short" })}</span>
            </a>
          </li>
        ))}
      </ul>
    </details>
  );
}

/** The children come after what was said: what waits for the owner. */
function Talk({ id, known, elsewhere, ask, children }: { id: string; known: boolean; elsewhere: string | undefined; ask: () => void; children: ReactNode }) {
  const [, draw] = useState(0);
  const again = () => draw((n) => n + 1);
  const conversation = useRef(new Conversation()).current;
  const [sent, setSent] = useState<Sent[]>(() => JSON.parse(sessionStorage.getItem(`chat:${id}`) ?? "[]"));
  const [problem, setProblem] = useState<string>();
  const [returned, setReturned] = useState(0); // how often words went back into the field
  const [trying, setTrying] = useState<string>(); // the message whose first try has failed
  const [sentOne, setSentOne] = useState(false);
  const begun = known || sentOne; // the service has the conversation
  // More words can come while the first ones are on their way, so a change begins with what is there then.
  const all = useRef(sent);
  const keep = (change: (now: Sent[]) => Sent[]) => {
    all.current = change(all.current);
    sessionStorage.setItem(`chat:${id}`, JSON.stringify(all.current));
    setSent(all.current);
  };

  useEffect(() => {
    if (!begun) return;
    let stop: AbortController | undefined;
    let drawing: ReturnType<typeof setTimeout> | undefined;
    const soon = () => (drawing ??= setTimeout(() => ((drawing = undefined), again()), 50)); // many words become one drawing
    const reader = {
      get last() { return conversation.last; },
      set last(_: string) {}, // the conversation has it
      event: (data: string) => {
        const event = JSON.parse(data) as ChatEvent;
        conversation.apply(event);
        if (event.kind === "message" || event.kind === "note" || event.kind === "turn" || (event.kind === "result" && conversation.asks(event.id))) ask();
        soon();
      },
      passing: (name: string, data: string) => {
        if (name === "draft") conversation.write(JSON.parse(data));
        soon();
      },
      reset: () => {}, // the service keeps each event
    };
    const front = () => {
      stop?.abort();
      stop = undefined;
      if (document.hidden) return;
      stop = new AbortController();
      void follow(`/v1/chat/${id}/events`, reader, stop.signal, {
        fetch: (path, init) => fetch(path, init), setTimer: (f, ms) => setTimeout(f, ms), clearTimer: (t) => clearTimeout(t as number),
      });
    };
    document.addEventListener("visibilitychange", front);
    front();
    return () => {
      document.removeEventListener("visibilitychange", front);
      stop?.abort();
      clearTimeout(drawing);
    };
  }, [id, begun]);

  // What was sent goes to the service in its order, and again until it says that it has it. It takes the same message once.
  const waiting = sent.filter((m) => !conversation.messages.has(m.id));
  const next = waiting[0];
  useEffect(() => {
    if (!next) return;
    const end = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const send = async () => {
      const response = await change(`/v1/chat/${id}/messages`, next, AbortSignal.any([end.signal, AbortSignal.timeout(patience)])).catch(() => undefined);
      if (end.signal.aborted) return;
      if (response?.ok) {
        conversation.messages.add(next.id);
        setProblem(undefined);
        setSentOne(true);
        keep((now) => now.filter((m) => m.id !== next.id));
        ask();
      } else if (response && response.status !== 500) {
        // It was not taken. The words go back to where they were written.
        setProblem((await response.text()).trim());
        sessionStorage.setItem(`chat-words:${id}`, [sessionStorage.getItem(`chat-words:${id}`) ?? "", ...all.current.filter((m) => !conversation.messages.has(m.id)).map((m) => m.text)].filter(Boolean).join("\n\n"));
        keep(() => []);
        setReturned((n) => n + 1);
      } else {
        setTrying(next.id);
        timer = setTimeout(() => void send(), resend);
      }
    };
    void send();
    return () => {
      end.abort();
      clearTimeout(timer);
    };
  }, [id, next?.id]);

  const empty = conversation.items.length === 0 && waiting.length === 0;
  return (
    <>
      <MessageScrollerProvider defaultScrollPosition="end" autoScroll>
        <ToEnd sent={sent.length} />
        <MessageScroller className="flex-1">
          <MessageScrollerViewport>
            <MessageScrollerContent className="p-4" role="log" aria-label="Conversation">
              {empty && <p className="m-auto max-w-sm text-center text-sm text-muted-foreground">Ask how the work goes, or say what to do. The chief has a shell on the Hub&apos;s machine and goes on when you close this page.</p>}
              {conversation.items.map((item) => <MessageScrollerItem key={item.key}><Part item={item} calls={item.kind === "calls" ? item.calls.length + item.calls.filter((c) => c.result).length : 0} works={conversation.works} /></MessageScrollerItem>)}
              {conversation.draft && <MessageScrollerItem key="draft"><Words text={conversation.draft} /></MessageScrollerItem>}
              {waiting.map((m) => <MessageScrollerItem key={m.id}><Mine text={m.text} waits /></MessageScrollerItem>)}
              {children && <MessageScrollerItem key="waits"><div className="max-h-[40dvh] overflow-y-auto">{children}</div></MessageScrollerItem>}
              {conversation.works && !conversation.draft && <MessageScrollerItem key="works"><TraceLine status="running" role="status"><TraceTitle>Works</TraceTitle></TraceLine></MessageScrollerItem>}
            </MessageScrollerContent>
          </MessageScrollerViewport>
          <MessageScrollerButton size="icon-lg" className="size-11" />
        </MessageScroller>
      </MessageScrollerProvider>
      <div className="px-3 pb-[max(.75rem,env(safe-area-inset-bottom))]">
        {problem && <p role="alert" className={`${note} mx-0 mb-2`}>{clean(problem)}</p>}
        {next && trying === next.id && <p role="status" className={`${note} mx-0 mb-2`}>Not sent yet. Trying again.</p>}
        {elsewhere && <p className="mb-2 text-sm text-muted-foreground">The chief works in <a className="inline-flex min-h-11 items-center text-primary underline" href={`#chat/${elsewhere}`}>another conversation</a>.</p>}
        <Field id={id} works={conversation.works} returned={returned} send={(text) => keep((now) => [...now, { id: crypto.randomUUID(), text }])} />
      </div>
    </>
  );
}

/** A message of the owner brings the view to the end, which the scroller then follows while the answer grows. */
function ToEnd({ sent }: { sent: number }) {
  const { scrollToEnd } = useMessageScroller();
  const before = useRef(sent);
  useLayoutEffect(() => {
    if (sent > before.current) scrollToEnd();
    before.current = sent;
  }, [sent]);
  return null;
}

function Field({ id, works, returned, send }: { id: string; works: boolean; returned: number; send: (text: string) => void }) {
  const place = `chat-words:${id}`;
  const [text, setText] = useState(() => sessionStorage.getItem(place) ?? "");
  const [stopping, setStopping] = useState(false);
  const field = useRef<HTMLTextAreaElement>(null);
  const write = (words: string) => {
    sessionStorage.setItem(place, words); // a page that loads itself again has them
    setText(words);
  };
  useEffect(() => setText(sessionStorage.getItem(place) ?? ""), [returned]);
  useEffect(() => { if (!works) setStopping(false); }, [works]);
  useLayoutEffect(() => {
    const f = field.current!;
    f.style.height = "auto";
    f.style.height = `${f.scrollHeight}px`;
  }, [text]);
  const go = () => {
    if (text.trim() === "") return;
    send(text.trim());
    write("");
    field.current?.focus();
  };
  const stop = async () => {
    setStopping(true);
    const answer = await change(`/v1/chat/${id}/stop`, {}, AbortSignal.timeout(patience)).catch(() => undefined);
    if (!answer?.ok) setStopping(false);
  };
  return (
    <InputGroup className="bg-card">
      <InputGroupTextarea ref={field} value={text} maxLength={100_000} rows={1} className="max-h-[40dvh] min-h-0 overflow-y-auto" aria-label="Message to the chief" placeholder="Ask, or say what to do"
        onChange={(e) => write(e.currentTarget.value)}
        onKeyDown={(e) => {
          // On a phone, the key makes a new line.
          if (e.key !== "Enter" || e.shiftKey || e.nativeEvent.isComposing || !matchMedia("(pointer: fine)").matches) return;
          e.preventDefault();
          go();
        }} />
      <InputGroupAddon align="block-end" className="justify-end">
        {works && <InputGroupButton size="sm" className="h-11 px-3" variant="outline" disabled={stopping} onClick={() => void stop()}><SquareIcon />{stopping ? "Stopping" : "Stop"}</InputGroupButton>}
        <InputGroupButton size="icon-sm" className="size-11" variant="default" aria-label="Send" disabled={text.trim() === ""} onClick={go}><ArrowUpIcon className="size-5" /></InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  );
}

const Mine = ({ text, waits }: { text: string; waits?: boolean }) => (
  <Message align="end"><MessageContent><Bubble align="end"><BubbleContent className="whitespace-pre-wrap">{clean(text)}{waits && <span className="block text-xs">Not sent yet</span>}</BubbleContent></Bubble></MessageContent></Message>
);

const ends = { stopped: "You stopped it", interrupted: "The service of the chief ended in the middle", failed: "It failed" };

/** An item changes only while it is the newest one, and when one of its calls returns. */
const Part = memo(function Part({ item, works }: { item: Item; /** It grows with each call and each result. */ calls: number; works: boolean }) {
  if (item.kind === "message") return <Mine text={item.text} />;
  if (item.kind === "text") return <Words text={item.text} />;
  if (item.kind === "note") return <p className="text-sm text-muted-foreground">{clean(item.text)}</p>;
  if (item.kind === "end") return <p className={item.outcome === "failed" ? "text-sm text-destructive" : "text-sm text-muted-foreground"}>{ends[item.outcome]}{item.outcome === "failed" && item.text ? `: ${clean(item.text)}` : "."}</p>;
  return <Trace>{item.calls.map((c) => <Step key={c.id} call={c} works={works} />)}</Trace>;
});

function Step({ call, works }: { call: Call; works: boolean }) {
  const { result } = call;
  return (
    <TraceCollapsible>
      <TraceCollapsibleTrigger className="min-h-11 sm:min-h-0">
        <TraceLine status={result?.failed ? "error" : result || !works ? undefined : "running"}><TraceIcon><TerminalIcon /></TraceIcon><TraceTitle>{clean(about(call))}</TraceTitle></TraceLine>
      </TraceCollapsibleTrigger>
      <TraceCollapsibleContent>
        <pre className={code}>{clean(input(call))}</pre>
        {result && result.text !== "" && <pre className={code}>{clean(result.text)}</pre>}
        {result?.cut && <p className="text-xs">The rest is not kept.</p>}
      </TraceCollapsibleContent>
    </TraceCollapsible>
  );
}

const code = "my-2 max-h-80 overflow-auto rounded-md border bg-card p-2.5 font-mono text-xs whitespace-pre-wrap";

/** Only addresses of the web and pages of this app become links, and nothing is loaded. */
const components: Components = {
  a: ({ href, children }) => (href?.startsWith("#") ? <a href={href}>{children}</a> : href && /^https?:\/\//.test(href) ? <a href={href} target="_blank" rel="noreferrer">{children}</a> : <>{children}</>),
  img: ({ alt }) => <>{alt}</>,
  pre: ({ children }) => <pre className={code}>{children}</pre>,
  table: ({ children }) => <div className="overflow-x-auto"><table>{children}</table></div>,
};

const Words = memo(function Words({ text }: { text: string }) {
  return (
    <div className="prose-chat min-w-0 text-[.95rem] leading-relaxed">
      <Markdown remarkPlugins={[remarkGfm]} components={components} urlTransform={(url) => url}>{clean(text)}</Markdown>
    </div>
  );
});
