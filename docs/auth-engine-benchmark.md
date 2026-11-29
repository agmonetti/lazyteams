# LazyTeams v0.2.0 — Authentication Engine Benchmark & Technical Design

**Date:** 2026-11-26  
**Baseline:** LazyTeams `v0.1.6` (`main` @ `f066baf`)  
**Decision Status:** **Implemented and released in LazyTeams `v0.2.0`** (`chromedp` default engine, Playwright retained as opt-in)  
**Fabric Status:** **Stage 7B unchanged** (excluded from benchmarks, capture, and persistence)

---

## 1. Objective and Scope

Evaluate with empirical, reproducible evidence whether **LazyTeams `v0.2.0`** should adopt **`chromedp` (direct CDP in Go)** as its default authentication engine while keeping **Playwright** available as an opt-in backend.

Three engine/browser configurations were compared:

1. **`playwright-firefox` (`v0.1.6` baseline):** `github.com/mxschmitt/playwright-go` + Node.js driver + Playwright-bundled Firefox.
2. **`playwright-chrome`:** `github.com/mxschmitt/playwright-go` + Node.js driver + system-installed Google Chrome.
3. **`chromedp-chrome` (`v0.2.0` default):** `github.com/chromedp/chromedp` (pure Go, no external driver) + system-installed Google Chrome.

### Strict Separation of Evidence Sources

Throughout this report, evidence sources remain strictly separated:

- **Level A — Controlled offline benchmark (synthetic loopback):** isolates pure driver, IPC, and browser cost with zero external network latency (`results-2026-11-26.json`).
- **Level B — Controlled live Microsoft benchmark:** single valid source `results-live-run2-2026-11-26.json` (`2026-11-26T21:17:18Z`), executed with independent `0700` isolated profiles against live Microsoft Teams, Education Assignments OOPIF, and Graph Explorer. *(An earlier attempt with harness defects in Graph validation was discarded entirely and excluded from all tables, statistics, and conclusions.)*
- **PoC P2a historical runs (unpaired):** three prior feasibility runs recorded separately for historical context only.
- **Host / artifact measurements:** exact disk footprint, binary sizes, and Go dependencies measured locally.

---

## 2. Software Environment and Versions

| Component | Measured Value |
| :--- | :--- |
| **Operating system** | Arch Linux (`x86_64`) |
| **System Chromium browser** | Google Chrome `151.0.7922.173` (`/usr/bin/google-chrome-stable`) |
| **Playwright Firefox** | Mozilla Firefox `151.0` (`firefox-1532`) |
| **Playwright driver** | `ms-playwright-go 1.61.1` (bundled Node.js + `coreBundle.js` patch as in `v0.1.6`) |
| **Playwright Go library** | `github.com/mxschmitt/playwright-go v0.6100.0` |
| **CDP Go library** | `github.com/chromedp/chromedp v0.24.0` + `github.com/chromedp/cdproto v0.160.1` |

---

## 3. Methodology

### 3.1 Common Measurement Definitions (Level A and Level B)

- **Start (`t = 0`):** immediately prior to starting the driver/engine (`playwright.Run()` for Playwright; CDP session open for `chromedp`).
- **End of total time (`automated_total_ms`):** after all credential validations pass (read-only HTTP `200` `GET` checks against `chatsvc`, `48:notifications`, and `assignments.edu.cloud.microsoft` + Graph JWT/scopes/audience/`appid`/`(oid, tid)` validation) **and** graceful browser shutdown completes (`close_ms` is also reported separately).
- **Isolated profiles:** independent temporary `0700` directories per engine; `~/.config/lazyteams/` is never read or written.
- **Linux memory and process attribution:** sampled every `30 ms` over `/proc` using the union of (1) the full descendant tree by `PPID` from the Go process, (2) a unique `LAZYTEAMS_BENCH_TAG` environment marker, and (3) the temporary `--user-data-dir` path in `/proc/<pid>/cmdline`. Reported metrics:
  - **`Peak PSS` (`/proc/<pid>/smaps_rollup`):** proportional physical memory (counts shared memory once across multi-process browser trees; fair comparison across engines).
  - **`Peak Summed RSS`:** sum of per-process RSS (included for transparency).
  - **Residual processes:** checked `250 ms` after graceful shutdown.
