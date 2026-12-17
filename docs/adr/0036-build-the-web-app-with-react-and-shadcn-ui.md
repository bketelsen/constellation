# 0036 — Build the web app with React and shadcn/ui

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The owner wants the chat interface of shadcn/ui for the new chief
  ([ADR-0035](0035-make-the-chief-a-claude-session-that-operates-constellation.md)).
- shadcn/ui gives the source of its components to a project, which then owns and changes it. The components are written for React and
  Tailwind CSS. Their documentation does not mention Preact.
- The web app is written with Preact and about 90 lines of CSS of our own, and esbuild builds it. `hubd` takes the files in. Its
  security policy allows scripts and styles only from the Hub itself, and nothing inline
  ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)).
- A trial on 2026-12-16 built a page with the message scroller, bubbles, traces of tool calls, code blocks and the input field, with React 19,
  esbuild and the command of Tailwind. It ran under the Hub's policy without a violation. The script had 320 kB, and 102 kB when it
  is compressed.

## Decision

- **The whole web app uses React,** and not only the chat. There is one way to write a page.
- **Components come from shadcn/ui** as source in `web/src/components/ui`, with the Base UI variant. A changed one stays ours, and a new version is
  taken by hand.
- **The style is Tailwind CSS,** with the colors of today as its variables, in light and dark. Pages that exist move to it one by one.
- **The build stays** esbuild, with the command of Tailwind beside it. There is no Vite and no server for pages.
- **The security policy stays as it is.** A component that needs an inline script or style is not used.

## Consequences

- The script that a phone loads grows from 25 kB to some 175 kB, compressed, with the chat and what shows its Markdown. The browser keeps it until the next release.
- More packages are part of what runs in a paired browser. Each is pinned in the lock file, and its install scripts do not run.
- The tests in a real browser stay as they are, because they look at what a page shows.

## Alternatives considered

- **Preact with its layer for React:** smaller. But the components use new parts of React, and each update of them would be a test of that layer.
- **React only for the chat page:** less to change now. But the app would have two libraries and two styles, and the cards are on both sides.
- **Our own chat components:** no new packages. But following a long answer on a phone without jumps is hard, and the owner asked for these.

## References

- Shapes: [Web app](../design/web-app.md), [Chief session](../design/chief-session.md), [Roadmap](../plans/roadmap.md#phase-5--the-chief)
- Builds on: [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0035](0035-make-the-chief-a-claude-session-that-operates-constellation.md)
