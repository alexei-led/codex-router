# Architecture

How codex-router is built and how one request moves through it. This page is for contributors, and for users who want to know what runs on their machine. For install and daily use, see the [user guide](user-guide.md). For every config field, see the [configuration reference](configuration.md).

Terms such as tier, activity, route, pin and compatibility group are defined in [Concepts](user-guide.md#concepts). The Codex behavior this design relies on was measured in the [research notes](archive/research.md).

## Overview

One `codex-router` process runs per Codex TUI, and each main thread in it is a session (`/new` starts the next one). The process holds the proxy and the routing engine, starts a private Codex app-server, and runs the normal Codex TUI against that app-server. Any number of them can run at once, in any repo and under any Codex home. Each lists itself in a shared registry, so one panel shows them all (see [Sessions and the registry](#sessions-and-the-registry)).

The other mode routes a whole Codex home, so plain `codex` works: `codex-router setup` installs an edge and a brain for that home as launchd or systemd services. Both modes share the engine, the registry and the control protocol, and one panel shows both. See [A whole home: edge and brain](#a-whole-home-edge-and-brain).

```mermaid
flowchart LR
  tui["Codex TUI<br/>codex --remote"]:::codex
  srv["private app-server<br/>unix socket"]:::codex
  proxy["proxy<br/>127.0.0.1"]:::core
  engine["route engine<br/>policy, facts, cost"]:::core
  cls["classifier client"]:::core
  app["app-server client"]:::core
  ctl["control server<br/>0600 socket"]:::core
  up["chatgpt.com"]:::ext
  llm["classifier endpoint"]:::ext
  panel["codex-router tui"]:::tool
  hook["codex-router hook"]:::tool

  tui <-->|"thread settings"| srv
  srv -->|"model requests"| proxy
  proxy -->|"original or<br/>rewritten"| up
  proxy <-->|"decide, observe"| engine
  engine --> cls
  cls -->|"prompt, dialogue"| llm
  engine --> app
  app <-->|"settings, /model picks"| srv
  engine --> ctl
  ctl <-->|"snapshots, commands"| panel
  ctl -->|"snapshot"| hook

  classDef core fill:#ecfdf5,stroke:#059669,color:#064e3b
  classDef codex fill:#f1f5f9,stroke:#64748b,color:#0f172a
  classDef ext fill:#eef2ff,stroke:#6366f1,color:#1e1b4b
  classDef tool fill:#fff7ed,stroke:#ea580c,color:#431407
```

Green boxes run inside the `codex-router` process. Grey boxes are Codex. Blue boxes are remote services. Orange boxes are separate `codex-router` commands that attach through the control socket.

What crosses each boundary:

- **Codex to proxy.** Model requests (`POST /v1/responses`) on `127.0.0.1`. The provider is `router` with `requires_openai_auth`, so Codex adds its own ChatGPT auth. A session token header proves the caller is the private app-server (see [Security](#security)).
- **Proxy to chatgpt.com.** The request with `model` and `reasoning.effort` possibly changed, and the SSE stream back.
- **Engine to classifier.** The clipped prompt, recent dialogue, optional bounded goal anchor and fixed classification questions. The System One adapter also sends tier routes. No Codex headers or credentials. See [payload and privacy](configuration.md#classifier-data-and-privacy).
- **App-server client to app-server.** `thread/settings/update` writes (the footer value) and `thread/settings/updated` notifications (including `/model` picks).
- **Control socket to panel, hook and `ctl`.** Session lists and the subscribed session's snapshots out, and commands in: pin and unpin for one session, pause and resume for one session or the whole home, and a routing mode for one session. See [Control protocol](#control-protocol).

## Sessions and the registry

```mermaid
flowchart LR
  subgraph personal["home default: ~/.codex"]
    r1["codex-router<br/>api · main"]:::core
    r2["codex-router<br/>api · feat/auth"]:::core
  end
  subgraph work["home work: ~/.codex-work, set up"]
    b1["brain<br/>serves every session of the home"]:::core
  end
  reg[("registry<br/>one entry per router")]:::store
  panel["codex-router tui"]:::tool
  hook["codex-router hook"]:::tool

  r1 -->|"entry"| reg
  r2 -->|"entry"| reg
  b1 -->|"entry, kind=brain"| reg
  panel -->|"list every 1 s"| reg
  panel <-->|"control socket<br/>of each endpoint"| r1
  panel <--> r2
  panel <--> b1
  hook -.->|"entries of its own home"| reg

  classDef core fill:#ecfdf5,stroke:#059669,color:#064e3b
  classDef tool fill:#fff7ed,stroke:#ea580c,color:#431407
  classDef store fill:#f1f5f9,stroke:#64748b,color:#0f172a
```

- **Home.** A Codex home is the `CODEX_HOME` directory, default `~/.codex`. Its id is the first 12 hex characters of the sha256 of its canonical path (symlinks resolved), so it is stable with no setup. Its name is display only: `.codex` is `default`, `.codex-<x>` is `<x>`, any other home is its directory name.
- **Session.** One Codex main thread. Its id is `<home id>/<thread id>`, because a thread id alone may repeat across homes. `/new` in Codex starts a new thread, so a new session. The label `home · repo · branch` comes from the `.git` of the router's working directory, read without running git. It is display only; colliding labels get four hex characters derived from the id.
- **Sessions list.** An engine lists each thread that has had a user step, most recently active first. A thread with no user step or reply for 10 minutes leaves the list, unless it is the engine's most recent thread. Every number in a list entry comes from that thread's own tallies.
- **Registry.** `$XDG_STATE_HOME/codex-router/registry`, else `~/.local/state/codex-router/registry`. One JSON file per endpoint: endpoint id, kind (`session` for a launcher, `brain` for a home's brain), protocol version, pid, start time, home (id, path, name) and control socket path. The launcher writes its entry once its control socket is up, and removes it first on every exit path, so panels stop listing it before the socket closes. A registry that cannot be written does not stop the session: it routes and prints one line that the panel will not list it.
- **Readers.** An entry is only a hint. A reader dials the socket and checks that the `hello` names the same endpoint id and home, else it ignores the endpoint. The panel, `codex-router sessions` and `ctl` remove an entry only after a failed dial, when the socket does not answer and the pid is gone. The hook never removes entries.

The panel keeps one connection per live endpoint and merges their lists. Homes are sorted by name, sessions most recently active first. It subscribes only the focused session's endpoint to that session. Home commands (`P`, `c`) go to every endpoint of the focused home, and each endpoint applies them to its own threads. When an endpoint's connection drops, its sessions show `disconnected` for 10 s and are then dropped. The panel redials while the entry remains.

The hook uses `CODEX_ROUTER_CONTROL` when the launcher set it. Otherwise it resolves its own home from `CODEX_HOME`, dials that home's entries in parallel, and takes the first endpoint whose `hello` matches its entry and whose first list has the hook's thread. The whole lookup fits in the hook's 200 ms budget.

## Control protocol

The control socket speaks JSON lines, protocol version 2. The panel, the hook, `codex-router sessions` and `ctl` all use it. The names in a payload are the contract, and `internal/control` holds them.

```mermaid
sequenceDiagram
  participant C as panel or hook
  participant S as router control socket
  C->>S: hello {protocol: 2}
  S-->>C: hello {endpoint_id, kind, home, label?}
  S-->>C: sessions {seq, items}
  C->>S: subscribe {session, id}
  S-->>C: snapshot {session, snapshot}
  S-->>C: ack {id}
  C->>S: pause {session, scope, id}
  S-->>C: ack {id}
  S-->>C: snapshot, and sessions when the list changed
```

- **Handshake.** The client's first line must be `hello` with a known protocol version. Anything else gets an `error` line and the connection closes. The server's `hello` may carry a `label`: a launcher's working directory as `home · repo · branch`, so the panel can name a router before its first session. A brain leaves it out.
- **Sessions.** The server pushes the list after the handshake and then whenever it changed, coalesced, with a `seq` that moves on each change.
- **Subscribe.** Each connection follows at most one session; an empty `session` means the list only. A later `subscribe` replaces the earlier one. The `snapshot` op re-sends the current snapshot.
- **Commands.** Each carries a client-chosen `id`, and the `ack` or `error` carries the same `id`, so a client can have several commands in flight. The `scope` depends on the op:

  - `pin` and `unpin`: one `session`, never the home.
  - `pause` and `resume`: `session` or `home`. With no `scope`, a command that names a `session` acts on it, and one that does not acts on the home.
  - `mode`: one `session`, never the home. `mode` is `cost`, `balanced`, `quality`, or `default` to drop the session's mode.
  - `engine` and `effort`: one session. Select a route engine or queue a supported effort step for the next turn. Both commands require a v0.15.0 engine. The optional fields and acknowledgments use protocol 2.

  A session of another home is refused. The last write wins.

- **Wire names.** A payload's names are the protocol, not the Go field names behind them, so every type a reply or a snapshot carries spells its JSON names out: the snapshot and its decision, the policy's estimate, the classifier's health, the catalog's group. `internal/control` owns those spellings. Fixtures written by hand in `testdata/protocol-v2/` are compared byte for byte in both directions, so renaming a field fails a test in that package instead of reaching a client. Protocol 2 keeps them: a reader ignores names it does not know, a name is left out only where it always was (the optional envelope members, a session row's optional ones), and a nil pointer, slice or map goes out as `null` rather than disappearing.
- **Support fragments.** A decision carries its evidence line twice. `Support` is the single line, and `SupportParts` the same words as separate fragments, so a panel can punctuate and wrap them itself. `SupportParts` is optional inside protocol 2: an engine older than it sends `Support` alone, and a reader then shows that whole and never splits it, because a classifier's own label can hold the separator. The engine spells `Support` from the fragments, so the two cannot disagree, and leaves `SupportParts` out when there is no evidence.

- **Routing mode fields.** `RoutingMode` and `RoutingModeSource` on a snapshot, a decision and a session row (`routing_mode`, `routing_mode_source`), and `ProjectError` on a snapshot, are additive inside protocol 2, as `SupportParts` is: an engine older than v0.9.0 sends none of them, and the panel then shows `—` for the mode. An older engine answers the `mode` op with an `error`.

## One turn

A turn is one user prompt. It can send many requests, which this page calls steps. The classifier runs on the first step only.

```mermaid
sequenceDiagram
  autonumber
  participant T as Codex TUI
  participant S as app-server
  participant P as proxy
  participant E as route engine
  participant C as classifier
  participant U as chatgpt.com

  T->>S: user prompt
  S->>P: POST /v1/responses
  P->>E: decide (under a deadline)
  E->>C: prompt + recent dialogue
  C-->>E: tier and activity probabilities
  Note over E: policy votes and bars,<br/>compatibility and context-fit guards
  E-->>P: model + effort, or none
  E-)S: thread/settings/update (queued)
  S-->>T: settings updated: footer repaints
  P->>U: request, model + effort rewritten
  U-->>P: SSE stream
  P-->>S: stream copied, chunk by chunk
  P->>E: observe usage
```

Notes on the steps:

- **Step 3, deadline.** The proxy gives the engine the classifier timeout plus 200 ms. A late answer is ignored and the original request goes out.
- **Step 4, classifier.** Only the first step of a turn asks, and not when the turn is pinned. Later steps reuse the turn's route, except for the cases in [Routing decisions](#routing-decisions).
- **Step 7, footer.** The engine queues the write when it decides, before the request goes upstream, so the footer repaints while the step runs. Writes for one thread keep their order. If a write fails, routing continues and the panel shows `footer not synced`.
- **Step 9, rewrite.** The proxy buffers the body and changes only `model` and `reasoning.effort`. Every other byte is the original.
- **Step 12, usage.** A tee on the stream reads `response.completed` before Codex can send its next step.

Requests whose metadata proves they cannot be routed (including compaction and side-thread requests) skip request-body parsing and are forwarded byte-for-byte; with no Decider, all request bodies also skip parsing. When a Decider supports passthrough notification, the proxy signals it before forwarding, and the edge-brain link orders that signal before the response's usage observation so the response cannot count against a pending routed decision.

The engine also reviews a running turn in the background every `reviewEveryRequests` requests. It applies the answer at the next step.

## Routing decisions

Table runs the existing tier and mode policy. Shadow computes an Auto proposal from the same advice and publishes the comparison while dispatching Table's result. Auto can use the proposal for dispatch. It keeps the existing compatibility, fit, pin, manual and failure gates. Routine upgrades can advance through supported efforts on the incumbent model. Model changes on eligible short verification and reporting phases can use an estimated cost of going away for one step and returning.

The engine decides per thread. A decision is a tier, optionally an activity, and the route (model and effort) they map to. The first diagram shows the order of the checks. The second shows how the policy turns a classifier answer into a tier.

### From request to route

```mermaid
flowchart TD
  req(["request arrives"]):::stay --> user{"user step?"}
  user -->|no| p1["pass through"]:::stay
  user -->|yes| off{"paused, manual hold,<br/>or model not in catalog?"}
  off -->|yes| p2["pass through"]:::stay
  off -->|no| first{"first step<br/>of the turn?"}
  first -->|yes| pinned{"pinned?"}
  pinned -->|yes| pin["pinned tier<br/>(no classifier)"]
  pinned -->|no| ask["ask classifier"]
  ask -->|"pause or failure without a fit or effort override"| p3["pass through"]:::stay
  ask -->|answer| pol["policy:<br/>votes and bars"]
  first -->|no| later["keep the turn route, unless<br/>a review, an escalation or<br/>tool calls move it up"]
  pin --> guard{"route in the compatibility<br/>group, and thread fits?"}
  pol --> guard
  later --> guard
  guard -->|yes| rw["rewrite model + effort"]:::core
  guard -->|"no"| keep["a stronger tier that fits,<br/>else the weakest that fits,<br/>else Codex's model"]:::stay

  classDef core fill:#ecfdf5,stroke:#059669,color:#064e3b
  classDef stay fill:#f1f5f9,stroke:#64748b,color:#0f172a
```

Grey boxes leave the request as Codex sent it, or keep Codex's model. A retried request has the same fingerprint as the first try, so it gets the same decision with no new classifier call.

The list below adds what the diagram leaves out.

- **Which requests.** Only user steps are routed: turn metadata with `request_kind = "turn"`, a `turn_id`, `thread_source = "user"` (or none), and no `x-openai-subagent` header. Compaction, subagent steps and Codex's side threads (thread title, guardian review, memory) pass through, and side threads never show up as sessions.
- **Overrides.** A panel pin decides the next turn and is then used up. Pause sends every request unchanged. A `/model` pick (a settings value the router did not write) sets the manual hold for that thread until resume. When the router was not subscribed to the thread and got no notification, it sees the pick in the turn's first request or in the route `thread/resume` reports.
- **Moving up a tier on later steps.** Tool calls that show code or docs work can move a turn up to a stronger activity route without a classifier answer. Command use alone does not establish an ops goal or phase.
- **Escalation.** The same tool failure twice, with an edit in between, moves to a stronger tier without the classifier. At logical high in cost mode it can instead escape to the validated, strictly stronger balanced-high physical model. It holds for `escalationHoldTurns` turns. A signature is consumed once; repeated copies cannot renew the hold. Physical recovery is cleared by steering to a new task, mode or account changes, pause/manual intent, a pinned turn, history rewind, or engine restart. Returning to the cheaper pair still uses the full continuation/dwell/passed-check gates. Tool results come from plain tool calls and from code-mode JavaScript cells. For cells, the exit status counts only when the script printed it.
- **Compatibility group.** A route is used only inside the compatibility group of the model Codex sent (`comp_hash`, Responses Lite, tool mode). A missing model or compatibility hash is unknown, not evidence of equality. A mid-thread switch across unequal or unknown groups fails.
- **Context fit.** A model switch requires the estimated thread size to be at most `contextFill` of the target's usable catalog window. A supported effort-only change keeps Codex's current model and its context policy, so it does not require a smaller window. If the chosen model does not fit, the engine tries stronger tiers, then the weakest tier that fits, else keeps the original request. The first request uses the full-body byte estimate. After a successful correlated reply, an unchanged input prefix uses its measured total tokens plus a rounded-up byte estimate of appended items. The estimate is never below the latest observed usage. This conservatively counts some previous output twice; it does not charge the whole serialized history again. Changed instructions, tools, opaque input, compaction, account changes or an unmatched response prevent reuse. Prefix hashes include unknown fields without retaining another copy of their text. The guard has not been tested live on a thread above about 220k tokens.

Each proxy request gets an internal correlation ID, carried across the edge/brain link and its usage observation. A late response cannot measure a newer request. Older links without this ID keep the full-body estimate. Retry fingerprints include the entire request content, so a same-length edit is not mistaken for a retry. Decision logs record the estimate source and token count, request bytes, proposed model/effort and candidate window; they contain no request text.

The usable window includes Codex's [configured context override](configuration.md#model_context_window) when present. The prefix comparison ignores Codex's per-turn `client_metadata`.

### From classifier answer to tier

```mermaid
flowchart TD
  ans(["classifier answer"]):::stay --> esc{"same tool failure twice,<br/>edit in between?"}
  esc -->|yes| e1["escalate one tier<br/>and hold"]:::up
  esc -->|no| hold{"inside an<br/>escalation hold?"}
  hold -->|yes| s1["stay"]:::stay
  hold -->|no| cmp{"answer vs<br/>running tier"}
  cmp -->|same| s2["stay"]:::stay
  cmp -->|higher| jump{"jump of 2+ tiers and<br/>mass ≥ jumpConfidence?"}
  jump -->|yes| u1["move up"]:::up
  jump -->|no| upbar{"enough votes and<br/>mass ≥ upgrade bar?"}
  upbar -->|yes| u2["move up"]:::up
  upbar -->|no| s3["stay, pending"]:::stay
  cmp -->|lower| dbar{"enough votes and<br/>mass ≥ downgrade bar?"}
  dbar -->|no| s4["stay, pending"]:::stay
  dbar -->|yes| same{"same task, and dwell or<br/>passed check missing?"}
  same -->|yes| s5["stay, held"]:::stay
  same -->|no| d1["move down"]:::down

  classDef up fill:#fef3c7,stroke:#d97706,color:#451a03
  classDef down fill:#e0f2fe,stroke:#0284c7,color:#082f49
  classDef stay fill:#f1f5f9,stroke:#64748b,color:#0f172a
```

Amber boxes move up, blue moves down, grey stays. The input is the classifier's probability for each tier.

- **Mass.** For a move up, mass is the probability above the running tier. For a move down, it is the probability at or below the target tier.
- **Votes.** A vote is one classifier answer. A move up needs `upgradeVotes` answers in a row above the running tier. A move down needs `downgradeVotes` answers at or below the target. Before the first measured reply there is no cache to protect, so one vote is enough.
- **Bars.** Each bar is a base plus a cost term: `base + slope × tax / (tax + pivot)`. The tax is the number of uncached tokens that the switch would write. The cost comes from a per-thread cache ledger, because Codex's prompt cache is per model. A switch to a model with a cold cache writes the whole prefix again. Fields: `upgradeBase`, `upgradeSlope`, `downgradeMass`, `downgradeSlope`, and the pivots.
- **Same task.** A prompt counts as the same task when the classifier scores it as a continuation (`continuationMass`), or when the answer comes from a review inside a turn. A move down on the same task also waits `minDwellRequests` requests and needs a passed test, build or lint since the last switch. That avoids dropping to a light model halfway through a fix.
- **Goal continuity.** The engine keeps a user-prompt anchor bounded by `context.maxTextChars`, independently of recent dialogue. Only a positively scored continuation retains it across user turns. A confidently new task with an accepted goal seeds or replaces it. An empty anchor is not evidence of a new task. Missing or ambiguous continuity clears it, as does an uncertain new goal. Cancellation, history replacement, account changes and unclassified/pinned turns also clear it. Prefix identity does not depend on reported token usage. New threads and engine restarts start empty. Background reviews never rewrite the anchor. It is not included in persisted intent.
- **Activity and phase.** The `activity` classifier answer describes the durable task goal. System One and OpenAI Decisions also ask for a phase: `produce`, `reason`, `verify`, `execute`, `report`, or `uncertain`. Accepted verify/execute can target bounded ops. An ops goal with accepted reason targets the same-tier debug preference; produce targets code. Ops with report or weak/missing/unknown phase keeps a continuation's eligible activity or the generic fresh-task baseline. No phase rewrites the durable goal or bypasses switching gates. See the [phase preference table](configuration.md#routes-and-activities). Ollama does not answer phase. The same existing checks apply to the resulting switch inside a tier. Phase judges an explicit `currentStep`: the latest assistant text after the current user request, otherwise that user request. Prior dialogue remains reference context, including proposals that a current short approval accepts. It is never substituted as current-loop progress. An asynchronous review's phase expires when its input snapshot changes, so newer work cannot inherit a stale bounded phase.
- **Routing modes** replace some of these thresholds per session. The values are in the [configuration reference](configuration.md#mode-and-modes).

### Routing mode

A routing mode (`cost`, `balanced`, `quality`) moves the route a tier aims at. It changes neither the classifier's input nor its answer, and the policy above still picks the tier.

- **Default preferences.** `config.Preferred` owns the Luna/Terra/Sol matrix in the [configuration reference](configuration.md#mode-and-modes). It applies only to the exact shipped generic ladder and activity cells not explicitly declared. Activity preferences do not live in `Default.Activities`, so custom model/effort declarations cannot inherit them. `activities: null` disables activity preferences, not generic mode preferences. This is derived policy, not capability metadata.
- **Immutable request plan.** Before asking the classifier, the engine resolves every mode/tier/activity cell against one catalog snapshot. A configured `modes.cost` or `modes.quality` partial route overlay wins for its cell; otherwise the shipped default preference or custom generic transform applies. Model, effort, compatibility and usable context are checked. An ineligible preference can use an eligible generic-transform fallback, else the eligible balanced pair for that same cell, before searching other tiers. Balanced activity preferences and explicit mode targets still use the normal activity, vote, cache, dwell, hold and eligibility gates. No network retry or provider failover occurs. The classifier sees eligible effective generic pairs. Selection, generation rewrite and continuation use that same plan. Decisions report a differing `Preferred` pair and why it was unavailable; snapshots and diagnostics use the same resolver. A mode change while classification runs fences the old answer and cancels pending reviews. Config changes restart the engine; no learned recovery is persisted.
- **Custom transform.** `target` in `internal/route/mode.go` is one pure function of the config, the mode, the tier, the activity, the effort Codex sent and the catalog's efforts per model. It always starts from the configured route `P(T)`, never from a route already moved, so repeated steps do not compound. `cost` takes `P(T-1)` (not below `low`) when its model has a lower input price, else one effort step down. `quality` takes one effort step up, else `P(T+1)` unless it orders below `P(T)`. `micro`, `balanced` and a pinned turn keep `P(T)`. Only a configured effort on the `low`–`xhigh` ladder has an effort lever. An empty one follows the request, which carries the router's last write, so stepping it would compound. Cost uses the model lever first because input and cache tokens dominate an agent turn's price; quality uses the effort lever first because it keeps the model and its cache.
- **Route in use.** A thread remembers the actual physical model/effort sent after eligibility resolution, plus its logical tier, activity and selection mode. It does not reconstruct the incumbent from a new mode or a refused preference. Same-turn continuations keep that physical pair unless an existing review, escalation or observed-activity gate moves it. Accepted ops reasoning/code intent is retained separately in memory when inherited-floor protection keeps the physical ops cell, so later context fitting still resolves engineering preferences at each tier. A refused proposal restores the incumbent's intent as well as its physical route. Intent fences clear this projection; it is never persisted.
- **Pair gate.** When the policy keeps the tier but a mode aimed the target or the route in use off its configured route, the move is gated like a tier switch (`policy.Lateral`), a switch back to `balanced` included. During an escalation hold only a stronger target moves. A move inside the tier that comes from an activity, not the mode, keeps the activity rule. Mode and activity gates share declared generic model-tier and same-model effort order; prices cannot reverse capability edges. Activity-only models without a declared generic rank remain unordered. A move inside a turn on observed tool calls aims with the mode the running route was chosen under, so a mode switched mid-turn waits for the next gate. When the gate below says stay, `P(T)` still moves by the activity rule if it lies on the mode's side: up in `quality`, down in `cost`. So `quality` never runs weaker than `balanced` would, and `cost` never stronger. Nothing else moves before the gate. During physical recovery the cheaper balanced fallback cannot bypass the full down gate. The decision matrix in [evaluation](evaluation.md#decision-matrix) checks both.

```mermaid
flowchart TD
  kept(["policy kept tier T"]):::stay --> same{"target equals<br/>route in use?"}
  same -->|yes| s0["stay"]:::stay
  same -->|no| mode{"target and route in use<br/>both configured routes?"}
  mode -->|yes| act["activity rule<br/>(as before modes)"]
  mode -->|no| adv{"tier answer for T?"}
  adv -->|"no answer or uncertain"| s1["stay"]:::stay
  adv -->|yes| dir{"target cheaper?"}
  dir -->|yes| dbar{"votes ≤ T and mass ≤ T<br/>reach the downgrade bar?"}
  dbar -->|no| s2["stay, mode-pending"]:::stay
  dbar -->|yes| task{"same task, and dwell or<br/>passed check missing?"}
  task -->|yes| s3["stay, held"]:::stay
  task -->|no| d1["move: reason mode"]:::down
  dir -->|"no: stronger or unordered"| ubar{"votes ≥ T and mass ≥ T<br/>reach the upgrade bar?"}
  ubar -->|no| s4["stay, mode-pending"]:::stay
  ubar -->|yes| u1["move: reason mode"]:::up

  classDef up fill:#fef3c7,stroke:#d97706,color:#451a03
  classDef down fill:#e0f2fe,stroke:#0284c7,color:#082f49
  classDef stay fill:#f1f5f9,stroke:#64748b,color:#0f172a
```

- **Where a mode comes from.** At each turn's first step: the session's mode (`OpMode`), else the mode the thread's project file sets, else the config's `mode`, else `balanced`. The project file is `.codex/router.json`, found from the thread's cwd up to the repository root; the brain knows each thread's cwd from the app-server, a launcher uses its own cwd. An invalid file is ignored and shown as a WORTH A LOOK finding. The step's policy is `policy` with the mode's patch on top.
- **Session mode store.** `internal/modestore` keeps one file per thread, `<state>/codex-router/modes/<home id>/<thread id>.json`, written atomically. The engine loads it when it first sees a thread and saves it after a `mode` command, so the mode survives a launcher or brain restart and a Codex resume of the same thread, and a new thread starts without one. Thread ids that are not plain file names are refused. Opening the store deletes files not read for 30 days.
- **Logs.** Every `route decision` line carries `mode`, `modeSource`, `classified` (the classifier's tier answer) and the route sent (`model`, `effort`).

### Session states

Session states are per thread. A home pause covers every thread of the engine on top of each thread's own state.

```mermaid
stateDiagram-v2
  [*] --> on
  on --> paused: space (session) or P (home)
  paused --> on: the pause's own key again
  on --> manual: /model pick in Codex
  manual --> on: space
  manual --> paused: P (home)
```

- **on.** Routing is active.
- **paused.** Every request of the thread goes out unchanged, and its footer returns to the model Codex sent. A session pause covers one thread. A home pause covers every thread of the engine, also threads that start later.
- **manual.** A `/model` pick holds that thread on your model.
- **Resume.** A session resume clears that thread's pause and manual hold. A home resume clears the home pause and every thread's manual hold, and keeps session pauses. A thread paused both ways routes again only when both are cleared.

## Why a private app-server

The footer shows the model from the thread's settings, not from the model a request used. A proxy alone cannot change it. In Codex 0.162.1 the TUI follows `thread/settings/updated` and repaints its footer. Any client of the app-server can send `thread/settings/update` with no owner check ([research §4.1](archive/research.md#41-footer-status-that-works-in-any-terminal-a-private-app-server), [§9](archive/research.md#9-phase-2-spikes-2026-10-13), spike 1a).

An embedded app-server cannot be reached from outside, so the launcher starts its own:

- `codex --no-daemon app-server --listen unix://<runtime>/app.sock -c model_provider=router -c model_providers.router={...}`
- `codex --remote unix://<runtime>/app.sock`
- The router connects as a second client. It sends `thread/resume` with `excludeTurns` once per thread (needed to receive that thread's notifications), and writes settings. It never answers the app-server's requests to clients (command and patch approvals): they go to every client of the thread and the first answer wins, so the Codex TUI must be the one that answers.

Only `-c` overrides are used. The user's `config.toml` and the shared Codex daemon are not touched. The app-server starts in the user's working directory, because a remote TUI's thread uses the app-server's cwd. The same notification carries a user's `/model` pick. That is how the router detects the manual hold: a value that is not one it wrote.

Costs of this design: a Codex build must support `--remote` and `thread/settings/update`, both experimental or private surfaces. A protocol change can break the footer sync. When sync fails, routing still works.

## A whole home: edge and brain

`codex-router setup --home H` routes every plain `codex` session of one Codex home. It splits the launcher's process in two, per home: a small **edge** that holds the provider port, and a restartable **brain** with the engine. Plain `codex` runs its threads in the home's shared Codex daemon, so the brain follows that daemon instead of starting a private app-server.

```mermaid
flowchart LR
  subgraph home["one Codex home, e.g. ~/.codex-work"]
    t1["codex TUI"]:::codex
    t2["codex TUI"]:::codex
    d["Codex daemon<br/>shared by the home"]:::codex
  end
  subgraph sm["launchd or systemd, per home"]
    port[("provider port<br/>127.0.0.1")]:::store
    edge["edge<br/>proxy, token check"]:::core
    brain["brain<br/>engine, classifier,<br/>footer sync"]:::core
  end
  up["chatgpt.com"]:::ext
  reg[("registry")]:::store
  panel["codex-router tui"]:::tool

  t1 <--> d
  t2 <--> d
  d -->|"model requests<br/>+ token header"| port
  port --> edge
  edge -->|"original or<br/>rewritten"| up
  edge <-->|"link socket:<br/>decide, observe"| brain
  brain <-->|"daemon socket:<br/>threads, settings"| d
  brain -->|"entry, kind=brain"| reg
  panel <-->|"control socket"| brain

  classDef core fill:#ecfdf5,stroke:#059669,color:#064e3b
  classDef codex fill:#f1f5f9,stroke:#64748b,color:#0f172a
  classDef ext fill:#eef2ff,stroke:#6366f1,color:#1e1b4b
  classDef tool fill:#fff7ed,stroke:#ea580c,color:#431407
  classDef store fill:#f1f5f9,stroke:#64748b,color:#0f172a
```

Each home gets its own edge, brain, port, token, state dir and units. Nothing is shared across homes, so accounts, daemon connections and restarts stay apart.

### One step through the edge

```mermaid
sequenceDiagram
  participant D as Codex daemon
  participant E as edge
  participant B as brain
  participant U as chatgpt.com
  D->>E: POST /v1/responses + token
  E->>B: decide {metadata, deadline} + body
  alt brain answers in time
    B-->>E: model + effort, or none
    B-)D: thread/settings/update (queued)
    Note over D: footer repaints
    E->>U: request, rewritten or not
  else brain down, slow, or skipped
    E->>U: original request
  end
  U-->>E: SSE stream
  E-->>D: stream copied
  E-)B: observe usage (queued)
```

- **Edge.** The same proxy as the launcher's, with a link client as its decider. It checks the token, and holds no routing state. A config that does not load makes it warn and use the defaults: the port must not go dead.
- **Link.** A unix socket in the home's state dir (`brain.sock`, `0600`). A frame is a 4-byte length, a JSON header line and the raw body, so bodies never leave the machine. The `hello` names the home id, and a brain refuses another home. The edge gives a decide its remaining deadline (classifier timeout plus 200 ms). Dial and hello get 200 ms, redials back off from 50 ms to 2 s, and three decide timeouts in a row make the edge skip the brain for 10 s. Usage reports wait in a queue of 256 and are dropped when it is full. A decide goes out after the reports queued before it, so the brain counts a reply before the next step. A decide that reaches the brain past its deadline is dropped, and one whose deadline passes in the engine records nothing: no decision, footer write or spent pin. Every failure means "forward unchanged".
- **Brain.** The engine, the classifier and the footer writer of the launcher, plus a client of the home's daemon (`$CODEX_HOME/app-server-control/app-server-control.sock`). At start it lists the loaded threads. Later it picks up `thread/started`, and looks up a thread it first meets in a routed request. It resumes each main thread with `excludeTurns` to get its notifications and cwd, and skips subagent and side threads. A thread with no turn and no settings event for 10 minutes is unsubscribed, so the daemon can unload it. A lost daemon is redialed (250 ms, doubling to 8 s), and every thread is resubscribed and its footer resynced. Like the launcher, the brain never answers the daemon's approval requests. It serves control protocol v2 as a `brain` endpoint with the fixed id `brain-<home id>`, so a restarted brain replaces its own registry entry.
- **Brain restart.** Learned state (tier, votes, escalation, cache ledger) is gone after a restart. With an empty ledger the engine would take the cache for cold and switch on one vote, so each resumed thread is seeded with the route `thread/resume` reports and held there, attention `unknown`, until its first reply measures the cache, or a pin decides a turn. Steps of a turn that started held keep that route. Then routing goes on as usual. User intent (home pause, session pauses, manual holds, pending pins) is written to `intent.json` atomically on every change, not at exit, because a crash skips exit handlers. The brain reads it at start.
- **Account binding.** The proxy hashes `ChatGPT-Account-ID` (sha256, first 12 hex) into the request metadata. A thread binds to its first account. A different account resets that thread's learned state and keeps its intent. A missing account changes nothing. This covers a new login inside one home, in both modes.

### Units and setup

| Unit  | macOS (launchd agent)                                                                                                                                                     | Linux (systemd user unit)                                                                                                                             |
| ----- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| edge  | `com.github.alexei-led.codex-router.<home id>.edge`. `Sockets` holds the port; the job starts on the first connection and takes the socket with `launch_activate_socket`. | `codex-router-edge@<home id>.socket` holds the port; it starts `codex-router-edge@<home id>.service` (`Restart=on-failure`), which gets `LISTEN_FDS`. |
| brain | `com.github.alexei-led.codex-router.<home id>.brain`, `RunAtLoad` and `KeepAlive`.                                                                                        | `codex-router-brain@<home id>.service`, `Restart=always`.                                                                                             |
| logs  | `<home state dir>/logs/{edge,brain}.log`                                                                                                                                  | the journal                                                                                                                                           |

Launcher per-run logs in `<state>/codex-router/logs/` retain the newest 40 regular files named `<8-hex endpoint id>.log`. Removal is best effort. The launchd edge and brain output files are not rotated while the service holds them. Setup's timestamped `config.toml` backups remain operator-managed.

- **Socket activation.** The service manager owns the listening socket. A crashed or upgraded edge never frees the port. The next connection waits in the backlog for a new edge, so no other process can take the port. On macOS, `launch_activate_socket` is called through `purego`. Builds stay `CGO_ENABLED=0`. An edge started without activation (by hand) binds the stored port and warns. `doctor` uses a temporary bind to check a stored port. It does not connect or trigger socket activation.
- **Flags.** launchd and systemd do not see the shell's env, so every unit gets `--home`, `--state-dir` and `--config` as absolute paths. `--home` is the path as given to setup, symlinks kept, so the brain derives the same home name. The brain reads the classifier key from the env, else from the classifier's `envFile`.
- **State dir.** `<state>/codex-router/homes/<home id>/`: `port`, `token`, `intent.json`, the link and control sockets, and launchd's logs. A socket path over the unix limit (104 bytes on macOS, 108 on Linux) moves to `$TMPDIR/codex-router-<uid>/`, and the brain records it in the state dir (`brain.path`) and the edge reads that before each dial. The dir and its parents up to `codex-router/` must be private, or the edge and brain refuse to start.
- **Setup.** It prints the home, then the diff. It stores the port and token, installs and loads the units, and only then writes `config.toml`, so Codex never points at a port that nothing holds. The edit is two marked blocks, `# >>> codex-router >>>` to `# <<< codex-router <<<`: `model_provider = "router"` before the first table, and the provider table at the end. The result is checked with a TOML parser: it must decode to the old settings plus the router. `--undo` restores `config.toml` first, then removes the units.
- **Plugin.** It ships hooks and a skill, no binary. The SessionStart hook runs `codex-router service ensure` detached, so it never delays a session. UserPromptSubmit and Stop run `codex-router hook`. The `router` skill runs `codex-router ctl`. Codex runs plugin hooks with the env of the shell that started the daemon, so all of them go through a wrapper that reads the binary and state dir from `<home>/codex-router.env`, which setup writes.

## Packages

All packages are under `internal/`. The entry point is `cmd/codex-router`, the last row. Dependencies point down: `config` imports nothing in the module, and every package may import it.

| Package            | Role                                                                                                                                                          | Imports                                                                                                                                                                              |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `config`           | Types, defaults, JSON load and validation, the project file.                                                                                                  | none                                                                                                                                                                                 |
| `home`             | Codex home id and name from `CODEX_HOME`. Session labels from `.git`.                                                                                         | none                                                                                                                                                                                 |
| `statedir`         | State dir: its path, the private-dir check, a home's dir (port, token), atomic writes.                                                                        | none                                                                                                                                                                                 |
| `registry`         | Endpoint entries: root dir checks, atomic write, list, prune, optional software version.                                                                      | `home`, `statedir`                                                                                                                                                                   |
| `responses`        | Request model, turn metadata, request kind, SSE usage, rewrite. Unknown fields pass through.                                                                  | `config`                                                                                                                                                                             |
| `catalog`          | Model compatibility groups and context windows from `models_cache.json` and `/models`.                                                                        | `config`                                                                                                                                                                             |
| `classifier`       | Contract, adapters, the configured client, and a one-slot client with queue-wait counters, deadline, retry and breaker.                                       | `config`                                                                                                                                                                             |
| `facts`            | Pure: request in, prompt, dialogue, tool failures, activity, size estimate out.                                                                               | `responses`                                                                                                                                                                          |
| `cost`             | Per-thread, per-model prompt-cache ledger. Prices a switch in uncached tokens.                                                                                | `config`, `responses`                                                                                                                                                                |
| `policy`           | Pure: votes, bars, escalation, holds, context-fit tier search.                                                                                                | `classifier`, `config`                                                                                                                                                               |
| `route`            | The engine: per-thread state, decisions, snapshots, sessions list, commands.                                                                                  | `catalog`, `classifier`, `config`, `cost`, `facts`, `home`, `policy`, `responses`                                                                                                    |
| `consultant`       | Manual, tool-less advice client. | `config` |
| `proxy`            | Loopback Responses proxy and SSE relay. The router provider's id and name.                                                                                    | `catalog`, `config`, `responses`                                                                                                                                                     |
| `appserver`        | JSON-RPC client of the private app-server, and of a home's shared daemon for the brain. The footer settings writer.                                           | `config`, `responses`                                                                                                                                                                |
| `control`          | JSON-lines control socket, protocol v2: server and client, wire names pinned by fixtures, optional version in hello.                                          | `home`, `route`                                                                                                                                                                      |
| `tui`              | Bubble Tea v2 panel over registry endpoints; identity-mismatched sockets retry with a one-second exponential backoff capped at one minute. Rendering is pure. | `config`, `control`, `home`, `policy`, `registry`, `route`                                                                                                                           |
| `hook`             | The optional Codex hook.                                                                                                                                      | `control`, `home`, `registry`, `route`                                                                                                                                               |
| `sessions`         | Running sessions from the registry or one control socket: list, resolve by id or label, pick by thread or cwd, send a command.                                | `config`, `control`, `home`, `registry`, `route`                                                                                                                                     |
| `launcher`         | Wires one session, records its software version, retains per-run logs, and falls back to plain `codex`.                                                       | the runtime packages, `modestore`                                                                                                                                                    |
| `modestore`        | Session routing modes, one private file per thread, pruned after 30 days unused.                                                                              | `config`, `statedir`                                                                                                                                                                 |
| `link`             | Edge-brain socket: frames, a fail-open client (decider, observer), a server over an engine, and the socket path record.                                       | `proxy`, `responses`, `statedir`                                                                                                                                                     |
| `listen`           | The edge's listening socket from systemd (`LISTEN_FDS`) or launchd (`launch_activate_socket`).                                                                | none                                                                                                                                                                                 |
| `brain`            | A home's router: engine, daemon client, footer sync, link and control servers, saved intent.                                                                  | `appserver`, `catalog`, `config`, `control`, `home`, `link`, `modestore`, `registry`, `responses`, `route`, `statedir`                                                               |
| `service`          | launchd and systemd units of a home: render, install, load, read-only status, ensure.                                                                         | `proxy`                                                                                                                                                                              |
| `setup`            | `codex-router setup`: `config.toml` blocks, port and token, units, undo.                                                                                      | `home`, `proxy`, `service`, `statedir`                                                                                                                                               |
| `cmd/codex-router` | The entry point: flags, subcommands, the edge, output, read-only doctor.                                                                                      | `brain`, `catalog`, `classifier`, `config`, `consultant`, `control`, `home`, `hook`, `launcher`, `link`, `listen`, `proxy`, `registry`, `route`, `service`, `sessions`, `setup`, `statedir`, `tui` |

`route` implements `proxy.Decider` and `proxy.Observer`, and with an endpoint's `hello` added, `control.Handler`, without importing `proxy` or `control`. The `launcher` connects them for one session, and the `brain` for a home. Each writes its registry entry and mirrors routes into the footer through `appserver`'s settings writer. Registry entries and control hellos carry an optional software version. Missing or different releases are diagnostic only. They do not change control protocol compatibility. The edge in `cmd/codex-router` connects a `proxy` to a `link` client, which dials the socket path the brain recorded. `tui`, `hook` and `sessions` import `route` for its snapshot, sessions list and command types. At run time they find engines through the registry and reach them only through the control socket. `cmd/codex-router` uses `sessions` for `tui --session`, `sessions` and `ctl`. `doctor` reads registry and service status without writing state or starting services.

The direction above is checked, not only written down. `TestArchitectureDependencies` in `cmd/codex-router` reads each package's production imports with `go list` and fails when a guarded package (`config`, `policy`, `facts`, `cost`, `route`) imports something its row does not allow. The pure ones (`policy`, `facts`, `cost`) are also refused the network, the filesystem and another process directly. `policy` calls `classifier`, whose client does reach the network, and a separate check records that gap instead of claiming the build behind `policy` is I/O-free. Only production imports are read, so a test may still use a socket or a temporary file, and the composition roots are exempt: assembly needs the transports, the processes and the files.

`classifier` also builds the client the config selects. `Configured` takes the selected name, its definitions and an env lookup, and returns an asker or the reason it is off; the reason never holds a key or a placeholder value. The `launcher` for one session and `cmd/codex-router`'s `brain` for a home each compose `route.Deps` from their own home and catalog, so no package assembles the engine's dependencies for another, and the `brain` package is handed the result. The few lines that seed the catalog from a home's cache are repeated in both roots on purpose.

## State

State lives in the engine, in memory, per process. A brain also saves the user's intent to disk (see [A whole home](#a-whole-home-edge-and-brain)).

- **Thread.** Keyed by `thread_id` from `x-codex-turn-metadata`, else the session id. At most 256 threads, least recently used dropped; a thread with intent (pause, pin or manual hold) is never dropped, so the count can pass 256 by those. A thread holds the native route Codex sent, the running tier and activity, the policy state (votes, hold), the footer value, the manual hold and pending settings writes.
- **Turn.** A new `turn_id` starts a new turn. It resets the step count, the turn's advice and any running review.
- **Request.** A fingerprint of the turn and the last input items identifies one request. A retry resends the same body, so it hits one of the thread's last 8 fingerprints.
- **Cache ledger.** Per thread and per model, not per effort, because Codex's cache ignores effort.
- **Tallies.** Replies, switches, the reply strip, the last switch and the recent decisions are per thread, so a busy thread never pushes another thread's turns out. Home totals in the panel are sums over the home's sessions.
- **Pin and pause.** Per thread. A pin is used up by that thread's next turn, and never by another thread. A pin or pause sent before a thread's first step holds for it. The home pause is engine-wide. A home can have several endpoints (launchers, and a brain), so the panel sends them to every endpoint of the home. The manual hold is per thread.

- **Routing mode.** Per thread: the session's own mode (kept in the mode store), the project file's mode read at each turn (outside the engine lock: a regular file of at most 4 KiB, never a symlink), and the mode the running route was aimed with.

When history shrinks (compaction or a rewind), the engine drops the vote streak, physical recovery hold, measured size and ledger for that thread. User-intent epochs fence pending advice and earlier failure/edit pairs; unchanged signatures cannot rearm recovery.

## Failure handling

Every error path ends in "forward the original request".

| Where                                                     | Behavior                                                                                                                                                                                      |
| --------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Body does not parse                                       | Original bytes.                                                                                                                                                                               |
| Request kind is not `turn`, no `turn_id`, subagent header | Pass through, no decision, no classifier call.                                                                                                                                                |
| Model not in the catalog                                  | Pass through.                                                                                                                                                                                 |
| Decider panics                                            | Recovered in the proxy and in the engine. Original bytes.                                                                                                                                     |
| Decider exceeds its deadline                              | Original bytes. A late answer is ignored.                                                                                                                                                     |
| Rewrite fails                                             | Original bytes.                                                                                                                                                                               |
| Classifier error, timeout, pause                          | Pause keeps the native route. Classifier failure still allows a context fix or the application or expiry of a one-turn effort adjustment.                                                                                               |
| Route outside the compatibility group, or does not fit    | A stronger tier that fits, else the weakest that fits, else the request keeps its model.                                                                                                      |
| Upstream error before any output                          | Codex gets a 502 and retries on its own. The router never re-sends a request.                                                                                                                 |
| Stream cut after output started                           | Codex keeps the partial output. Nothing is re-sent.                                                                                                                                           |
| Settings write fails                                      | Logged. Routing continues. The footer may lag the route (the panel says `footer not synced` while writes are pending).                                                                        |
| Control socket or panel gone                              | No effect on routing.                                                                                                                                                                         |
| Router cannot start                                       | One stderr line, then plain `codex`.                                                                                                                                                          |
| Proxy listener stops                                      | Bound again on the same port.                                                                                                                                                                 |
| Brain down, slow or restarting (edge)                     | Original bytes. After three decide timeouts in a row, the edge skips the brain for 10 s.                                                                                                      |
| Edge crash or upgrade                                     | The service manager keeps the port. The next connection waits for the new edge: 18-35 ms in the gate, about 0.1 s in the live run. Codex retries a cut stream.                                |
| Edge unit not loaded                                      | Nothing holds the port. Codex retries until it listens again (`codex-router service ensure`).                                                                                                 |
| Config does not load                                      | The edge forwards with the defaults. The brain exits, and the edge forwards unchanged until it is back.                                                                                       |
| Home's daemon restarts                                    | The brain redials, resubscribes every thread and resyncs footers.                                                                                                                             |
| Brain restarts                                            | Each thread is held on the route Codex reports until its next reply. Intent is reloaded.                                                                                                      |
| `intent.json` unreadable                                  | The home starts paused, and its sessions show `state lost` until a home resume. Nothing is saved meanwhile, so a restart still shows it. A missing file is a first start.                     |
| Brain without a model catalog                             | `models_cache.json` is read at brain start, and again when its time or size changes: each decide looks, at most every 5 s. Until the home's first Codex run writes it, requests pass through. |
| Another ChatGPT account on a thread                       | That thread's learned state is reset. Pauses, holds and pins stay.                                                                                                                            |

The one case where the router cannot fail open is the launcher process dying. The proxy is in that process, and Codex's provider points at it ([research §9](archive/research.md#9-phase-2-spikes-2026-10-13), spike 1b). See [Known exposure](#known-exposure-a-hard-killed-router) for what that leaks, and [If the router is killed](user-guide.md#if-the-router-is-killed) for what to do.

## Security

- **Loopback only.** The proxy refuses any listen address but `127.0.0.1`. It serves `POST /v1/responses`, `GET /v1/models` and `GET /healthz`. Other paths get 404, other methods 405. Bodies over 32 MiB get 413.
- **Session token.** Any local user can reach a loopback port, and the port is in the app-server's argv, which `ps` shows to every user. So each session makes a random 128-bit token and puts it in the app-server's environment as `CODEX_ROUTER_TOKEN`, never in argv. The provider's `env_http_headers={"X-Codex-Router-Token"="CODEX_ROUTER_TOKEN"}` makes Codex send it on every request. A `/v1/responses` or `/v1/models` request without the matching header gets 401 before the body is read, so nothing reaches the engine, the classifier or upstream. The header is stripped before forwarding, and the token is never logged. `/healthz` stays open. The `codex --remote` TUI uses the app-server socket and does not get the token. `codex-router proxy` runs without a token and prints a warning.
- **Home token (setup).** The shared daemon does not inherit the router's env, so `env_http_headers` cannot work there. Setup makes a random 128-bit token per home and writes it as a static `http_headers = { "X-Codex-Router-Token" = "…" }` in the router provider block of `config.toml`. It sets `config.toml` to `0600` and refuses a symlinked one (usually a dotfiles repo, where the token would get committed) unless `--follow-symlink`. The edge reads the same token from `token` (`0600`) in the home's private state dir. The diff that setup prints redacts it, and nothing prints or logs it.
- **Socket activation.** The service manager owns the edge's port. While the edge unit is loaded, the port is never free, also during an edge crash or upgrade, so no other process can bind it and receive Codex's credentials.
- **Link socket `0600`.** The edge-brain socket and the brain's control socket sit in the home's state dir, which must be private along with its parents up to `codex-router/`. The `hello` names the home id, and a brain refuses another home. Frames carry request metadata and bodies on the local machine only, never raw auth headers.
- **Account hash.** The proxy keeps only `sha256(ChatGPT-Account-ID)`, first 12 hex, in the request metadata, to bind a thread to its account. The raw value goes upstream only, never to the engine, the link, logs or state files.
- **Services run as the user.** launchd agents and systemd user units, no root. Setup never copies the classifier key into a unit or any file of its own; the brain reads it from `envFile`.
- **Fixed upstream.** Requests go to one backend plus an allowed path: `https://chatgpt.com/backend-api/codex`, or the `https` URL the operator sets in `proxy.upstream`. The destination is read once from the config file. It never comes from a request, header or response, and a project file cannot change it.
- **Allow-list.** Two proxied paths. No generic forwarding.
- **No redirects.** The client refuses every redirect, and the proxy also rejects 3xx statuses that the client would hand back. A refused redirect's URL, which comes from upstream, is dropped from logs.
- **Auth goes upstream only.** `Authorization` and `ChatGPT-Account-ID` are forwarded to the fixed upstream and nowhere else. The classifier input type has no header field. The classifier sends only its own `keyEnv` bearer key to its own endpoint. That key comes from the env, else from the classifier's `envFile` (refused when group or others have any access), and is never logged. The control socket and the app-server connection carry no headers or request text.
- **Hop-by-hop headers** are dropped both ways, and the served-model headers are stripped from responses.
- **Control socket `0600`**, in a runtime directory that must be `0700`, owned by the user and not a symlink. The socket mode is set right after bind, and the private parent closes that window. A live socket or a non-socket file at the path is refused.
- **Registry `0700`, entries `0600`.** Whoever can write the registry can point panels and hooks at their own socket. So the `codex-router` state dir and the registry dir must be real directories, owned by the user, with no group or other access, or the reader refuses them. Entries are written to a temp file and renamed. They hold ids, a pid, the home path and the socket path, no secrets. A reader trusts an endpoint only when its `hello` matches the entry.
- **No body logging.** Logs hold ids, decisions, statuses, sizes and timings. The log file is `0600` in a `0700` directory. Request text kept in memory includes the clipped dialogue and a bounded active-goal anchor for the classifier; the anchor is never persisted.
- **No re-send.** After a request goes upstream it is never sent again, not even on a stale keep-alive connection. Codex retries by itself.
- **Config edits only by setup.** The launcher never writes `~/.codex/config.toml` or the Codex home, and never touches the shared daemon. `codex-router setup` edits `config.toml` only inside its marked blocks, checks the result with a TOML parser, and writes a timestamped `0600` backup first. It writes `codex-router.env` next to it. It never writes hook trust: Codex asks the user. The brain connects to the home's daemon as a client and never stops or restarts it.

### Known exposure: a hard-killed router

After `kill -9` or an out-of-memory kill, the private `codex app-server` keeps retrying `http://127.0.0.1:<port>` with the user's ChatGPT `Authorization` bearer token and `ChatGPT-Account-ID`. The port is free by then, so any local user who binds it gets those credentials. The session token does not help, because Codex sends its auth whatever the listener answers. On macOS the launcher cannot tie the app-server's life to its own.

A set-up home closes this for edge crashes and upgrades, because the service manager keeps the port (see [Socket activation](#security)). It remains when the edge unit is not loaded, for example after `launchctl bootout`, or after `setup --undo` while a thread that started with the router is still running.

## Development

See [Contributing](../CONTRIBUTING.md) for the build, checks and release process.

## Further reading

- [research notes](archive/research.md): Codex extension points, spikes, risk register, what is unverified
- [live test report](archive/evidence/2026-10-14/live-test-report.md): what was checked against a real Codex, and the bugs it found
- [stage 1 live run](archive/evidence/2026-10-14-multi-session/stage1/report.md): five `codex-router` sessions in two homes, the checks and the bug found ([captures](archive/evidence/2026-10-14-multi-session/stage1/))
- [stage 2 gate](archive/evidence/2026-10-14-multi-session/gate/report.md): G1 to G5 on a test home, the Codex facts the edge and brain rely on ([captures](archive/evidence/2026-10-14-multi-session/gate/))
- [stage 2 live run](archive/evidence/2026-10-14-multi-session/stage2/report.md): five plain `codex` sessions in two set-up homes, edge and brain kills, daemon restart, undo, and the bugs found ([captures](archive/evidence/2026-10-14-multi-session/stage2/))