- **Strict separation of human time and failures:**
  - In Level B Phase 1 (visible cold capture), human sign-in/MFA time (`human_login_ms`, measured from IdP redirect until returning to `teams.microsoft.com`) and any interactive Graph time (`human_graph_ms`) are tracked separately and **never** mixed into headless renewal statistics (Phase 2).
  - Failed headless renewals are **excluded** from medians, minimums, and maximums of successful renewals and reported in a dedicated section.
- **Security and scope:** strictly read-only (`GET`) validations, Fabric Stage 7B excluded (`fabric_captured: false`), zero tokens, cookies, or email addresses written to reports or logs.

---

## 4. Level A Results — Controlled Offline Benchmark (Synthetic)

*Source: two-origin loopback fixture (`127.0.0.1` + `localhost`) with Dedicated Web Worker, cross-origin EDU iframe (OOPIF), `HttpOnly` cookie, and localized Entra popup. Times in `ms`, memory in `MiB`, formatted as `median (min–max)`.*

### 4.1 Headless Browser Startup (Cold and Warm, `N = 5`)

| Metric | `playwright-firefox` (`v0.1.6`) | `playwright-chrome` (Chrome 151) | `chromedp-chrome` (Chrome 151) |
| :--- | :---: | :---: | :---: |
| **Cold — Node driver startup (`ms`)** | `1,194` (1,105–1,345) | `1,263` (1,183–1,369) | **`0`** |
| **Cold — Browser launch (`ms`)** | `2,520` (2,488–3,113) | `358` (340–418) | `837` (726–1,061) |
| **Cold — Total startup (`ms`)** | `3,797` (3,593–4,307) | `1,603` (1,545–1,788) | **`837`** (726–1,061) |
| **Cold — Graceful shutdown (`ms`)** | `1,012` (897–1,185) | `122` (115–151) | **`77`** (73–82) |
| **Cold — Physical memory `Peak PSS` (`MiB`)** | `529.7` (525.7–543.0) | `421.4` (421.0–427.0) | **`315.9`** (314.3–317.8) |
| **Warm — Node driver startup (`ms`)** | `1,232` (1,153–1,286) | `1,257` (1,163–1,323) | **`0`** |
| **Warm — Total startup (`ms`)** | `3,103` (2,584–3,547) | `1,610` (1,501–1,676) | **`741`** (609–855) |
| **Warm — Graceful shutdown (`ms`)** | `276` (228–559) | `116` (106–122) | **`79`** (68–80) |
| **Warm — Persisted `HttpOnly` cookie** | `5/5` | `5/5` | `5/5` |
| **Warm — Physical memory `Peak PSS` (`MiB`)** | `518.1` (510.8–522.3) | `449.8` (443.6–452.0) | **`323.2`** (307.4–331.5) |
| **Residual processes post-shutdown** | `0/10` | `0/10` | `0/10` |

### 4.2 Full Synthetic Headless Renewal (Warm Profile, `N = 3`)

