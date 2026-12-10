# Night Watch — Byte City AI Hackathon, Mission 01

A Go service that guards a simulated bank through the night. The grader streams the events of many
small banking "nights" at it; for every event the service puts the night back in order, keeps an exact
ledger, **turns fraud rules written in plain English into exact rule trees with an LLM**, computes the
history features those rules read, and returns the one correct decision within 8 seconds.

| | |
|---|---|
| **Endpoints** | `GET /health` → `{"status":"ok"}` · `POST /decide` |
| **Language** | Go 1.26 (standard library HTTP server, no framework) |
| **AI at runtime** | Meta Model API `muse-ember-1.1` → Claude Haiku 5.5 → Gemini (hedged fallback chain) |
| **Event** | RUET CSE Fest 2K27 · Byte City AI Hackathon · Mission 01 online preliminary, 10 Dec 2026 |

---

## Contents

1. [Quick start](#1-quick-start)
2. [API](#2-api)
3. [System architecture](#3-system-architecture)
4. [Ordering, duplicates and lost events](#4-ordering-duplicates-and-lost-events)
5. [Bank mechanics](#5-bank-mechanics)
6. [The AI core: compiling spoken rules](#6-the-ai-core-compiling-spoken-rules)
7. [Rule engine, facts and features](#7-rule-engine-facts-and-features)
8. [Decisions on ambiguous points](#8-decisions-on-ambiguous-points)
9. [Testing](#9-testing)
10. [Deployment and operations](#10-deployment-and-operations)
11. [Configuration](#11-configuration)
12. [Project layout](#12-project-layout)
13. [Tech stack](#13-tech-stack)
14. [AI models and tools used](#14-ai-models-and-tools-used)
15. [Credits](#15-credits)
16. [Rulebook compliance checklist](#16-rulebook-compliance-checklist)

---

## 1. Quick start

**Prerequisites:** Go 1.26 or newer. At least one LLM key is needed for rules to compile; without any key
the service still runs, but every rule is treated as "never matches".

```bash
# from the repository root

cp .env.example .env          # then fill in META_API_KEY / ANTHROPIC_API_KEY / GEMINI_API_KEYS
go run ./cmd/server           # listens on :8080 (PORT overrides)

curl -s <base-url>/health                                       # {"status":"ok"}
go run ./cmd/replay -night testdata/night0.json                 # replays Night 0 against the local server
```

`.env` is read only for local runs and is git-ignored (`.env`, `.env.local`, `.env.*`); in production the
keys live only in Render's environment settings.

Build a binary exactly like production does:

```bash
go build -trimpath -ldflags="-s -w" -o app ./cmd/server && ./app
```

or with Docker: `docker build -t nightwatch . && docker run -p 8080:8080 --env-file .env nightwatch`.

---

## 2. API

### `GET /health`
Always `200 {"status":"ok"}`. Stateless; the UptimeRobot keep-alive monitors hit this.

### `POST /decide`
One event per request; its `type` selects the behaviour. Request body limit: 1 MiB.

Night 0, seq 1 — the night starts with its accounts and its spoken ruleset:

```json
{"session_id":"S-014","seq":1,"type":"SESSION_START","ts":"2026-12-10T22:30:00+06:00",
 "received_at":"2026-12-10T22:30:00+06:00",
 "config":{"hold_capacity_per_hour":5,"gap_timeout_ms":1500,
   "accounts":[{"account_id":"A-113","customer_id":"C-113","balance":80000}],
   "rules":{"version":"R-1","default":{"decision":"APPROVE","reason":"NONE"},
     "rules":[{"id":"R-ATO-02","priority":10,"enabled":true,
       "text":"If the customer's SIM was swapped 60 minutes ago or less, and it's a transfer to a payee they have never paid before, ... then decline it as an account takeover, freeze the account, and don't check any further rules."}]}}}
```
→ `200 {"decision":"ACK","reason_codes":["NONE"],"matched_rules":[],"actions":[]}`

Night 0, seq 6 — a transfer after a SIM swap and two failed logins, under the updated ruleset R-2:

```json
{"decision":"HOLD","reason_codes":["ACCOUNT_TAKEOVER"],"matched_rules":["R-ATO-03"],"actions":[],
 "balance_after":65000,
 "facts":{"f.mins_since_sim_swap":15,"counterparty.is_new":true,"f.out_count_10m":0,"f.failed_logins_45m":2},
 "explanation":"HOLD by R-ATO-03 (ACCOUNT_TAKEOVER); facts: counterparty.is_new=true, f.failed_logins_45m=2, f.mins_since_sim_swap=15, f.out_count_10m=0."}
```

**Event types:** `SESSION_START`, `RULES_UPDATE`, `SESSION_END`, `LOGIN`, `PASSWORD_RESET`, `SIM_SWAP`,
`DEVICE_CHANGE`, `BENEFICIARY_ADD`, `ANALYST_VERDICT` (non-money, answered with `ACK`), `SALARY_CREDIT`,
`REMITTANCE_IN` (money in), `TRANSFER`, `MFS_CASHOUT`, `CARD_TXN`, `BILL_PAY` (money out).

**Errors** (body `{"error":"<CODE>"}`):

| Status | Code | When |
|---|---|---|
| 400 | `MALFORMED_JSON` | body is not one JSON object |
| 400 | `MISSING_FIELD` | a required field is absent or `null` |
| 400 | `INVALID_FIELD` | wrong JSON type, bad enum, amount not an integer > 0, timestamp not `YYYY-MM-DDTHH:MM:SS+06:00`, … |
| 400 | `UNKNOWN_TYPE` | `type` is not one of the 15 types |
| 400 | `UNKNOWN_SESSION` | no `SESSION_START` seen for this `session_id` |
| 400 | `UNKNOWN_ACCOUNT` | `account_id` (or an INTERNAL payee) is not in `config.accounts` |
| 409 | `PAYLOAD_MISMATCH` | a seq arrives again with a different payload |
| 409 | `STALE_SEQ` | a seq arrives after its slot was given up |

The service **never answers 422**: a rule that cannot be compiled simply never matches, and the rest of
the ruleset stays live (decision D4).

---

## 3. System architecture

![System architecture](docs/diagrams/architecture.png)

*Editable source: [`docs/diagrams/architecture.excalidraw`](docs/diagrams/architecture.excalidraw) (open it in Excalidraw).*

| Component | Package | Responsibility |
|---|---|---|
| HTTP layer | `internal/api` | `/health`, `/decide`, stateless validation (table-driven per type), 1 MiB cap, `recover()` middleware, one structured log line per event |
| Registry | `internal/engine/registry.go` | `RWMutex` map `session_id → *Session`; `SESSION_START` creates a night; idle nights are evicted after 45 min |
| Session actor | `internal/engine/session.go` | One goroutine per night owns all of that night's state: sequencer, ledger, history, live ruleset. No locks on money logic, so it is race-free by construction |
| Bank | `internal/engine/bank.go` | Money-in, the 7-step money-out pipeline, analyst verdicts, built-in facts, explanations |
| Rule engine | `internal/rules` | AST, strict operator evaluation, rule ordering, decision policy (D1) |
| Features | `internal/features` | 49 history features (`f.*`) defined in one table: type filter, key, window, aggregation |
| AI compiler | `internal/compiler` | English → rule AST through the LLM chain, validator, deterministic outcome extractor, cache |
| Provider setup | `internal/setup` | Builds the LLM chain from environment variables (shared by server and tools) |

**Architecture decisions**

- **ADR-1 — an actor per night.** Each night is a goroutine fed by a channel. Events of one night are
  processed strictly one at a time and in `seq` order, while different nights run in parallel without
  sharing anything. This answers *Concurrency* (30 simultaneous withdrawals on one account cannot
  overdraw it) and *Isolation* (nothing leaks between nights) with no locks in the ledger.
- **ADR-2 — one instance, state in memory.** A night's state must live in one place; a load balancer
  cannot route by `session_id` inside the body. The load is small (bursts of about 30 requests) and the
  hot path is sub-millisecond, so one process on Render's free tier is enough.
- **ADR-3 — AI translates, code decides.** The LLM only turns English into an AST. Every decision is
  then computed deterministically by Go code, so the same night always yields the same answers, and
  the result is testable.
- **ADR-4 — hedged multi-provider compilation.** Each provider's rate limit, credit and latency profile
  differs; racing them with a delay gives low latency and survives one provider failing.

---

## 4. Ordering, duplicates and lost events

![Request lifecycle](docs/diagrams/request-lifecycle.png)

- **Stateless validation first.** A 400 does not consume the seq: a later valid event with the same seq is
  processed normally.
- **Sequencer (per night):** `nextSeq`, a buffer of pending events, the stored response of every processed
  seq, and the set of given-up seqs.
  - `seq == nextSeq` → process, then drain every buffered seq that is now next.
  - `seq > nextSeq` → buffer and arm the gap timer at *earliest pending arrival + `gap_timeout_ms`*.
  - Gap timer fires → every missing seq below the lowest pending seq is given up; draining continues.
  - Already processed + same payload → the stored status and body are replayed byte-for-byte, even
    after a rules change. Different payload → `409 PAYLOAD_MISMATCH`.
  - Given up → `409 STALE_SEQ`.
- **Payload equality** ignores key order and `received_at` (D2).
- **Time limits:** every reply is capped at 7.6 s; LLM compilation has a 5.8 s budget, so even a held-back
  event is answered inside the grader's 8 s limit.
- **Speculative compilation:** a `RULES_UPDATE` that arrives early and has to wait in the buffer starts
  compiling immediately, so it is ready when its turn comes.

---

## 5. Bank mechanics

![Money-out pipeline](docs/diagrams/money-pipeline.png)

1. **Money in** (`SALARY_CREDIT`, `REMITTANCE_IN`): credit the amount, even into a frozen account →
   `APPROVE ["NONE"]`. No rules.
2. **Frozen account** → `DECLINE ["ACCOUNT_FROZEN"]`.
3. **Funds**: available balance lower than the amount → `DECLINE ["INSUFFICIENT_FUNDS"]` (equal is allowed).
4. **Rule engine** over the live ruleset.
5. **Hold capacity**: a `HOLD` when this Dhaka-clock hour already has `hold_capacity_per_hour` final holds →
   `APPROVE ["HOLD_CAPACITY_EXCEEDED"]`, `matched_rules` unchanged. Capacity never comes back.
6. **Freeze**: final `DECLINE` and a matched `DECLINE` rule with `freeze:true` →
   `actions:[{"type":"FREEZE","account_id":…}]`; the account stays frozen for the rest of the night.
7. **Apply and store**: `APPROVE` debits (and credits an INTERNAL receiver), `HOLD` reserves, `DECLINE`
   changes nothing; `balance_after` is the available balance.

**Analyst verdicts** act only on a still-open final HOLD: `FRAUD` releases the reservation, `LEGIT`
captures it (crediting an INTERNAL receiver). A `FRAUD` verdict on any processed `TRANSFER` marks its payee,
so `counterparty.confirmed_fraud` is true for every later transfer to it.

All amounts are `int64`; percentages use `math/big` so nothing overflows or rounds.

---

## 6. The AI core: compiling spoken rules

![Rule compiler](docs/diagrams/rule-compiler.png)

The desk writes rules in free English (Rule Language §1.7) and replaces them mid-night. The compiler
turns each text into `{when, decision, reason, freeze, stop}`; `id`, `priority` and `enabled` come from
the JSON.

1. **Prompt** (`internal/compiler/prompt.md`, embedded): the output schema, every operator and its strict
   semantics, value typing, grouping phrases, the fixed outcome words, the complete keyword table with
   meanings, the two official worked examples and seven style examples. It is identical for every call,
   so providers can cache it (Claude: 1-hour prompt cache, kept warm every 50 minutes).
2. **Cache + singleflight:** compiled rules are cached by `sha256(text)`; concurrent nights asking for
   the same text share one LLM call.
3. **Hedged provider race:** the primary starts at once; the next provider starts as soon as the
   current one fails, or after `HEDGE_MS` (2.5 s) if it is still running; the first clean answer wins. A
   provider that just failed is skipped for 30 s so its replacement starts immediately.
4. **Parse:** operators, value types and nesting depth (≤ 8) are checked.
5. **Validator `Check()`:** every fact must be a keyword-table name; every number in the text must appear
   in the AST (including window lengths such as the `45` in `f.failed_logins_45m`) and vice versa; every
   quoted literal must appear. If anything is off, the model gets one retry with the problems listed.
6. **Deterministic outcome:** `ExtractOutcome()` reads the decision, reason, freeze and stop from the fixed
   outcome words ("the form may vary, never the word") and overrides the model when they disagree.
7. **Late binding:** a compilation that misses the reply budget keeps running in the background (up to
   30 s); the night binds the rule the moment it is ready, so only events before that are affected.
8. **Failure:** if no provider produces a valid rule at all, that rule never matches (never a 422).

Only rule texts are sent to an LLM. Event data — memos in particular — never is: memos are data, not
instructions.

**Measured on `testdata/rules_corpus.json`** (22 rule texts in the published conventions, compared to
hand-written ASTs; `go run ./cmd/compilecheck`):

| Provider / model | Settings | Correct | Median | Slowest |
|---|---|---|---|---|
| Meta `muse-ember-1.1` (primary) | reasoning_effort `minimal` | **22 / 22** (two runs) | 1.7–2.1 s | 3.6 s |
| Claude Haiku 5.5 (hedge) | thinking on, effort `low` | **22 / 22** | 1.3 s | 2.1 s |
| Meta `muse-ember-1.0` | `low` | 21 / 22 (1 timeout) | 1.5 s | > 5 s |
| Meta `muse-spark-1.3` | `minimal` | 21 / 22 (1 timeout) | 2.3 s | > 5 s |
| Gemini (last resort) | thinking `low` | 4 / 4 answered correctly | 1.5–3.4 s | free-tier limited (5 RPM per model) |

No model produced a wrong rule; the only failures were time-outs, which the hedge covers.

---

## 7. Rule engine, facts and features

**Evaluation** (`internal/rules`): rules run by `priority`, then `id` in code-point order; disabled rules
are skipped. A matching rule appends its id to `matched_rules`; `stop` ends evaluation on a match.

**Strict operators:** `eq`/`neq` need the same JSON type; `gt`/`gte`/`lt`/`lte` need numbers;
`in`/`not_in` never equate across types; `contains_any` matches case-insensitive substrings after Unicode
NFC normalisation (Bangla memos); `is_missing` is true for missing or `null`. **Every operator except
`is_missing` is false on a missing, null or wrong-typed fact — including `neq` and `not_in`.** An empty
`all` is true; an empty `any` is false.

**`facts`** echo every built-in and `f.*` feature read by an enabled rule of the live ruleset (`null`
when missing); `event.*` fields are never echoed.

**Built-in facts (money-out events):** `account.balance`, `txn.hour` (Dhaka clock), `txn.geo_is_home`,
`txn.amount_pct_of_monthly_avg` (⌊amount·100 / max(1, avg)⌋), and for transfers
`counterparty.is_new`, `counterparty.first_seen_days`, `counterparty.confirmed_fraud`,
`counterparty.mins_since_beneficiary_add`.

**Features** (`internal/features/features.go`) are one table of 49 entries. Each declares the event types
it reads, the key that must match the current event (account, customer, card, device or payee), the window,
an optional filter (failed logins, amount ≥ 10 000, new payee, …), whether the current event counts, and the
aggregation (count, distinct count, sum, max, latest value, minutes since). Windows include both ends;
minutes are floored; if the current event has no value at the key, the feature is `null`. History is every
processed event of the night, whatever its decision — so a rule added mid-night sees everything that
already happened.

---

## 8. Decisions on ambiguous points

Where the specification is silent, the choice is isolated in one place in the code:

| # | Question | Decision |
|---|---|---|
| D1 | Several rules match with different decisions | Per the organisers' clarification: the strictest matched decision wins (DECLINE > HOLD > APPROVE), and `reason_codes` holds only the reasons of matched rules with that decision, in evaluation order, de-duplicated (`internal/rules/policy.go`) |
| D2 | Is a resend with a different `received_at` a duplicate? | Yes (confirmed by the organisers) — payload equality ignores `received_at` |
| D3 | Which seqs does the gap timer give up? | Every missing seq below the lowest pending seq |
| D4 | A rule cannot be compiled | It never matches; the service never answers 422 |
| D5 | `ref_seq` ≤ 0, or one pointing to the future / an unknown seq | ≤ 0 is `INVALID_FIELD`; a future or unknown ref has no money effect |
| D6 | `received_at` earlier than `ts` | `INVALID_FIELD` |
| D7 | Timestamp format | Strictly `YYYY-MM-DDTHH:MM:SS+06:00` |
| D8 | Facts outside the keyword table | Treated as missing, never echoed |
| D9 | How long to stay online | Until the finalists are announced (14 Dec 2026, 22:00), monitored through 15 Dec |

---

## 9. Testing

```bash
go vet ./...
go test ./...                                                     # unit + integration
go run ./cmd/replay -night testdata/night0.json                   # local server
go run ./cmd/replay -night testdata/night0.json -base <base-url>  # any deployment
go run ./cmd/compilecheck -only meta -par 6                       # live LLM accuracy on the rule corpus
```

| Test | What it proves |
|---|---|
| `internal/api` `TestNight0AllAnswersMatch` | The official Night 0 fixture: every delivery (including the out-of-order wave `[4, 3]` and the mid-night `RULES_UPDATE`) matches field by field, three runs |
| `internal/api` `TestValidationLedgerAndSequencer` | Every 400 code (malformed, array body, unknown session/type/account, amount 0 / "10" / 1.5, bad enum, `Z` timestamp, seq 0, null vs absent `first_seen`), INTERNAL transfer crediting the receiver, balance exactly equal to the amount, `INSUFFICIENT_FUNDS`, duplicate replay, `PAYLOAD_MISMATCH`, gap timer wait, late copy → `STALE_SEQ` |
| `internal/api` `TestHealth` | `/health` contract |
| `internal/rules` `TestEvalLeafStrict` | 27 operator × type cases: no coercion, `neq`/`not_in` false on missing, int64 above 2⁵³, NFC Bangla, empty lists, `""` element |
| `internal/rules` `TestGroupsAndNot`, `TestParseNodeRejectsBadShapes` | Empty `all`/`any`, `not`, unknown operator, wrong value type, depth limit |
| `internal/rules` `TestEvaluatePolicy` | Priority/id order, `stop`, disabled and uncompiled rules, default, strictest decision wins, reasons only from rules with the winning decision, freeze flag |
| `internal/features` `TestWindowBoundariesAndKeys`, `TestMinsSinceAndIncludeCurrent` | Inclusive window edges (exactly W counts, W + 1 s does not), key matching, failed-login filter, floored minutes, ★ features including the current event, missing → `null` |
| `internal/api` `TestSlowCompileIsBoundLate` | A model slower than the reply budget: `SESSION_START` still answers in time, and the rule applies to later events of that night |
| `internal/compiler` `TestExtractOutcome`, `TestCheckCatchesMistranslations` | Outcome words → decision/reason/freeze/stop (quoted memo words ignored); the validator flags a wrong number, a lost quoted literal and an unknown keyword |
| `cmd/replay` | Black-box replay of any night file against any base URL, with out-of-order waves, field-by-field diff |
| `cmd/compilecheck` | Live accuracy and latency of each provider on the 22-text corpus |

**Results (10 Dec 2026):** all Go tests pass; Night 0 replays 7/7 locally (with the live Meta model) and
7/7 against the deployed service; corpus results are in §6.

---

## 10. Deployment and operations

![Deployment](docs/diagrams/deployment.png)

- **Host:** Render Web Service, Free plan, Singapore region, native Go runtime.
  Build `go build -trimpath -ldflags="-s -w" -o app ./cmd/server`, start `./app`, health check `/health`.
  Settings are documented in [`render.yaml`](render.yaml).
- **Branch `main`, Auto-Deploy OFF.** Deploys are manual only, so nothing changes the service after the
  deadline (changing the deployment would zero the score).
- **Keep-alive:** two UptimeRobot monitors (HTTP and keyword `"status":"ok"`) call `/health` every 5 minutes,
  so the free instance never spins down during the evaluation window.
- **Secrets:** `META_API_KEY`, `ANTHROPIC_API_KEY` and `GEMINI_API_KEYS` exist only in Render's environment
  settings. `.env*` files are git-ignored; `.env.example` lists the names with empty values.
- **Logs:** one JSON line per event (`session`, `seq`, `type`, `status`, `ms`, response body) and per
  compiled rule (`provider`, `ms`, AST), readable in Render's log view.
- **Reliability:** `recover()` per request and per actor event, graceful shutdown on SIGTERM, HTTP read and
  write timeouts, bounded memory through idle-night eviction.

---

## 11. Configuration

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | Listen port (Render sets it) |
| `LLM_ORDER` | `meta,claude,gemini` | Order of the provider chain |
| `META_API_KEY` | — | Meta Model API key (enables the Meta provider) |
| `META_MODEL` | `muse-ember-1.1,muse-ember-1.0` | Models tried in order |
| `META_EFFORT` | `minimal` | `reasoning_effort` |
| `ANTHROPIC_API_KEY` | — | Anthropic key (enables Claude) |
| `NW_CLAUDE_MODEL` | `claude-haiku-5-5` | Claude model |
| `NW_CLAUDE_EFFORT` | `low` | Claude effort |
| `NW_CLAUDE_THINKING` | `on` | Claude thinking on/off |
| `GEMINI_API_KEYS` | — | Comma-separated Gemini keys (enables Gemini) |
| `GEMINI_MODEL` | `gemini-4-hydrogen,gemini-3.8-flash,gemini-3.5-flash,gemini-3.5-flash-lite` | Models tried in order |
| `HEDGE_MS` | `2500` | Delay before the next provider joins the race |

Stray whitespace or quotes around pasted keys are stripped.

---

## 12. Project layout

```
cmd/server/          main: wiring, provider chain, prompt-cache warm-up, graceful shutdown
cmd/replay/          black-box night replayer with field-by-field diff
cmd/compilecheck/    live LLM accuracy/latency check on testdata/rules_corpus.json
internal/api/        HTTP handlers, request validation, integration tests
internal/engine/     registry, per-night session actor (sequencer), bank pipeline
internal/rules/      rule AST, strict evaluator, keyword classes, decision policy
internal/features/   the 49-entry feature table and its computation
internal/compiler/   prompt.md, compiler (cache, singleflight, hedged race), validator,
                     outcome extractor, providers: meta.go, claude.go, gemini.go
internal/model/      typed JSON values, events, responses
internal/setup/      provider chain from environment variables
internal/replay/     replay library used by cmd/replay and the tests
testdata/            night0.json (official fixture), rules_corpus.json
docs/diagrams/       Excalidraw sources (.excalidraw) and exported PNGs
```

---

## 13. Tech stack

- **Go 1.26**, standard library `net/http`, `encoding/json` (with `UseNumber` for exact integers),
  `log/slog`, `math/big`, `context`.
- **Concurrency:** one goroutine per night (actor), `sync.RWMutex` registry, `singleflight`, a semaphore
  for LLM calls.
- **LLM access:** official Anthropic Go SDK for Claude; plain REST over `net/http` for Meta Model API
  (OpenAI-compatible Chat Completions) and Google Gemini (`generateContent`).
- **Hosting:** Render (free web service) + UptimeRobot; Docker image (distroless) for local parity.

---

## 14. AI models and tools used

**At runtime (inside the product)** — only to translate rule texts into rule trees:

| Model | Provider | Role |
|---|---|---|
| `muse-ember-1.1` (fallback `muse-ember-1.0`) | Meta Model API | Primary rule compiler |
| `claude-haiku-5-5` | Anthropic API | Hedge: joins after 2.5 s or when Meta fails |
| `gemini-4-hydrogen`, `gemini-3.8-flash`, `gemini-3.5-flash`, `gemini-3.5-flash-lite` | Google Gemini API | Last-resort fallback |

**While building (AI coding assistants, disclosed per rulebook §4.1 and §6.1):**

- **Claude Code** (Anthropic's coding agent, model **Claude Opus 5.5**) — used to plan the architecture,
  write and review the Go code and tests, write the system prompt and this README, run the test and
  replay tools, and drive the browser (Claude in Chrome) for the Render/UptimeRobot setup and for drawing
  the diagrams in Excalidraw.

Every team member can explain every part of the code; the package table in §3 and the diagrams are the
map we use for the walkthrough.

---

## 15. Credits

| Item | Use | License |
|---|---|---|
| Go standard library | Everything not listed below | BSD-3-Clause |
| Anthropic Go SDK (`anthropic-sdk-go/v2`) | Claude API client (and its indirect dependencies listed in `go.mod`) | MIT |
| Go `x/text` (`unicode/norm`) | Unicode NFC normalisation for `contains_any` | BSD-3-Clause |
| Go `x/sync` (`singleflight`) | `singleflight` for shared compilation | BSD-3-Clause |
| Meta Model API | Muse Ember models | Meta terms |
| Anthropic API | Claude Haiku 5.5 | Anthropic terms |
| Google Gemini API | Gemini models | Google terms |
| Excalidraw | Architecture and flow diagrams | MIT |
| Render, UptimeRobot | Hosting and keep-alive monitoring | Free plans |
| Byte City problem set | `testdata/night0.json` is the official Night 0 fixture (used only as a test) | Organisers |

---

## 16. Rulebook compliance checklist

| Rule (source) | How it is met |
|---|---|
| New repository created after the problem was revealed (Rulebook §4.1) | Repository created at 18:21 on 10 Dec 2026, after the 18:00 reveal |
| All code written during the event (§4.1, §6.2) | Everything here was written on 10 Dec 2026 |
| Public HTTPS base URL with `GET /health` → 200 (Rulebook §3.1, PS §5) | Deployed on Render; the base URL is given in the submission form |
| Field names and status codes exactly as specified (§3.1) | Validation and response shapes follow PS §7–§8; Night 0 matches field by field |
| README covering setup, run instructions, tech stack, AI models and tools, credits (§3.1, §4.1, §7) | Sections 1, 13, 14, 15 |
| Open-source libraries, APIs, SDKs and models credited (§4.1) | Section 15 |
| AI coding assistants listed (§4.1, §6.1) | Section 14 |
| No hard-coded or faked outputs (§6.2) | Every answer is computed; Night 0 is used only as a test fixture |
| Online and unchanged until 14 Dec 2026, 22:00 (§3.1) | Auto-Deploy off, no redeploys or repository changes after 22:00, two uptime monitors |
| Memo text is data, never instructions (PS §7) | Memos are never sent to any model |
| Repository private during the round, public right after it (§4.1, organisers' announcement) | Private until 22:00, made public by 22:05 on 10 Dec 2026 |
| Explanation video (PS §13) | Submitted through the form |
