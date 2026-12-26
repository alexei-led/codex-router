# Configuration

Every field of the config file, with its default. To get started, and to find where the file lives, see [Configure](user-guide.md#configure) in the user guide. Words such as tier, route, activity and mode are defined in [Concepts](user-guide.md#concepts).

How the file is read:

- A missing file means the defaults below. Keys you omit keep their default.
- Objects such as `policy`, `context` and `cache` merge field by field.
- A map entry you name (a tier, an activity, a price) replaces the default entry whole.
- A `classifiers` entry changes only the fields it names, over the entry of the same name. Set a field to `""` to clear it.
- Unknown keys, trailing data and invalid values are errors. The router then runs plain `codex` with one line that says why.
- `$XDG_CONFIG_HOME` is used only when it is an absolute path.
- Edits apply to the next session. In a home set up with `codex-router setup`, they apply when its brain and edge restart (see [Check and restart the services](user-guide.md#check-and-restart-the-services)). The panel and `codex-router ctl mode` change only one session's mode; they never write this file.

## Example

Cheaper low tier, a stronger plan route, a local classifier:

```json
{
  "baseline": "medium",
  "routes": {
    "low": { "model": "gpt-6-luna", "effort": "medium" }
  },
  "activities": {
    "plan": { "medium": { "effort": "high" } },
    "docs": { "medium": { "effort": "low" } }
  },
  "mode": "cost",
  "classifier": "ollama",
  "policy": { "minDwellRequests": 6 }
}
```

Because objects merge, `"policy": {"minDwellRequests": 6}` changes one field. Because map entries replace, `routes.low` above replaces the whole default `low` route.

## Fields

| Field         | Type                              | Default                                                      | Meaning                                                                                         |
| ------------- | --------------------------------- | ------------------------------------------------------------ | ----------------------------------------------------------------------------------------------- |
| `baseline`    | tier                              | `medium`                                                     | Tier of the route used when no thread model is known, and the target of the upward context fix. |
| `routes`      | map tier to route                 | see below                                                    | Model and effort per tier. All four tiers must exist.                                           |
| `activities`  | map activity to map tier to route | none (default-owned preferences below)                       | Per-activity override of a tier's route. Optional.                                              |
| `prices`      | map model to price                | Luna, Terra, Sol and Astra models listed below             | USD list prices for the per-reply estimate. Optional.                                           |
| `policy`      | object                            | see below                                                    | Switching thresholds.                                                                           |
| `mode`        | `cost`, `balanced`, `quality`     | not set (`balanced`)                                         | The profile's routing mode. See [mode and modes](#mode-and-modes).                              |
| `modes`       | map mode to policy and route overrides | `cost`, `quality`                                         | Policy fields and optional model/effort targets each mode replaces. See [mode and modes](#mode-and-modes). |
| `classifier`  | string                            | `jev`                                                        | Key of the active entry in `classifiers`, or `off`.                                             |
| `classifiers` | map name to classifier            | `jev`, `clef`, `clef-flash`, `clef-omni`, `openai`, `ollama` | Classifier endpoints.                                                                           |
| `consultant` | object | disabled | Separate, manual tool-less advice endpoint. See [consultant](#consultant). |
| `context`     | object                            | `recentTurns 6`, `maxTextChars 1200`                         | What the classifier sees.                                                                       |
| `cache`       | object                            | `ttlMs 300000`, `warmMarginMs 30000`                         | Prompt-cache warmth rule.                                                                       |
| `proxy`       | object                            | `port` 0, `upstream` unset, `cacheDiagnostics` false          | Proxy listener, backend and cache diagnostics.                                                  |
| `codexBin`    | string                            | `codex` on `PATH`                                            | The Codex executable. Optional.                                                                 |

Tiers, weakest first: `micro`, `low`, `medium`, `high`. Activities: `code`, `debug`, `explore`, `plan`, `review`, `ops`, `docs`. Efforts: `low`, `medium`, `high`, `xhigh`, `max`. Auto stops its automatic effort increases at `xhigh`. An explicit choice of `max` requires live catalog support for the model.

### routes and activities

A route is `{"model": "<slug>", "effort": "<effort>"}`. An empty `effort` keeps the effort Codex sent. A route's `model` is required in `routes`. Use `max` only when the current Codex catalog advertises it for that model. Requests using native `ultra` or persistent reasoning pass through unchanged.

| Tier     | Default model   | Default effort |
| -------- | --------------- | -------------- |
| `high`   | `gpt-6.2-sol`   | `high`         |
| `medium` | `gpt-6.1-terra` | `medium`       |
| `low`    | `gpt-6-luna`    | `high`         |
| `micro`  | `gpt-6-luna`    | `medium`       |

These are the raw generic declarations; default-owned mode and activity preferences are listed below. The defaults use three models, subject to the runtime compatibility group. The router checks that a target model shares the group of the model Codex sent. A known unequal group is blocked and the request keeps its original route. If the current or target model or its compatibility hash is missing from the catalog, compatibility is unknown: the request still keeps its original route, but Policy reports the unknown model separately instead of calling it incompatible. An empty catalog is reported as unavailable. When the catalog becomes available, the next snapshot reflects its current groups.

Effort changes on one model keep its prompt cache. A switch between models can require an uncached prefix. See [evaluation](evaluation.md) for the small tests behind these defaults.

An `activities.<activity>.<tier>` entry overrides the tier's model and effort. An empty field inherits the tier's route. Explicit cells are user-owned and use the generic mode transforms for that cell, not the built-in preference matrix. Ownership is independent per cell: an explicit low cell does not change automatic preferences at undeclared medium or high cells. An explicit empty target cell also opts that cell out of built-in preferences. Set `activities` to `null` to disable built-in activity preferences while keeping generic mode preferences. An activity route applies when the classifier's activity probability reaches `policy.activityMass`. Phase selects a preference without rewriting the durable goal. Both goal and phase must reach `policy.activityMass`:

| Goal              | Accepted phase                           | Preference at the classified tier                                          |
| ----------------- | ---------------------------------------- | -------------------------------------------------------------------------- |
| Any accepted goal | `verify`, `execute`                      | Existing bounded `ops` cell                                                |
| `ops`             | `reason`                                 | Existing `debug` cell, as the reasoning floor                              |
| `ops`             | `produce`                                | Existing `code` cell, as the implementation floor                          |
| `ops`             | `report`, weak, missing or unknown phase | Keep the eligible continuation activity; generic baseline for a fresh task |
| Other goals       | Other phases                             | Keep the goal's preference                                                 |

Explicit debug/code cells, including an explicit empty cell that uses the tier route, remain user-owned. An undeclared floor is used only when its resolved pair is declared equal to or stronger than ops; a weaker or unordered inherited generic pair retains ops. This check applies at each tier and mode, including context-fit alternatives. An accepted ops reasoning/production phase may nominate an explicit unordered debug/code cell on a continuation. That is operator preference evidence, not a model-quality ranking: lateral upgrade confidence, cache, hold, mode and eligibility gates still decide the switch. Inherited generic cells do not get this exception. Any newly accepted phase-derived physical floor change must clear the actual phase-confidence and cache-cost bar before mode votes, even if its activity label is unchanged. Existing accepted floor intent and pure operator mode transforms keep their established gates.

All existing confidence, cache, dwell, passed-check, pin, cancellation and eligibility gates still decide whether a route changes. Uncertainty introduces neither a new ops discount nor a forced cold hop. There are no local keyword tiers. Ollama has no phase answer: its ops goals use the conservative uncertainty rule; other goals keep goal-based routing.

### prices

Set `input`, `cachedInput`, and `output` in USD per million tokens. They drive list-price estimates and inform cost mode. The router orders model capability by the generic tier that declares each model, and effort by the supported effort ladder. A price entry you set replaces the entire built-in entry for that model.

| Model | Standard input | Cached input | Output |
| --- | ---: | ---: | ---: |
| `gpt-6-luna` | 0.10 | 0.01 | 0.50 |
| `gpt-6.1-terra` | 1 | 0.05 | 5 |
| `gpt-6.1-sol`, `gpt-6.2-sol` | 2 | 0.10 | 10 |
| `gpt-6-sol` | 2 | 0.20 | 10 |
| `gpt-6.2-astra`, `gpt-6.3-astra` | 8 | 0.40 | 40 |
| `gpt-6-astra` | 10 | 1.00 | 50 |

The built-in `longContextThreshold` is 272,000 input tokens. Above it, `longInput`, `longCachedInput` and `longOutput` apply to the full request. Input and cached input double, and output increases by 50%. `serviceTiers` maps a reviewed tier to a multiplier, such as `{"fast": 2, "priority": 2, "batch": 0.5}` for Astra. Luna, Terra and Sol use the same multipliers. Only `fast`, `priority` and `batch` can be configured. Other service tiers remain unpriced. Estimates exclude cache writes and regional premiums. Sources are the [OpenAI API list prices](https://developers.openai.com/api/docs/pricing) and [Model Cards revision f51925e](https://github.com/alexei-led/model-cards/tree/f51925e/openai).

The router tracks price coverage for the routed model and the no-routing baseline separately. The latter is Codex's native model at the time of that reply. A comparison requires complete rates on both sides and applies them to the same observed tokens. Missing prices or token usage leave the corresponding figures incomplete. Dollar figures are list-price estimates. Codex plan usage is tracked separately by the provider.

### policy

Counts are integers. Probability thresholds and context fill are in (0, 1]. Slopes are zero or positive.

| Field                  | Default | Meaning                                                                                                                                                       |
| ---------------------- | ------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `upgradeVotes`         | 2       | Consecutive classifier answers above the running tier needed to move up (min 1). One is enough before the first measured reply.                               |
| `upgradeBase`          | 0.75    | Probability mass above the running tier needed to move up, before the cost term.                                                                              |
| `upgradeSlope`         | 0.15    | Adds `slope * tax / (tax + pivot)` to the bar, where tax is the uncached tokens the switch would write.                                                       |
| `upgradePivotTokens`   | 100000  | Tax at which the cost term is half the slope (min 1).                                                                                                         |
| `jumpConfidence`       | 0.95    | A jump of two or more tiers up needs only this mass above the running tier, with no vote streak.                                                              |
| `downgradeVotes`       | 2       | Consecutive answers at or below the target tier needed to move down (min 1).                                                                                  |
| `downgradeMass`        | 0.9     | Mass at or below the target tier needed to move down, before the cost term. Also the bar for a cheaper activity route on the same task.                       |
| `downgradeSlope`       | 0.08    | Cost term slope for moving down.                                                                                                                              |
| `downgradePivotTokens` | 100000  | Pivot for moving down (min 1).                                                                                                                                |
| `continuationMass`     | 0.7     | When the classifier scores a new prompt this likely to continue the running task, it counts as the same task.                                                 |
| `escalationHoldTurns`  | 2       | After a repeated-tool-failure escalation, turns the tier is held (min 0).                                                                                     |
| `reviewEveryRequests`  | 4       | Background classifier review every N requests of a thread. 0 turns reviews off.                                                                               |
| `minDwellRequests`     | 8       | Requests since the last model change before a cheaper route on the same task is allowed. It also needs a passed test, build or lint check since then (min 0). |
| `activityMass`         | 0.6     | Activity probability needed to apply an activity route on a new task.                                                                                         |
| `contextFill`          | 0.8     | A route is used only if the thread's estimated size is at most this fraction of its window.                                                                   |

`escalationHoldTurns` and `minDwellRequests` depend on how the router reads tool results. That is described in [Escalation on repeated failures](user-guide.md#escalation-on-repeated-failures).

### mode and modes

A routing mode trades cost against answer quality. It never changes what the classifier is asked or what it answers.

With the exact default generic ladder, modes use explicit preferred pairs. Changing any generic model or effort makes the ladder custom: it keeps the deterministic transforms described after the tables. An explicit activity cell also uses those transforms for that cell. No OpenAI model or effort is injected into a custom declaration.

Generic default preferences:

| Tier     | cost         | balanced     | quality      |
| -------- | ------------ | ------------ | ------------ |
| `micro`  | Luna medium  | Luna medium  | Luna medium  |
| `low`    | Luna medium  | Luna high    | Terra medium |
| `medium` | Luna high    | Terra medium | Sol medium   |
| `high`   | Terra medium | Sol high     | Sol xhigh    |

Activity preferences on the default ladder:

| Activity           | balanced medium | cost high    | quality medium | balanced high |
| ------------------ | --------------- | ------------ | -------------- | ------------- |
| code               | Terra xhigh     | Terra xhigh  | Sol high       | Sol high      |
| debug              | Terra xhigh     | Terra xhigh  | Sol high       | Sol xhigh     |
| review             | Terra medium    | Terra medium | Sol high       | Sol xhigh     |
| plan               | Terra medium    | Terra medium | Sol high       | Sol xhigh     |
| explore, ops, docs | Terra medium    | Terra medium | Sol medium     | Sol high      |

All quality-high cells use Sol xhigh. Cost-medium always uses Luna high. Low follows the generic table for every activity; micro remains Luna medium in every mode. Unknown activity uses the generic cell. These preferences are a derived routing policy, not an entitlement or quality guarantee; see [Evaluation](evaluation.md).

A preferred pair is checked against the current Codex catalog's model, effort, compatibility and usable context window before classification. If it is ineligible, an eligible generic-transform pair can be used, else the eligible balanced pair for the same tier and activity. Only when neither fits does the existing context/group guard search other tiers or keep the original request. Diagnostics distinguish a preferred pair from that fallback. API context maxima are not Codex windows.

For custom declarations, `balanced` keeps the configured pair; `cost` takes the next lower tier's cheaper model (never below low), else one effort step down; `quality` takes one effort step up, else the next higher tier, never an ordered-weaker pair. Micro, pins, manual selections and paused sessions bypass mode transforms. Pins use the raw generic declaration, not the activity preferences.

The cost lever, including default preferences that change models, needs `prices` for both models. Without them, `cost` lowers effort only. An explicit `modes.cost` target is an operator-selected pair and does not require a price comparison. An effort step uses only the efforts the Codex catalog lists for the model. A route without an `effort` gets no effort step: it runs the effort Codex sends, which is the one the router last wrote, so a step would repeat every turn. `cost` then keeps that route unless the cost lever applies, and `quality` takes the next higher tier's route unless that route is weaker.

#### Explicit mode targets

Set a partial model/effort overlay under `modes.cost.routes`, `modes.quality.routes`, or their `activities` maps. A tier target applies to that tier across activities unless an activity target overrides it. An activity target applies only to its named activity and tier. The balanced configured route is the base. A generic mode target overlays that base, then an activity target overlays the generic target, so each omitted field inherits from the preceding pair. Omitted mode cells keep the existing shipped preference or custom transform. A `null` activity cell suppresses that activity's generic mode target and uses the existing mode behavior for the cell.

```json
{
  "modes": {
    "cost": {
      "routes": {
        "medium": { "model": "gpt-6-luna", "effort": "high" }
      },
      "activities": {
        "code": {
          "medium": { "effort": "xhigh" }
        }
      }
    },
    "quality": {
      "routes": {
        "high": { "effort": "xhigh" }
      }
    }
  }
}
```

The code target inherits the model from the generic cost target for `medium` and changes its effort to `xhigh`. The quality target inherits the configured high-tier model and changes only effort. `modes` entries merge over their built-in policy fields. Route maps change only named tiers or activities, and each named overlay changes only its named fields. Pins use balanced routes. Explicit targets still need to pass the model compatibility, supported-effort and context-window checks. Changes still pass the normal vote, dwell and escalation gates. An unavailable target falls back to the existing generic transform for that cell, then its balanced route. Switching order uses the models' rank in the generic `routes` ladder. A model declared only by a mode target is unordered, so existing conservative mode gates apply.

Each mode also replaces some `policy` fields. The effective policy is `policy` with `modes.<mode>.policy` on top: a field the mode names wins over `policy`. A `modes` entry in your file changes only the fields it names over the built-in entry; set a field to `null` to drop a built-in one. The same partial-entry rule applies to `routes` and `activities` under a mode. Built-in values:

| Field                 | cost | balanced (`policy` as written) | quality |
| --------------------- | ---- | ------------------------------ | ------- |
| `upgradeVotes`        | 3    | 2                              | 1       |
| `upgradeBase`         | 0.85 | 0.75                           | 0.6     |
| `jumpConfidence`      | 0.98 | 0.95                           | 0.9     |
| `downgradeVotes`      | 1    | 2                              | 3       |
| `downgradeMass`       | 0.8  | 0.9                            | 0.95    |
| `minDwellRequests`    | 4    | 8                              | 16      |
| `escalationHoldTurns` | 1    | 2                              | 4       |

These values express a direction. They have not been tuned against a representative workload.

Example: a cost mode that waits longer before going down on the same task.

```json
{ "mode": "cost", "modes": { "cost": { "policy": { "minDwellRequests": 8 } } } }
```

Where a session's mode comes from, first match wins:

1. the session's own mode, set in the panel or with `codex-router ctl mode`;
2. the [project file](#project-file);
3. `mode` in this file;
4. `balanced`.

### Project file

A repository can choose a mode for its sessions in `.codex/router.json`. The file holds `mode` and nothing else:

```json
{ "mode": "quality" }
```

The router looks in the session's working directory and each parent up to the repository root (the nearest directory that holds `.git`); the nearest file wins. Outside a repository it looks only in the working directory. It reads the file at the start of each turn. The router ignores a file with another key, an unknown mode or bad JSON. The session then uses `mode` from this file, and the panel shows the problem under WORTH A LOOK.

`mode` only chooses among the routes you configured, so a cloned repository cannot point the router at other models. The file must be a regular file of at most 4 KiB; a symlink, a pipe, a device or a larger file is ignored with the same panel finding. Add `.codex/router.json` to `.gitignore` if the choice is yours alone.

### Upgrade to Terra defaults

After upgrading, restart the launcher or home services to load the new configuration. A partial config that omits routes inherits Terra. A full saved v0.9 configuration with explicit Sol medium/debug routes is custom and does not auto-migrate: remove those overrides if you want the new defaults. Existing explicit activity cells stay user-owned. No user config is rewritten.

### Upgrade from presets

v0.9.0 renamed `preset` to `mode` and `thrifty` to `cost`. A file that still has `preset` fails with `preset was renamed to mode in v0.9.0 (thrifty is now cost)`, and the router runs plain `codex`. Replace `"preset": "thrifty"` with `"mode": "cost"` and `"preset": "quality"` with `"mode": "quality"`, and delete `"preset": "balanced"`. As before, the mode's built-in values win over `policy` for the fields they name; to change one, set it under `modes`.

Old configs can still contain `policy.downgradeHorizonTurns`. It is ignored. It is absent from the defaults and modes, and you can remove it from your file.

### classifiers

Each entry:

| Field       | Type   | Meaning                                                                                                 |
| ----------- | ------ | ------------------------------------------------------------------------------------------------------- |
| `label`     | string | Name shown in the panel.                                                                                |
| `api`       | string | Wire adapter: `system-one`, `openai-decisions` or `ollama`.                                             |
| `endpoint`  | string | URL the request is posted to. May hold `{NAME}` placeholders. Required.                                 |
| `model`     | string | Model name sent to the endpoint. Required.                                                              |
| `keyEnv`    | string | Name of the env var holding the bearer key. Empty means no key. The key itself is never in the config.  |
| `envFile`   | string | Dotenv file read for the `keyEnv` key and each placeholder when the env var is unset. Absolute or `~/`. |
| `timeoutMs` | int    | Total deadline for one ask, with up to two attempts inside it (min 1).                                  |

Defaults:

| Name         | `api`              | Endpoint                                                                                                 | Model        | `keyEnv`               | Timeout |
| ------------ | ------------------ | -------------------------------------------------------------------------------------------------------- | ------------ | ---------------------- | ------- |
| `jev`        | `system-one`       | `https://api.typesafe.ai/v1/systemone`                                                                   | `jev-1.16.0` | `TYPESAFE_API_KEY`     | 1500 ms |
| `clef`       | `system-one`       | `https://api.cloudflare.com/client/v4/accounts/{CLOUDFLARE_ACCOUNT_ID}/ai/run/@cf/cloudflare/clef`       | `clef`       | `CLOUDFLARE_API_TOKEN` | 3000 ms |
| `clef-flash` | `system-one`       | `https://api.cloudflare.com/client/v4/accounts/{CLOUDFLARE_ACCOUNT_ID}/ai/run/@cf/cloudflare/clef-flash` | `clef-flash` | `CLOUDFLARE_API_TOKEN` | 3000 ms |
| `clef-omni`  | `system-one`       | `https://api.cloudflare.com/client/v4/accounts/{CLOUDFLARE_ACCOUNT_ID}/ai/run/@cf/cloudflare/clef-omni`  | `clef-omni`  | `CLOUDFLARE_API_TOKEN` | 3000 ms |
| `openai`     | `openai-decisions` | `https://api.openai.com/v1/decisions`                                                                    | `gpt-6-luna` | `OPENAI_API_KEY`       | 3000 ms |
| `ollama`     | `ollama`           | `http://127.0.0.1:11434/api/chat`                                                                        | `qwen3.5:9b` | none                   | 5000 ms |

To use another service that speaks one of the three protocols, add an entry with every field and set `classifier` to its name. When `keyEnv` names a variable that is unset, the classifier is off for the session (logged), the router still runs, and pins work.

An `endpoint` may hold `{NAME}` placeholders, where `NAME` is upper case letters, digits and `_`, starting with a letter. Each is filled from the env var `NAME`, else from `envFile`, and is URL path-escaped. The Clef entries use `{CLOUDFLARE_ACCOUNT_ID}`, your Cloudflare account ID. A placeholder with no value turns the classifier off, logged as `<NAME> is not set`. A malformed placeholder is a config error.

`"classifier": "off"` disables classifier requests. Only pins and the context guard change the model. Codex still sends its normal coding requests to OpenAI.

The brain (`codex-router setup`) runs under launchd or systemd and does not see your shell's env. Point `envFile` at a file that holds the key, and the account ID for Clef. The other fields keep their defaults:

```json
{ "classifiers": { "jev": { "envFile": "~/.config/codex-router/.env" } } }
```

The file holds the line `TYPESAFE_API_KEY=...`. One file can hold several keys and the Cloudflare account ID (`CLOUDFLARE_API_TOKEN=...`, `CLOUDFLARE_ACCOUNT_ID=...`, `OPENAI_API_KEY=...`). Each classifier reads only its own values. The wrapper can read the same file, so the key need not be in your shell. `codex-router doctor` does not inspect this file. It reports key presence from the process environment only. File-backed presence is unverified. Rules:

- The env var wins over the file. The file is read only when the variable is unset.
- Lines are `KEY=value` or `export KEY=value`. Quotes (`'…'`, `"…"`, no escapes) are allowed. A line that starts with `#` is a comment, and so is ` #…` after an unquoted value. Only the `keyEnv` key and the endpoint placeholders are read, the last assignment wins, and nothing from the file goes into the process env.
- The file must be private: any group or other permission (`0640`, `0604`, even `0620`) is refused with a log line naming it (`chmod 600` it). A missing file, a missing key or an empty value turns the classifier off, logged as above.
- The key is never logged or printed.

### Classifier data and privacy

Only the selected classifier is called. Its payload contains:

- The current prompt, clipped to `context.maxTextChars` characters.
- Up to `context.recentTurns` user or assistant messages, each clipped separately. These are messages, not user/assistant pairs.
- A bounded active-goal anchor from an earlier user request, when available; it is held in memory and is not written to router state.
- A current-step text, clipped to the same limit: the latest assistant message after the current user request, or that request when the loop has no assistant text yet. Earlier dialogue remains reference, not current progress.
- Fixed questions and labels for complexity, task goal and continuation. System One and OpenAI Decisions also ask the current phase; the existing `activity` answer names the goal. The System One adapter also includes your configured tier model names and efforts.

It does not receive Codex HTTP headers or ChatGPT credentials. It uses its own `keyEnv` credential. Code or secrets pasted into a user or assistant message can be included in the clipped text. Clipping is a size limit, not secret removal.

With `jev`, text goes to `api.typesafe.ai`. Clef uses `api.cloudflare.com`, and the OpenAI classifier uses `api.openai.com`. The default Ollama endpoint is local. If you change its endpoint to another host, text goes there. `off` disables classifier traffic. In every case, Codex's coding requests still go to the OpenAI ChatGPT backend.

Provider retention and training policies are outside the router's control. Check the selected provider's terms before sending private work.

Failure rules: one routing ask gets up to two attempts inside `timeoutMs`. Ollama can also send a separate activity request within that same deadline. It gets one attempt. Three consecutive failures pause classification for 60 seconds. A missing key or cancelled call does not count as a failure. One ask runs at a time.

A queued ask waits for that single slot. `classifier.Health.QueueWait` records the most recent wait before slot acquisition, and `QueueTimeouts` counts asks whose own deadline expired while queued; a cancelled ask is not counted. The client logs `classifier-queue-timeout` with the wait duration. `Health.Latency` and `Advice.Latency` start after the slot is acquired, so they exclude queue wait. Queue observability does not change the one-slot limit, retries, breaker, or decision behavior.

When a decision fails or times out, that request is forwarded unchanged unless a context-fit fallback or a queued or expiring one-turn effort adjustment applies. The router's decision deadline is the classifier timeout plus 200 ms. Explicit pins and the context guard can still affect other requests while classification is off.

### consultant

The Consultant is a separate, manual, tool-less Responses API call. It sends only the JSON question and evidence supplied to `codex-router consult`. It does not read the current session, conversation history, or files. It is disabled unless `enabled` is `true`. The optional routing preview requires an adviser declared above the current model in `routes` and present in the live Codex catalog with a compatible context window. The manual command has no such requirement.

```json
{
  "consultant": {
    "enabled": true,
    "endpoint": "https://api.example.com/v1/responses",
    "model": "adviser-model",
    "keyEnv": "ADVISER_API_KEY",
    "envFile": "~/.config/codex-router/.env",
    "maxUsd": 0.30,
    "inputUsdPerMillion": 2.0,
    "outputUsdPerMillion": 10.0
  }
}
```

| Field | Meaning |
| --- | --- |
| `enabled` | Enables the explicit manual command. Defaults to `false`. |
| `endpoint` | Complete Responses API URL. Remote endpoints require HTTPS. HTTP is accepted on loopback for local fixtures. Userinfo, query strings, fragments and credential placeholders are rejected. |
| `model` | Adviser model sent to the endpoint. |
| `keyEnv` | Optional environment variable holding the separate adviser credential, sent only as an Authorization bearer header. |
| `envFile` | Optional private dotenv file for `keyEnv`, absolute or `~/` path. It must not be readable by group or others. |
| `timeoutMs` | Request timeout, default 30000 ms. |
| `maxPacketChars` | Maximum scrubbed packet size in characters, default 12000. |
| `maxOutputTokens` | Requested output token ceiling, default 1500. |
| `maxUsd` | Positive preflight list-price estimate limit. Required when enabled. |
| `inputUsdPerMillion` | Positive adviser input price per million tokens. Required when enabled. |
| `outputUsdPerMillion` | Positive adviser output price per million tokens. Required when enabled. |

The command expects one JSON object on stdin with a non-empty `question` string and an optional `evidence` string. The input is capped at 64 KiB. It masks common credential patterns, labels evidence as untrusted, clips the combined packet and sends `store: false`, `tools: []`, and the configured output limit. The estimate treats every UTF-8 byte in the scrubbed packet, prompt framing and configured maximum output as a token for a conservative preflight. A request above `maxUsd` is skipped before sending. Provider usage, when returned, produces a separate observed list-price estimate. Neither estimate is a bill or a guaranteed spending cap. The advice and receipt are written locally to stdout and stderr. The advice is not attached to an active Codex turn. Manually supplied evidence may contain private code and is sent to the configured endpoint. Credential masking cannot guarantee that all secrets are removed.

### context

| Field          | Default | Meaning                                                              |
| -------------- | ------- | -------------------------------------------------------------------- |
| `recentTurns`  | 6       | User or assistant text messages sent to the classifier (min 1).      |
| `maxTextChars` | 1200    | Each text is clipped to this many characters before sending (min 1). |

Set both low to send less text to a hosted classifier.

### cache

Codex's prompt cache is per model and ignores effort. A model counts as warm from its last response until `ttlMs - warmMarginMs` has passed. A switch to a cold model writes the whole prefix uncached; that is the tax the policy prices. Need `ttlMs > 0` and `0 <= warmMarginMs < ttlMs`.

### proxy

`cacheDiagnostics` defaults to `false`. When enabled it writes a `cache-shape` debug record for sampled main-thread completions. A record compares the sent request with the previous completed request on that thread and model. It shows the first changed tracked setting or input item type, the common prefix length in items and cached input tokens. The comparison is limited to 512 input items and requests up to 8 MiB. Request text, tool names, cache keys, content hashes and thread or account identifiers are absent from these records.

`port`: 0 binds any free port once per session and keeps it for the session. A fixed port stops a second session from starting. The listener is always `127.0.0.1`. `codex-router proxy --port N` overrides it. A set-up home ignores it: `codex-router setup` picks the home's port once and stores it in the home's state dir.

`upstream`: the backend the proxy forwards to. Unset, it is `https://chatgpt.com/backend-api/codex`. Set it to send routed requests through a gateway that proxies the same Codex API, for example one your organization requires:

```json
{ "proxy": { "upstream": "https://gateway.example.com/chatgpt/backend-api/codex" } }
```

The value must be an `https` URL with a host and no credentials, query or fragment. The proxy forwards Codex's headers unchanged, so **the gateway receives your ChatGPT credentials**: set only a host you trust with them. The router still picks the model and effort; the gateway sees the request after the rewrite. A set-up home's edge service reads this when it starts, so restart the service after a change. Use this when your organization requires a gateway: the router can sit in front of it. It cannot replace a `model_provider` that managed configuration forces; see [Use a managed gateway](user-guide.md#use-a-managed-gateway) for the steps and limits.

## model_context_window

Advice only. The router never edits this key: `codex-router setup` changes `config.toml` only inside its own marked blocks.

The fit guard uses Codex's `model_context_window` when set. For each model, it caps the setting at the advertised `max_context_window` when available, then applies the model's effective context percentage. With no override it uses the catalog's base window and effective percentage.

The launcher reads the private app-server's effective configuration for the launch directory at startup. Whole-home mode and the standalone proxy read the top-level value in that Codex home's `config.toml` at startup. Once a successful response measures an unchanged input prefix, the fit estimate uses that measured total plus appended content. Otherwise it uses the conservative full-body estimate. An effort-only change on the current model keeps its native context policy. See [context fit](architecture.md#from-request-to-route).

## Environment

| Variable                                                                                                    | Used for                                                                                                                                                                                                                                                                                             |
| ----------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `CODEX_ROUTER_CONFIG`                                                                                       | Config path.                                                                                                                                                                                                                                                                                         |
| the classifier's `keyEnv` (`TYPESAFE_API_KEY`) and endpoint `{NAME}` placeholders (`CLOUDFLARE_ACCOUNT_ID`) | Classifier bearer key and endpoint values.                                                                                                                                                                                                                                                           |
| `CODEX_HOME`                                                                                                | Where `models_cache.json` is read from, read-only (default `~/.codex`). Also the session's home in the panel, and the default `--home` of `setup`, `service` and `ctl`.                                                                                                                              |
| `XDG_CONFIG_HOME`, `XDG_STATE_HOME`, `XDG_RUNTIME_DIR`, `TMPDIR`                                            | Config, logs, session registry and runtime dir locations; `XDG_CONFIG_HOME` also places the systemd user units, and `TMPDIR` holds a brain's sockets when the state dir path is too long. Services do not see them, so `codex-router setup` writes the config path and the state dir into the units. |
| `CODEX_ROUTER_CONTROL`                                                                                      | Set by the launcher for Codex and the hook: the session's control socket.                                                                                                                                                                                                                            |
| `CODEX_ROUTER_BIN`                                                                                          | The binary the Codex plugin runs, before the one `codex-router setup` recorded in `<home>/codex-router.env` and before `PATH`.                                                                                                                                                                       |
| `CODEX_THREAD_ID`                                                                                           | Set by Codex for its shell commands. `codex-router ctl` acts on that thread's session.                                                                                                                                                                                                               |
| `LISTEN_PID`, `LISTEN_FDS`, `LISTEN_FDNAMES`                                                                | Set by systemd for the edge: the provider port's socket.                                                                                                                                                                                                                                             |