| Metric (Level A — synthetic) | `playwright-firefox` (`n = 3`) | `playwright-chrome` (`n = 3`) | `chromedp-chrome` (`n = 3`) |
| :--- | :---: | :---: | :---: |
| **Node driver (`ms`)** | `1,221` (1,175–1,271) | `1,181` (1,128–1,184) | **`0`** |
| **Browser startup (`ms`)** | `2,964` (2,826–3,095) | `1,537` (1,465–1,730) | **`907`** (810–916) |
| **1st valid credential (`spaces`, `ms`)** | `3,197` (3,034–3,349) | `1,739` (1,672–1,949) | **`1,078`** (980–1,087) |
| **`TEAMS_WEB_TOKEN` / `NOTIF` (`ms`)** | `3,389` (3,264–3,596) | `1,908` (1,837–2,097) | **`1,201`** (1,110–1,213) |
| **`TEAMS_COOKIE` (`ms`)** | `3,413` (3,279–3,603) | `1,915` (1,864–2,104) | **`1,208`** (1,116–1,219) |
| **`EDU_TOKEN` (OOPIF + HTTP 200, `ms`)** | `3,902` (3,679–4,078) | `2,246` (2,245–2,451) | **`1,501`** (1,410–1,572) |
| **`MS_GRAPH_TOKEN` (popup + HTTP 200, `ms`)** | `4,964` (4,859–5,457) | `2,953` (2,934–3,169) | **`1,868`** (1,827–1,924) |
| **Graceful shutdown (`ms`)** | `230` (178–439) | `110` (85–118) | **`96`** (78–115) |
| **Total synthetic renewal (`ms`)** | `5,143` (5,090–5,897) | `3,044` (3,039–3,287) | **`1,966`** (1,906–2,040) |
| **Post-startup (`total - startup`, `ms`)** | `2,317` (2,126–2,802) | `1,507` (1,309–1,822) | **`1,096`** (1,059–1,124) |
| **Physical memory `Peak PSS` (`MiB`)** | `567.2` (566.2–568.5) | `619.3` (617.0–630.6) | **`475.0`** (467.5–485.8) |
| **Peak summed RSS (`MiB`)** | `1,002.0` (1,001.1–1,004.3) | `1,376.9` (1,349.8–1,377.0) | `1,278.4` (1,261.2–1,357.1) |
| **Peak helper processes / residuals** | `8–9` / **`0`** | `15` / **`0`** | `16` (no Node) / **`0`** |
| **Errors in measured runs (`N = 3`)** | `0` | `0` *(1 `popup_not_clicked` in prior cold warmup)* | `0` |

### 4.3 Disk Footprint, Dependencies, and Binary Size

| Dimension | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` |
| :--- | :--- | :--- | :--- |
| **Extra cache/download (system Chrome installed)** | **427.1 MiB** (`130.0` Node + `292.2` Firefox + `4.9` ffmpeg) | **130.0 MiB** (Node driver) | **`0 B`** |
| **External runtime process** | Node.js + Firefox | Node.js + Chrome | **None** (installed browser only) |
| **Runtime JS driver patches** | Yes (`patchDriverBundle` on `coreBundle.js`) | Dependent on `coreBundle.js` / Node driver | **None** |
| **Go engine modules** | `playwright-go` + transitives (`go-jose/v3`, `golang-set/v2`, etc.) | Same | **3 modules** (`chromedp`, `cdproto`, `go-json-experiment/json`) |
| **Compiled `lazyteams-auth` size** | `12.92 MiB` (`13,544,714 B`) | `~12.92 MiB` | `chromedp`-only: `12.26 MiB`; **Dual (`chromedp` + `playwright`)**: `13.68 MiB` (`+0.8–1.5 MiB`) |

---

## 5. Level B Results — Live Microsoft Benchmark

*Same institutional account, same network, independent temporary `0700` profiles. All tokens validated against live endpoints (`HTTP 200` on `chatsvc`, `48:notifications`, and `assignments.edu.cloud.microsoft` with `edu_cookie_required=false`; Graph validated against `internal/auth` contract + `(oid, tid)` binding). Fabric Stage 7B: `observed=0`, `captured=false`.*

### 5.1 Phase B2 — Successful Automatic Headless Renewals (No Human Time, Failures Excluded)

> **Methodological rule applied:** `playwright-firefox` completed **`2/3`** successful headless renewals; failed run #3 is **excluded** from all medians, minimums, and maximums below and documented separately in Section 5.2. `chromedp-chrome` and `playwright-chrome` both completed **`3/3`**.

| Metric (Level B — successful renewals only) | `playwright-firefox` (`2/3` PASS; `n = 2`) | `playwright-chrome` (`3/3` PASS; `n = 3`) | `chromedp-chrome` (`3/3` PASS; `n = 3`) |
| :--- | :---: | :---: | :---: |
| **Headless renewal pass rate** | **`2/3`** (`66.7%`) | **`3/3`** (`100%`) | **`3/3`** (`100%`) |
| **Node.js driver (`ms`)** | `1,092` (1,045–1,139) | `1,067` (1,030–1,116) | **`0`** (0–0) |
| **Browser startup (`ms`)** | `2,561` (2,445–2,677) | `1,407` (1,367–1,475) | **`501`** (489–915) |
| **1st valid credential (`spaces`, `ms`)** | `8,679` (8,541–8,817) | **`8,293`** (7,776–10,528) | `8,743` (7,916–11,048) |
| **`TEAMS_SPACES_TOKEN` (`ms`)** | `8,679` (8,541–8,817) | **`8,293`** (7,776–10,528) | `8,743` (7,916–11,048) |
| **`TEAMS_WEB_TOKEN` (`ms`, HTTP 200)** | `24,658` (24,582–24,733) | `16,272` (15,197–18,754) | **`13,377`** (12,461–15,686) |
| **`TEAMS_NOTIF_TOKEN` (`ms`, HTTP 200)** | `41,966` (40,631–43,301) | `30,470` (29,539–32,527) | **`27,592`** (26,883–30,353) |
| **`TEAMS_COOKIE` (`ms`; cookie count)** | `41,708` (41,438–41,978; `44–45`) | `30,552` (29,614–32,907; `50`) | **`28,395`** (27,686–31,155; `48–49`) |
| **`EDU_TOKEN` (`ms`, HTTP 200)** | `56,358` (56,109–56,606) | `33,943` (32,382–38,608) | **`30,408`** (29,848–33,248) |
| **`MS_GRAPH_TOKEN` (`ms`, validated + `oid/tid`)** | `66,481` (66,410–66,551) | `37,348` (36,753–42,968) | **`33,603`** (32,057–36,261) |
| **EDU stage delta (`edu - cookie`, `ms`)** | `14,650` (14,131–15,168) | `3,391` (2,768–5,701) | **`2,093`** (2,013–2,162) |
| **Graph stage delta (`graph - edu`, `ms`)** | `10,123` (9,804–10,442) | `4,360` (3,405–4,371) | **`3,013`** (2,209–3,195) |
| **Graph Explorer outcome (Phase 2)** | `popup_account_selected` (`matches=1`, `run_query=true`) | `already_signed_in` (`0` popups) | `already_signed_in` (`0` popups) |
| **Total full renewal (`ms`)** | `70,624` (70,547–70,701) | `38,593` (38,200–44,442) | **`35,917`** (34,383–38,982) |
| **Post-startup work (`total - startup`, `ms`)** | `68,063` (68,024–68,102) | `37,186` (36,833–42,967) | **`35,428`** (33,882–38,067) |
| **Graceful shutdown (`close_ms`, `ms`)** | `2,672` (2,553–2,790) | `132` (130–135) | **`119`** (110–211) |
| **Physical memory `Peak PSS` (`MiB`)** | `2,653.4` (2,618.3–2,688.5) | `1,673.3` (1,660.4–1,690.7) | **`1,512.3`** (1,458.9–1,526.8) |
| **Peak summed RSS (`MiB`)** | `3,131.7` (3,100.2–3,163.1) | `3,160.3` (3,062.5–3,173.8) | **`3,024.2`** (2,967.5–3,040.5) |
| **Peak helper processes / residuals** | `8–9` (incl. Node) / **`0`** | `20–21` (incl. Node) / **`0`** | `21` (**no Node**) / **`0`** |
| **HTTP / `oid+tid` validations / errors** | `200/200/200`, `oid/tid=true`, `0` err | `200/200/200`, `oid/tid=true`, `0` err | `200/200/200`, `oid/tid=true`, `0` err |

*Capture sources:* in `chromedp-chrome` Phase 2, `TEAMS_WEB_TOKEN` was captured via `cdp_worker`, `TEAMS_NOTIF_TOKEN` via `cdp_page`, and `EDU_TOKEN` via `cdp_iframe`; in Playwright (`firefox` and `chrome`), all three came from `playwright_network`. All engines shared the same wait of up to `12 s` on `/v2/` before probing `48:notifications`.

### 5.2 Recorded Failure in Level B (Reported Separately, Excluded from Section 5.1)

| Engine | Phase / Run | Status | Credentials Captured Before Failure | Sanitized Graph Diagnostic | Total Duration / `Peak PSS` / Residuals |
| :--- | :---: | :---: | :--- | :--- | :---: |
| **`playwright-firefox`** | Phase 2, run **#3** | **`FAIL`** (`BLOCKED_INTERACTION_REQUIRED`) | `spaces` (`9,312 ms`), `web` (`26,069 ms`, HTTP `200`), `notif` (`41,593 ms`, HTTP `200`), `cookie` (`42,395 ms`, `46` cookies), `edu` (`57,461 ms`, HTTP `200`) | `graph_ms=-1`, `stage_status=BLOCKED_INTERACTION_REQUIRED`, `requests_seen=0`, `page_resource_hint=0`, `candidates_rejected=0`, `sign_in_outcome=interaction_required`, `account_matches=0`, `run_query_clicked=false` | `64,931 ms` / `2,443.2 MiB` / **`0` residuals** |

**Technical analysis:** both successful `playwright-firefox` runs also required reopening the Entra popup (`popup_account_selected`), whereas both Chrome engines stayed signed in to Graph Explorer (`already_signed_in`, `0` popups) across `3/3` runs. On run #3 of `playwright-firefox`, Graph Explorer required interaction without issuing a Graph request (`requests_seen=0`, `page_resource_hint=0`), and the harness exited fail-closed with zero leaked processes.

### 5.3 Phase B1 — Cold Visible Initial Capture (Separated from Phase B2; Human Time Broken Out)

| Metric (Phase B1 visible initial, `n = 1` per engine) | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` |
| :--- | :---: | :---: | :---: |
| **Overall result (`all_valid_pass`)** | **`PASS`** (`0` err) | **`PASS`** (`0` err) | **`PASS`** (`0` err) |
| **Node driver / Visible startup (`ms`)** | `1,010` / `4,276` | `1,068` / `1,641` | **`0`** / **`805`** |
| **Human time — Teams login/MFA (`ms`)** *(excluded from net)* | `18,540` | `20,291` | `24,944` |
| **Human time — Graph Explorer (`ms`)** *(excluded from net)* | `12,008` *(manual click required)* | **`0`** *(automatic)* | **`0`** *(automatic)* |
| **Total manual interventions** | `2` (Teams + Graph) | **`1`** (Teams only) | **`1`** (Teams only) |
| **Graph Explorer outcome (Phase 1)** | `interactive_completed` (`matches=0`) | **`popup_account_selected`** (`matches=1`, `run_query=true`) | **`popup_account_selected`** (`matches=1`, `run_query=true`) |
| **Total wall-clock time (incl. human, `ms`)** | `107,306` | `83,179` | **`81,375`** |
| **Net automated time (`wall - human`, `ms`)** | `76,758` | `62,888` | **`56,431`** |
| **Graceful shutdown (`ms`)** | `788` | `1,725` | `2,023` |
| **Physical memory `Peak PSS` (`MiB`)** | `1,983.3` | `1,908.4` | **`1,762.6`** |
| **Peak helper processes / residuals** | `15` / **`0`** | `18` / **`0`** | `20` (no Node) / **`0`** |

### 5.4 Historical PoC P2a Runs (Unpaired — Context Only)

Prior to the paired Level B benchmark, the standalone `p2a-cdp-poc` (`chromedp` + Chrome 151) completed three live Linux runs: **Run #1** `FAIL` (initial `about:blank` popup and Web Worker bugs), **Run #2** `PASS` (`11/11` visible `107.3 s` with 1 manual click due to localized Entra UI, `11/11` headless `37.2 s`), and **Run #3** (`2026-11-26`) **`PASS`** (`11/11` visible `81,445 ms` with automatic `popup_account_selected`, `graph_account_matches=1`, `graph_run_query_clicked=true`, `graph_validation=PASS`; `11/11` headless `29,496 ms`; `0` Chrome residuals). These runs are kept outside the paired statistics in Section 5.1.

---

## 6. Consolidated Comparison (Level A vs. Level B) and Causal Attribution

### 6.1 Level A (Synthetic) vs. Level B (Live Microsoft, Successful Headless Renewals)

| Dimension | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` | Total Savings (`chromedp` vs. `v0.1.6`) |
| :--- | :---: | :---: | :---: | :---: |
| **Warm startup — Level A (`ms`)** | `3,103` | `1,610` | **`741`** | `-2,362 ms` (**4.2×**) |
| **Warm startup — Level B (`ms`)** | `2,561` | `1,407` | **`501`** | `-2,060 ms` (**5.1×**) |
| **Headless renewal — Level A synthetic (`ms`)** | `5,143` | `3,044` | **`1,966`** | `-3,177 ms` (**2.6×**) |
| **Headless renewal — Level B live Microsoft (`ms`)** | `70,624` *(n = 2)* | `38,593` *(n = 3)* | **`35,917`** *(n = 3)* | **`-34,707 ms` (`-49.1%`, ~2.0×)** |
| **Physical memory `Peak PSS` — Level A (`MiB`)** | `567.2` | `619.3` | **`475.0`** | `-92.2 MiB` (`-16.3%`) |
| **Physical memory `Peak PSS` — Level B live Teams 2.0 (`MiB`)** | `2,653.4` *(n = 2)* | `1,673.3` *(n = 3)* | **`1,512.3`** *(n = 3)* | **`-1,141.1 MiB` (`-43.0%`, `-1.11 GiB`)** |
| **Headless pass rate — Level B** | `2/3` | `3/3` | `3/3` | *(N = 3; not statistically conclusive)* |
| **Extra disk required (Chrome installed)** | `427.1 MiB` | `130.0 MiB` | **`0 B`** | **`-427.1 MiB`** |
| **Runtime patches (`coreBundle.js`) / Node process** | Yes / Yes | Driver-dep. / Yes | **No / No** | Eliminated |

### 6.2 Causal Decomposition: Browser vs. Engine

Using **`playwright-chrome`** as an intermediate control (same browser as `chromedp-chrome`, same driver as `playwright-firefox`) cleanly separates browser effects from engine effects:

| Factor | Level B Time Gain (Median) | Share of Total Time Saved | Level B `Peak PSS` Gain (Median) | Share of Total RAM Saved | Other Impacts |
| :--- | :---: | :---: | :---: | :---: | :--- |
| **1. Browser switch: Firefox → Chrome** (`playwright-firefox` → `playwright-chrome`, same Node driver) | **`-32,031 ms`** (`70.6 s` → `38.6 s`) | **`92.3%`** | **`-980.1 MiB`** (`2,653` → `1,673 MiB`) | **`85.9%`** | Startup `-1.15 s`; Teams Web `-8.4 s`; Assignments OOPIF `-11.2 s`; Graph `already_signed_in` with `0` popups (`-5.7 s`); shutdown `-2.54 s`; avoids Firefox-specific patch. |
| **2. Engine switch: Playwright/Node → `chromedp` Go** (`playwright-chrome` → `chromedp-chrome`, same Chrome 151) | **`-2,676 ms`** (`38.6 s` → `35.9 s`) | **`7.7%`** | **`-161.0 MiB`** (`1,673` → `1,512 MiB`) | **`14.1%`** | Eliminates `~1.07 s` Node startup + `~1.6 s` IPC/interception overhead; startup **2.8× faster** (`501 ms` vs. `1,407 ms`); eliminates **`130 MiB`** driver disk footprint (**`427 MiB`** vs. `v0.1.6`), the external `node` process, and `coreBundle.js` patching. |
| **3. Real Microsoft Teams / Assignments / Graph latency** | **`~35.4 s`** shared baseline (`post-startup` in `chromedp`) | Dominates live wall time | `~1.5 GiB PSS` Teams 2.0 SPA baseline | Dominates live RAM | Explains why `chromedp`'s relative advantage over `playwright-chrome` shifts from **1.55×** in synthetic Level A to **1.07×** (`-6.9%`) in live Level B. |

**Key analytical takeaway:**
- Under live Microsoft Teams 2.0, **most of the time (`92.3%`) and RAM (`85.9%`) gain comes from moving from Firefox to Chrome/Chromium**, where Teams 2.0, Assignments OOPIF, and persistent Graph Explorer sessions load nearly twice as fast with `~1 GiB` lower physical memory usage.
- **The direct value of `chromedp` over `playwright-chrome`** is twofold: (a) consistent additional improvements on the same browser (**`-2.7 s`**, startup **`501 ms` vs. `1,407 ms`**, **`-161 MiB` PSS**, **`-6.5 s`** in Phase 1 net automated capture), and (b) **structural elimination** of `130–427 MiB` of cached downloads, the Node.js runtime process, `playwright-go`/driver version coupling, and runtime `coreBundle.js` patching.

---

## 7. Limitations and Known Biases

1. **Small live sample size (`N = 3` headless runs per engine in Level B):** sufficient to confirm large, consistent time and memory differences (`70.6 s` vs. `35.9 s`; `2.65 GiB` vs. `1.51 GiB` PSS), but **insufficient to claim statistical significance in reliability** (`3/3` vs. `2/3` is a single observed failure).
2. **Single measured platform (`Arch Linux x86_64`, Google Chrome `151`):** distro Chromium builds, Microsoft Edge, Brave, Windows, and macOS have not yet been benchmarked live.
3. **Shared fixed wait on `/v2/` (`12 s` before probing `48:notifications`):** identical across all three engines; it does not bias relative comparisons, but leaves room for future absolute latency improvements.
4. **Session longevity & daily use:** Level B validates consecutive headless renewals within one session. Separate from the controlled benchmark, `v0.2.0` subsequently completed 3–4 consecutive days of daily Linux usage with automatic background renewals succeeding without manual helper intervention or orphaned processes.
5. **Linux `OSCrypt` behavior:** `--password-store=basic` inside an owner-only `0700` profile avoids silent `v11` cookie loss when a desktop keyring is locked during headless renewals, maintaining the same at-rest security boundary as Playwright Firefox's `cookies.sqlite` (documented in `SECURITY.md`).
6. **Firefox-only Linux environments:** `chromedp` requires an installed Chromium-family browser (>= 120); users without one can install Chrome/Chromium/Edge/Brave or opt into `--engine playwright` (or `Ctrl+L` → **Use Playwright engine (opt-in)**).

---

## 8. Implemented Architecture in LazyTeams `v0.2.0`

- **Engine-agnostic shared core:** reuses `internal/auth/auth.go` (`ValidateGraphCandidate`, `PersistGraphCandidate`, `PersistDelta`, `MetadataCompatible`, `LoadCredentialSet`), `internal/auth/events.go` (JSONL `--events`), `internal/helpers/ownership.go` (single-owner profile locks), `internal/helpers/auth_process*.go` (Unix PGID / Windows Job Object supervision), and the closed **Fabric Stage 7B** guard.
- **OS-aware browser discovery (`--browser auto`, minimum Chromium >= 120):**
  - Linux: `chrome → chromium → edge → brave`.
  - macOS: `chrome → edge → chromium → brave`.
  - Windows: `edge → chrome → brave → chromium`.
- **Isolated per-engine profiles (`0700`):**
  - Preserves `~/.config/lazyteams/browser-session/` untouched for opt-in Playwright backwards compatibility.
  - Isolates `chromedp` profiles under `~/.config/lazyteams/sessions/chromedp-<browser>/` with single-owner locks and `.meta.json` (`0600`) executable pinning (required on Windows for App-Bound Encryption safety).
- **Strict precedence:** `CLI flags > Environment variables > prefs.json > Default (chromedp / auto)`, plus integrated `Ctrl+L` Authentication menu for sign-in, headless renewal, local readiness status, and engine persistence.
- **Paired updater compatibility:** keeps the 2-binary distribution (`lazyteams` + `lazyteams-auth` + `SHA256SUMS`) compatible with `lazyteams --update` and `[u] Update` across all 5 pure-Go build targets (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`).
