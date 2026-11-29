# LazyTeams v0.1.7 — Benchmark de Motores de Autenticación y Diseño Técnico

**Fecha:** 2026-11-26  
**Worktree de investigación:** `~/Documentos/msTTui-native-auth` (rama `research-native-teams-auth`)  
**Línea base productiva (intacta):** LazyTeams `v0.1.6` (`~/Documentos/msTTui`, rama `main` @ `f066baf`)  
**Estado de la decisión:** **Benchmark Nivel A y Nivel B completados — listo para revisión y aprobación (migración v0.1.7 NO implementada todavía)**  
**Estado de Fabric:** **Etapa 7B sin cambios** (excluido del benchmark y de los criterios de paridad)

> **Nota sobre documentación oficial:** Si finalmente se aprueba e implementa LazyTeams `v0.1.7`, este documento deberá incorporarse a la documentación oficial del proyecto en **`docs/auth-engine-benchmark.md`** y enlazarse explícitamente desde **`README.md`** y las **notas de versión (release notes) de `v0.1.7`**. Todavía no se realizaron cambios en la documentación productiva.

---

## 1. Objetivo y Alcance

Evaluar con evidencia empírica y reproducible si **LazyTeams `v0.1.7`** debe adoptar **`chromedp` (CDP directo en Go)** como motor de autenticación predeterminado, manteniendo **Playwright** como alternativa opt-in.

Se comparan tres configuraciones:

1. **`playwright-firefox` (implementación actual `v0.1.6`):** `github.com/mxschmitt/playwright-go` + driver Node.js + Firefox empaquetado por Playwright.
2. **`playwright-chrome`:** `github.com/mxschmitt/playwright-go` + driver Node.js + Google Chrome ya instalado en el sistema.
3. **`chromedp-chrome` (arquitectura PoC P2a):** `github.com/chromedp/chromedp` (Go puro, sin driver externo) + Google Chrome ya instalado en el sistema.

### Separación estricta de fuentes de evidencia

En todo el documento se mantienen estrictamente separados:

- **Nivel A — Benchmark controlado offline (sintético loopback):** aísla el costo puro del driver, IPC y navegador (`results-2026-11-26.json`).
- **Nivel B — Benchmark controlado en vivo con Microsoft real:** única fuente válida `research/native-auth/engine-bench/results-live-run2-2026-11-26.json` (`2026-11-26T21:17:18Z`), ejecutada con perfiles `0700` aislados sobre Microsoft Teams, Assignments OOPIF y Graph Explorer reales. *(Un intento previo con errores en el harness de validación Graph fue descartado por completo y queda excluido de todas las tablas, estadísticas y conclusiones.)*
- **Antecedentes PoC P2a (no pareados):** las tres ejecuciones previas de factibilidad del PoC (`p2a-cdp-poc-report.md`), registradas aparte únicamente como contexto histórico.
- **Datos de host / artefactos:** huella exacta en disco, tamaño de binarios y dependencias Go medidos localmente.

---

## 2. Entorno Exacto y Versiones

| Componente | Valor exacto medido |
| :--- | :--- |
| **Sistema operativo** | Arch Linux (`x86_64`) |
| **Kernel** | `Linux 7.3.4-arch1-2 #1 SMP PREEMPT_DYNAMIC` |
| **CPU** | `Intel(R) Core(TM) i7-10510U CPU @ 1.80GHz` (8 hilos lógicos) |
| **Memoria RAM** | `31 GiB` totales, `4.0 GiB` swap sin uso |
| **Go** | `go1.27.4-X:nodwarf5 linux/amd64` |
| **Navegador instalado (Chrome)** | `/usr/bin/google-chrome-stable` — `Google Chrome 151.0.7922.173` (`/opt/google/chrome`, `432 MiB`) |
| **Navegador Playwright (Firefox)** | `~/.cache/ms-playwright/firefox-1532/firefox/firefox` — `Mozilla Firefox 151.0` |
| **Driver Playwright** | `~/.cache/ms-playwright-go/1.61.1` (Node.js empaquetado + `coreBundle.js` parcheado como `v0.1.6`) |
| **Librería Playwright Go** | `github.com/mxschmitt/playwright-go v0.6100.0` |
| **Librería CDP Go** | `github.com/chromedp/chromedp v0.24.0` + `github.com/chromedp/cdproto v0.160.1` |
| **Harness reproducible** | `research/native-auth/engine-bench/` (verificado offline `6/6` suites / `11/11` subtests `PASS`, `0` secretos filtrados) |
| **Artefacto bruto Nivel A** | `research/native-auth/engine-bench/results-2026-11-26.json` |
| **Artefacto bruto Nivel B (única fuente válida)** | `research/native-auth/engine-bench/results-live-run2-2026-11-26.json` |

---

## 3. Metodología Reproducible

### 3.1 Definiciones comunes de medición (Nivel A y Nivel B)

- **Inicio (`t = 0`):** inmediatamente antes de arrancar el driver/motor (`playwright.Run()` en Playwright; `OpenSession` en `chromedp`).
- **Fin del tiempo total (`automated_total_ms`):** completadas todas las validaciones de credenciales (HTTP `200` de solo lectura en `chatsvc`, `48:notifications` y `assignments.edu.cloud.microsoft` + validación JWT/scopes/audiencia/`appid`/`(oid, tid)` de Graph) **y** el cierre ordenado del navegador (`close_ms` reportado también por separado).
- **Perfiles aislados:** directorios temporales `0700` independientes por motor; jamás se lee ni escribe `~/.config/lazyteams/`.
- **Atribución de memoria y procesos en Linux:** muestreo cada `30 ms` sobre `/proc` usando la unión de (1) árbol completo de descendientes por `PPID` desde el proceso Go, (2) marcador único de entorno `LAZYTEAMS_BENCH_TAG` y (3) `--user-data-dir` temporal en `/proc/<pid>/cmdline`. Se reportan:
  - **`Peak PSS` (`/proc/<pid>/smaps_rollup`):** memoria física proporcional real (cuenta una vez la memoria compartida entre procesos; métrica justa para comparar navegadores multi-proceso).
  - **`Peak Summed RSS`:** suma de RSS por proceso (incluida por transparencia).
  - **Procesos residuales:** verificados `250 ms` después del cierre ordenado.
- **Separación estricta de tiempos humanos y fallos:**
  - En Nivel B Fase 1 (captura inicial visible), el tiempo de inicio de sesión/MFA humano (`human_login_ms`, medido desde la redirección al proveedor de identidad hasta regresar al host `teams.microsoft.com`) y cualquier espera interactiva en Graph (`human_graph_ms`) se contabilizan aparte y **nunca** se mezclan con los estadísticos de renovación headless (Fase 2).
  - Las renovaciones headless fallidas se **excluyen** de las medianas, mínimos y máximos de renovaciones exitosas y se documentan en sección propia.
- **Seguridad y alcance:** validaciones estrictamente de solo lectura (`GET`), Fabric Stage 7B excluido (`fabric_captured: false`), cero tokens/cookies/correos en reportes o logs.

### 3.2 Comandos exactos de reproducción

**Nivel A (offline, 100% local, cero red externa):**
```bash
cd ~/Documentos/msTTui-native-auth/research/native-auth/engine-bench && \
PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/ms-playwright" \
PLAYWRIGHT_DRIVER_PATH="$HOME/.cache/ms-playwright-go/1.61.1" \
GOPROXY=off GOSUMDB=off \
go run . --startup-runs=5 --renewal-runs=3 \
  --chrome=/usr/bin/google-chrome-stable \
  --json-out=results-2026-11-26.json > /dev/null
```

**Verificación offline del pipeline completo de Nivel B (6/6 suites, 11/11 subtests, cero secretos):**
```bash
cd ~/Documentos/msTTui-native-auth/research/native-auth/engine-bench && \
PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/ms-playwright" \
PLAYWRIGHT_DRIVER_PATH="$HOME/.cache/ms-playwright-go/1.61.1" \
GOPROXY=off GOSUMDB=off \
go test -v -count=1 -timeout 180s ./...
```

**Nivel B (Microsoft real — requiere autorización explícita del titular de la cuenta):**
```bash
cd ~/Documentos/msTTui-native-auth/research/native-auth/engine-bench && \
PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/ms-playwright" \
PLAYWRIGHT_DRIVER_PATH="$HOME/.cache/ms-playwright-go/1.61.1" \
GOPROXY=off GOSUMDB=off \
go run . \
  --live --confirm-user-approval \
  --engines=playwright-firefox,chromedp-chrome,playwright-chrome \
  --live-renewals=3 \
  --chrome=/usr/bin/google-chrome-stable \
  --json-out=results-live-run2-2026-11-26.json
```

---

## 4. Resultados Nivel A — Benchmark Controlado Offline (Sintético)

*Fuente: `research/native-auth/engine-bench/results-2026-11-26.json`. Fixture loopback de dos orígenes (`127.0.0.1` + `localhost`) con Dedicated Web Worker, OOPIF EDU, cookie `HttpOnly` y popup Entra en español. Tiempos en `ms`, memoria en `MiB`, formato `mediana (mín–máx)`.*

### 4.1 Arranque del navegador (Headless frío y caliente, `N = 5`)

| Métrica | `playwright-firefox` (`v0.1.6`) | `playwright-chrome` (Chrome 151) | `chromedp-chrome` (Chrome 151) |
| :--- | :---: | :---: | :---: |
| **Frío — Inicio driver Node (`ms`)** | `1,194` (1,105–1,345) | `1,263` (1,183–1,369) | **`0`** |
| **Frío — Lanzamiento navegador (`ms`)** | `2,520` (2,488–3,113) | `358` (340–418) | `837` (726–1,061) |
| **Frío — Arranque total (`ms`)** | `3,797` (3,593–4,307) | `1,603` (1,545–1,788) | **`837`** (726–1,061) |
| **Frío — Cierre ordenado (`ms`)** | `1,012` (897–1,185) | `122` (115–151) | **`77`** (73–82) |
| **Frío — Memoria física pico `PSS` (`MiB`)** | `529.7` (525.7–543.0) | `421.4` (421.0–427.0) | **`315.9`** (314.3–317.8) |
| **Caliente — Inicio driver Node (`ms`)** | `1,232` (1,153–1,286) | `1,257` (1,163–1,323) | **`0`** |
| **Caliente — Arranque total (`ms`)** | `3,103` (2,584–3,547) | `1,610` (1,501–1,676) | **`741`** (609–855) |
| **Caliente — Cierre ordenado (`ms`)** | `276` (228–559) | `116` (106–122) | **`79`** (68–80) |
| **Caliente — Cookie `HttpOnly` persistida** | `5/5` | `5/5` | `5/5` |
| **Caliente — Memoria física pico `PSS` (`MiB`)** | `518.1` (510.8–522.3) | `449.8` (443.6–452.0) | **`323.2`** (307.4–331.5) |
| **Procesos residuales post-cierre** | `0/10` | `0/10` | `0/10` |

### 4.2 Renovación headless sintética completa (Perfil caliente, `N = 3`)

| Métrica (Nivel A — sintético) | `playwright-firefox` (`n=3`) | `playwright-chrome` (`n=3`) | `chromedp-chrome` (`n=3`) |
| :--- | :---: | :---: | :---: |
| **Driver Node (`ms`)** | `1,221` (1,175–1,271) | `1,181` (1,128–1,184) | **`0`** |
| **Arranque navegador (`ms`)** | `2,964` (2,826–3,095) | `1,537` (1,465–1,730) | **`907`** (810–916) |
| **1.ª credencial válida (`spaces`, `ms`)** | `3,197` (3,034–3,349) | `1,739` (1,672–1,949) | **`1,078`** (980–1,087) |
| **`TEAMS_WEB_TOKEN` / `NOTIF` (`ms`)** | `3,389` (3,264–3,596) | `1,908` (1,837–2,097) | **`1,201`** (1,110–1,213) |
| **`TEAMS_COOKIE` (`ms`)** | `3,413` (3,279–3,603) | `1,915` (1,864–2,104) | **`1,208`** (1,116–1,219) |
| **`EDU_TOKEN` (OOPIF + HTTP 200, `ms`)** | `3,902` (3,679–4,078) | `2,246` (2,245–2,451) | **`1,501`** (1,410–1,572) |
| **`MS_GRAPH_TOKEN` (popup + HTTP 200, `ms`)** | `4,964` (4,859–5,457) | `2,953` (2,934–3,169) | **`1,868`** (1,827–1,924) |
| **Cierre ordenado (`ms`)** | `230` (178–439) | `110` (85–118) | **`96`** (78–115) |
| **Total renovación sintética (`ms`)** | `5,143` (5,090–5,897) | `3,044` (3,039–3,287) | **`1,966`** (1,906–2,040) |
| **Post-arranque (`total - startup`, `ms`)** | `2,317` (2,126–2,802) | `1,507` (1,309–1,822) | **`1,096`** (1,059–1,124) |
| **Memoria física pico `PSS` (`MiB`)** | `567.2` (566.2–568.5) | `619.3` (617.0–630.6) | **`475.0`** (467.5–485.8) |
| **RSS sumado pico (`MiB`)** | `1,002.0` (1,001.1–1,004.3) | `1,376.9` (1,349.8–1,377.0) | `1,278.4` (1,261.2–1,357.1) |
| **Procesos auxiliares pico / residuales** | `8–9` / **`0`** | `15` / **`0`** | `16` (sin Node) / **`0`** |
| **Errores en corridas medidas (`N = 3`)** | `0` | `0` *(1 error `popup_not_clicked` en warmup frío previo)* | `0` |

### 4.3 Huella en disco, dependencias y tamaño de binarios (Medido en host)

| Dimensión | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` |
| :--- | :--- | :--- | :--- |
| **Caché/descarga extra con Chrome instalado** | **427.1 MiB** (`130.0` Node + `292.2` Firefox + `4.9` ffmpeg) | **130.0 MiB** (Node driver) | **`0 B`** |
| **Runtime externo en ejecución** | Node.js (`MainThread`) + Firefox | Node.js (`MainThread`) + Chrome | **Ninguno** (solo navegador instalado) |
| **Parches runtime frágiles** | Sí (`patchDriverBundle` sobre `coreBundle.js`) | Dependiente de `coreBundle.js`/driver Node | **Ninguno** |
| **Módulos Go del motor** | `playwright-go` + transitivas (`go-jose/v3`, `golang-set/v2`, etc.) | Igual | **3 módulos** (`chromedp`, `cdproto`, `go-json-experiment/json`) |
| **Tamaño `lazyteams-auth` compilado** | `12.92 MiB` (`13,544,714 B`) | `~12.92 MiB` | Solo `chromedp`: `12.26 MiB`; **Dual (`chromedp` + `playwright`)**: `13.68 MiB` (`+0.8–1.5 MiB`) |

---

## 5. Resultados Nivel B — Benchmark Real con Microsoft

*Única fuente válida: `research/native-auth/engine-bench/results-live-run2-2026-11-26.json` (`2026-11-26T21:17:18Z`). Misma cuenta institucional, misma red, perfiles `0700` temporales independientes. Todos los tokens validados contra endpoints reales (`HTTP 200` en `chatsvc`, `48:notifications` y `assignments.edu.cloud.microsoft` con `edu_cookie_required=false`; Graph validado contra el contrato de `internal/auth` + coincidencia `(oid, tid)`). Fabric Stage 7B: `observed=0`, `captured=false`.*

### 5.1 Fase B2 — Renovaciones headless automáticas EXITOSAS (sin tiempo humano, sin fallos mezclados)

> **Regla metodológica aplicada:** `playwright-firefox` completó **`2/3`** renovaciones headless exitosas; la ejecución fallida (#3) **no está incluida** en ninguna mediana, mínimo o máximo de esta tabla y se reporta por separado en §5.2. `chromedp-chrome` y `playwright-chrome` completaron **`3/3`**.

| Métrica (Nivel B — solo renovaciones exitosas) | `playwright-firefox` (`2/3` PASS; `n = 2`) | `playwright-chrome` (`3/3` PASS; `n = 3`) | `chromedp-chrome` (`3/3` PASS; `n = 3`) |
| :--- | :---: | :---: | :---: |
| **Tasa de éxito renovación headless** | **`2/3`** (`66.7%`) | **`3/3`** (`100%`) | **`3/3`** (`100%`) |
| **Driver Node.js (`ms`)** | `1,092` (1,045–1,139) | `1,067` (1,030–1,116) | **`0`** (0–0) |
| **Arranque del navegador (`ms`)** | `2,561` (2,445–2,677) | `1,407` (1,367–1,475) | **`501`** (489–915) |
| **1.ª credencial válida (`spaces`, `ms`)** | `8,679` (8,541–8,817) | **`8,293`** (7,776–10,528) | `8,743` (7,916–11,048) |
| **`TEAMS_SPACES_TOKEN` (`ms`)** | `8,679` (8,541–8,817) | **`8,293`** (7,776–10,528) | `8,743` (7,916–11,048) |
| **`TEAMS_WEB_TOKEN` (`ms`, HTTP 200)** | `24,658` (24,582–24,733) | `16,272` (15,197–18,754) | **`13,377`** (12,461–15,686) |
| **`TEAMS_NOTIF_TOKEN` (`ms`, HTTP 200)** | `41,966` (40,631–43,301) | `30,470` (29,539–32,527) | **`27,592`** (26,883–30,353) |
| **`TEAMS_COOKIE` (`ms`; conteo cookies)** | `41,708` (41,438–41,978; `44–45`) | `30,552` (29,614–32,907; `50`) | **`28,395`** (27,686–31,155; `48–49`) |
| **`EDU_TOKEN` (`ms`, HTTP 200)** | `56,358` (56,109–56,606) | `33,943` (32,382–38,608) | **`30,408`** (29,848–33,248) |
| **`MS_GRAPH_TOKEN` (`ms`, validado + `oid/tid`)** | `66,481` (66,410–66,551) | `37,348` (36,753–42,968) | **`33,603`** (32,057–36,261) |
| **Delta etapa EDU (`edu - cookie`, `ms`)** | `14,650` (14,131–15,168) | `3,391` (2,768–5,701) | **`2,093`** (2,013–2,162) |
| **Delta etapa Graph (`graph - edu`, `ms`)** | `10,123` (9,804–10,442) | `4,360` (3,405–4,371) | **`3,013`** (2,209–3,195) |
| **Resultado Graph Explorer (Fase 2)** | `popup_account_selected` (`matches=1`, `run_query=true`) | `already_signed_in` (`0` popups) | `already_signed_in` (`0` popups) |
| **Tiempo total renovación completa (`ms`)** | `70,624` (70,547–70,701) | `38,593` (38,200–44,442) | **`35,917`** (34,383–38,982) |
| **Trabajo post-arranque (`total - startup`, `ms`)** | `68,063` (68,024–68,102) | `37,186` (36,833–42,967) | **`35,428`** (33,882–38,067) |
| **Tiempo de cierre (`close_ms`, `ms`)** | `2,672` (2,553–2,790) | `132` (130–135) | **`119`** (110–211) |
| **Memoria física pico `Peak PSS` (`MiB`)** | `2,653.4` (2,618.3–2,688.5) | `1,673.3` (1,660.4–1,690.7) | **`1,512.3`** (1,458.9–1,526.8) |
| **RSS sumado pico (`MiB`)** | `3,131.7` (3,100.2–3,163.1) | `3,160.3` (3,062.5–3,173.8) | **`3,024.2`** (2,967.5–3,040.5) |
| **Procesos auxiliares pico / residuales** | `8–9` (incl. Node) / **`0`** | `20–21` (incl. Node) / **`0`** | `21` (**sin Node**) / **`0`** |
| **Validaciones HTTP / `oid+tid` / errores** | `200/200/200`, `oid/tid=true`, `0` err | `200/200/200`, `oid/tid=true`, `0` err | `200/200/200`, `oid/tid=true`, `0` err |

*Nota sobre fuentes de captura:* en `chromedp-chrome` Fase 2, `TEAMS_WEB_TOKEN` provino de `cdp_worker`, `TEAMS_NOTIF_TOKEN` de `cdp_page` y `EDU_TOKEN` de `cdp_iframe`; en Playwright (`firefox` y `chrome`), los tres provinieron de `playwright_network`. Todos compartieron la misma espera de hasta `12 s` en `/v2/` antes del probe `48:notifications`.

### 5.2 Fallo registrado en Nivel B (reportado por separado, excluido de §5.1)

| Motor | Fase / Corrida | Estado | Credenciales obtenidas antes del fallo | Diagnóstico sanitizado Graph | Duración total / `Peak PSS` / Residuos |
| :--- | :---: | :---: | :--- | :--- | :---: |
| **`playwright-firefox`** | Fase 2, corrida **#3** | **`FAIL`** (`BLOCKED_INTERACTION_REQUIRED`) | `spaces` (`9,312 ms`), `web` (`26,069 ms`, HTTP `200`), `notif` (`41,593 ms`, HTTP `200`), `cookie` (`42,395 ms`, `46` cookies), `edu` (`57,461 ms`, HTTP `200`) | `graph_ms=-1`, `stage_status=BLOCKED_INTERACTION_REQUIRED`, `requests_seen=0`, `page_resource_hint=0`, `candidates_rejected=0`, `sign_in_outcome=interaction_required`, `account_matches=0`, `run_query_clicked=false` | `64,931 ms` / `2,443.2 MiB` / **`0` residuales** |

**Lectura técnica del fallo:** las 2 corridas exitosas de `playwright-firefox` ya habían necesitado reabrir el popup (`popup_account_selected`), mientras que ambos motores sobre Chrome mantuvieron sesión Graph activa (`already_signed_in`, `0` popups) en `3/3` corridas. En la corrida #3 de `playwright-firefox`, Graph Explorer exigió interacción sin emitir solicitud Graph (`requests_seen=0`, `page_resource_hint=0`) y el harness detuvo en modo fail-closed sin fugas de procesos.

### 5.3 Fase B1 — Captura inicial visible en frío (separada de Fase B2; incluye interacción humana desglosada)

| Métrica (Fase B1 visible inicial, `n = 1` por motor) | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` |
| :--- | :---: | :---: | :---: |
| **Resultado global (`all_valid_pass`)** | **`PASS`** (`0` err) | **`PASS`** (`0` err) | **`PASS`** (`0` err) |
| **Driver Node / Arranque visible (`ms`)** | `1,010` / `4,276` | `1,068` / `1,641` | **`0`** / **`805`** |
| **Tiempo humano — login/MFA Teams (`ms`)** *(excluido del auto)* | `18,540` | `20,291` | `24,944` |
| **Tiempo humano — Graph Explorer (`ms`)** *(excluido del auto)* | `12,008` *(requirió clic manual)* | **`0`** *(automático)* | **`0`** *(automático)* |
| **Intervenciones manuales totales** | `2` (Teams + Graph) | **`1`** (solo Teams) | **`1`** (solo Teams) |
| **Resultado Graph Explorer (Fase 1)** | `interactive_completed` (`matches=0`) | **`popup_account_selected`** (`matches=1`, `run_query=true`) | **`popup_account_selected`** (`matches=1`, `run_query=true`) |
| **Tiempo wall-clock total (incl. humano, `ms`)** | `107,306` | `83,179` | **`81,375`** |
| **Tiempo automatizado neto (`wall - humano`, `ms`)** | `76,758` | `62,888` | **`56,431`** |
| **Cierre ordenado (`ms`)** | `788` | `1,725` | `2,023` |
| **Memoria física pico `Peak PSS` (`MiB`)** | `1,983.3` | `1,908.4` | **`1,762.6`** |
| **Procesos auxiliares pico / residuales** | `15` / **`0`** | `18` / **`0`** | `20` (sin Node) / **`0`** |

### 5.4 Antecedentes históricos PoC P2a (no pareados — solo contexto)

Antes del benchmark pareado Nivel B, el PoC aislado `p2a-cdp-poc` (`chromedp` + Chrome 151) ejecutó tres pruebas reales en Linux: **Run #1** `FAIL` (bugs iniciales de popup `about:blank` y Web Worker), **Run #2** `PASS` (`11/11` visible `107.3 s` con 1 clic manual por Entra en español `"Conectado"`, `11/11` headless `37.2 s`), y **Run #3** (`2026-11-26`) **`PASS`** (`11/11` visible `81,445 ms` con selección automática `popup_account_selected`, `graph_account_matches=1`, `graph_run_query_clicked=true`, `graph_validation=PASS`; `11/11` headless `29,496 ms`; `0` residuos Chrome). Se mantienen fuera de los cálculos comparativos de §5.1.

---

## 6. Comparación Consolidada (Nivel A vs. Nivel B) y Atribución de Mejoras

### 6.1 Nivel A (sintético) vs. Nivel B (Microsoft real, renovaciones headless exitosas)

| Dimensión | `playwright-firefox` | `playwright-chrome` | `chromedp-chrome` | Ahorro total `chromedp` vs `v0.1.6` |
| :--- | :---: | :---: | :---: | :---: |
| **Arranque caliente — Nivel A (`ms`)** | `3,103` | `1,610` | **`741`** | `-2,362 ms` (**4.2×**) |
| **Arranque caliente — Nivel B (`ms`)** | `2,561` | `1,407` | **`501`** | `-2,060 ms` (**5.1×**) |
| **Renovación headless — Nivel A sintético (`ms`)** | `5,143` | `3,044` | **`1,966`** | `-3,177 ms` (**2.6×**) |
| **Renovación headless — Nivel B Microsoft real (`ms`)** | `70,624` *(n=2)* | `38,593` *(n=3)* | **`35,917`** *(n=3)* | **`-34,707 ms` (`-49.1%`, ~2.0×)** |
| **Memoria física `Peak PSS` — Nivel A (`MiB`)** | `567.2` | `619.3` | **`475.0`** | `-92.2 MiB` (`-16.3%`) |
| **Memoria física `Peak PSS` — Nivel B Teams 2.0 real (`MiB`)** | `2,653.4` *(n=2)* | `1,673.3` *(n=3)* | **`1,512.3`** *(n=3)* | **`-1,141.1 MiB` (`-43.0%`, `-1.11 GiB`)** |
| **Tasa de éxito headless — Nivel B** | `2/3` | `3/3` | `3/3` | *(N=3; no concluyente estadísticamente)* |
| **Disco extra requerido (Chrome instalado)** | `427.1 MiB` | `130.0 MiB` | **`0 B`** | **`-427.1 MiB`** |
| **Parches runtime (`coreBundle.js`) / proceso Node** | Sí / Sí | Dep. Node / Sí | **No / No** | Eliminación completa |

### 6.2 Descomposición causal: ¿qué proviene del navegador y qué del motor?

Disponer de **`playwright-chrome`** como punto intermedio con el mismo navegador que `chromedp-chrome` y el mismo driver que `playwright-firefox` permite separar limpiamente ambos efectos sin atribuir falsamente toda la ganancia a CDP:

| Factor | Mejora en tiempo Nivel B (mediana) | % del ahorro total de tiempo | Mejora en `Peak PSS` Nivel B (mediana) | % del ahorro total de RAM | Otros impactos |
| :--- | :---: | :---: | :---: | :---: | :--- |
| **1. Cambio de navegador: Firefox → Chrome** (`playwright-firefox` → `playwright-chrome`, mismo driver Node) | **`-32,031 ms`** (`70.6 s` → `38.6 s`) | **`92.3%`** | **`-980.1 MiB`** (`2,653` → `1,673 MiB`) | **`85.9%`** | Arranque `-1.15 s`; Teams Web `-8.4 s`; Assignments OOPIF `-11.2 s`; Graph `already_signed_in` sin popup (`-5.7 s`); cierre `-2.54 s`; evita parche específico de Firefox. |
| **2. Cambio de motor: Playwright/Node → `chromedp` Go** (`playwright-chrome` → `chromedp-chrome`, mismo Chrome 151) | **`-2,676 ms`** (`38.6 s` → `35.9 s`) | **`7.7%`** | **`-161.0 MiB`** (`1,673` → `1,512 MiB`) | **`14.1%`** | Elimina `~1.07 s` de arranque Node + `~1.6 s` de sobrecarga IPC/intercepción; elimina **`130 MiB`** de driver en disco (**`427 MiB`** vs `v0.1.6`), el proceso externo `node` y la dependencia de `coreBundle.js`. |
| **3. Latencia real de Microsoft Teams / Assignments / Graph** | **`~35.4 s`** de piso compartido (`post-startup` en `chromedp`) | Domina el tiempo absoluto en vivo | `~1.5 GiB PSS` base de Teams 2.0 SPA | Domina la RAM absoluta en vivo | Explica por qué la ventaja relativa de `chromedp` sobre `playwright-chrome` pasa de **1.55×** en Nivel A sintético a **1.07×** (`-6.9%`) en Nivel B real. |

**Conclusión analítica clave:**
- En tiempo y RAM bajo Microsoft Teams 2.0 real, **la mayor parte de la mejora (`92%` del tiempo y `86%` de la memoria) proviene de pasar de Firefox a Chrome/Chromium**, donde Teams 2.0, Assignments OOPIF y la sesión persistente de Graph Explorer cargan casi el doble de rápido y consumen `~1 GiB` menos de memoria física.
- **El valor diferencial propio de `chromedp` frente a `playwright-chrome`** es doble: (a) una mejora consistente adicional en el mismo navegador (**`-2.7 s`**, arranque **`501 ms` vs `1,407 ms`**, **`-161 MiB` de PSS**, **`-6.5 s`** en Fase 1 automatizada), y (b) **eliminación estructural** de `130–427 MiB` de descargas/caché, del runtime Node.js, del acoplamiento de versiones de `playwright-go`/driver y del parcheo en caliente de `coreBundle.js`.

---

## 7. Limitaciones y Posibles Sesgos

1. **Tamaño de muestra pequeño (`N = 3` headless por motor en Nivel B):** suficiente para confirmar diferencias grandes y estables (`70.6 s` vs `35.9 s`; `2.65 GiB` vs `1.51 GiB` PSS), pero **insuficiente para declarar superioridad estadística en confiabilidad** (`3/3` vs `2/3` representa un solo fallo observado).
2. **Entorno único (Arch Linux / Hyprland / Google Chrome 151):** no se midieron todavía Chromium de distros, Microsoft Edge ni Brave, ni se ejecutaron pruebas empíricas en Windows o macOS.
3. **Espera fija compartida en `/v2/` (`12 s` antes del probe `48:notifications`):** idéntica en los 3 motores y fiel a `v0.1.6`/`p2a-cdp-poc`; no sesga la comparación relativa, pero implica que los tiempos absolutos de Nivel B (~35.9 s en `chromedp`) aún podrían optimizarse aparte en una fase posterior si se revisa el flujo de notificaciones.
4. **Duración de sesión:** Nivel B valida reinicios headless consecutivos dentro de una misma sesión; no mide supervivencia de `ESTSAUTHPERSISTENT` tras días/semanas ni políticas Conditional Access con caducidad corta.
5. **Riesgo `OSCrypt` en Linux GNOME/KDE:** `--password-store=basic` dentro de un perfil `0700` evita el borrado silencioso de cookies `v11` cuando el keyring no está desbloqueado en renovaciones headless (`chromium#40483204`), con la misma frontera de seguridad en reposo que `cookies.sqlite` de Playwright Firefox; debe quedar documentado en `SECURITY.md`.
6. **Usuarios Linux solo-Firefox:** `chromedp` requiere un navegador de la familia Chromium; sin uno instalado, el usuario necesita instalar Chromium/Edge/Chrome, usar `--install-browser` opt-in (*Chrome for Testing*) o elegir `--engine playwright`.

---

## 8. Diseño Propuesto para LazyTeams `v0.1.7` (Sin Cambios Productivos Todavía)

### 8.1 Arquitectura modular y reutilización de contratos comunes

- **Núcleo compartido agnóstico del motor (`cmd/auth-helper` + contratos existentes):** reutiliza íntegros `internal/auth/auth.go` (`ValidateGraphCandidate`, `PersistGraphCandidate`, `PersistDelta`, `MetadataCompatible`, `LoadCredentialSet`), `internal/auth/events.go` (JSONL `--events`), `internal/helpers/ownership.go` (locks de perfil), `internal/helpers/auth_process*.go` (supervisión Unix PGID / Windows Job Object) y la guardia cerrada de **Fabric Stage 7B**.
- **Mejora transversal compartida:** descubrimiento de cuenta desde JWT Teams (`DiscoverAccountHint` con cruce `(oid, tid)`) y selector de cuenta Entra independiente de idioma se comparten en el núcleo para beneficiar tanto a `chromedp` como a `playwright`.
- **Interfaz delgada `AuthEngine`:** encapsula únicamente apertura/cierre de sesión, intercepción de red/workers/OOPIFs, snapshot de cookies y evaluación DOM, con dos adaptadores: `chromedp` (default) y `playwright` (opt-in).

### 8.2 Detección prioritaria, fallback y perfiles aislados

- **Detección prioritaria de navegadores instalados (`--browser auto`, mínimo Chromium ≥ 120):**
  - Linux: `chrome → chromium → edge → brave`.
  - Windows: `edge → chrome → brave → chromium` (Edge preinstalado en Windows 10/11).
  - macOS: `chrome → edge → chromium → brave`.
- **Sin navegador Chromium compatible:** nunca descargar en silencio; ofrecer explícitamente instalar un navegador del sistema, `./lazyteams-auth --install-browser` (descarga opt-in de *Chrome for Testing* oficial en `~/.cache/lazyteams/chrome-for-testing/`), o `--engine playwright`. En modo `--events` desde el TUI, fallar cerrado con diagnóstico claro.
- **Perfiles persistentes aislados por motor y navegador (`0700`):**
  - Conservar `~/.config/lazyteams/browser-session/` intacto para retrocompatibilidad con `playwright-firefox` (`v0.1.6`).
  - Aislar perfiles nuevos en `~/.config/lazyteams/sessions/<engine>-<browser>/` con lock individual y `<perfil>.meta.json` (`0600`) fijando la ruta canónica del binario (obligatorio en Windows por **App-Bound Encryption** entre Chrome y Edge).
  - Linux: `--password-store=basic` dentro de `0700` (documentado en `SECURITY.md`).

### 8.3 Selección desde CLI, entorno y configuración

Precedencia: flags CLI (`--engine chromedp|playwright`, `--browser auto|chrome|chromium|edge|brave|firefox|cft`, `--browser-path`, `--list-browsers`) > variables de entorno (`LAZYTEAMS_AUTH_ENGINE`, `LAZYTEAMS_AUTH_BROWSER`, `LAZYTEAMS_BROWSER_PATH`) > campos `omitempty` en `~/.config/lazyteams/prefs.json` (propagados por `internal/ui/commands.go`) > default (`chromedp`, `auto`).

### 8.4 Compatibilidad con el updater y distribución de ejecutables

`internal/version/install.go` y `update.go` en `v0.1.6` exigen el par `lazyteams-<os>-<arch>[.exe]` + `lazyteams-auth-<os>-<arch>[.exe]` + `SHA256SUMS` y verifican `debug/buildinfo` (`.../cmd/auth-helper`). Por ello, **`v0.1.7` mantiene la distribución de 2 binarios**, garantizando `lazyteams --update` sin rupturas desde `v0.1.6` en los 5 targets de `Makefile` (100% pure Go, sin CGO; sumar `chromedp` a `lazyteams-auth` añade solo `+0.8–1.5 MiB`).

---

## 9. Recomendación Técnica Fundamentada para `v0.1.7`

### Veredicto: **Adoptar `chromedp` como motor predeterminado en `v0.1.7` con `playwright` como alternativa opt-in**

**Justificación basada en la evidencia consolidada (Nivel A + Nivel B válido):**
1. **Superioridad clara y consistente frente a `v0.1.6` (`playwright-firefox`):** en renovaciones headless reales contra Microsoft, `chromedp-chrome` redujo la mediana de tiempo total a la mitad (**`35.9 s` vs `70.6 s`**, **`-49.1%`**), arrancó **5.1× más rápido** (`501 ms` vs `2,561 ms`), redujo el cierre en **22×** (`119 ms` vs `2,672 ms`), redujo la memoria física real **`Peak PSS` en `-1.11 GiB` (`-43.0%`: `1,512 MiB` vs `2,653 MiB`)**, eliminó el clic manual en Graph Explorer durante el primer login (`1` intervención vs `2`) y completó `3/3` renovaciones sin popups (`already_signed_in`) frente a `2/3` en Firefox.
2. **Ventaja neta y estructural frente a `playwright-chrome`:** aunque ~92% de la ganancia de tiempo y ~86% del ahorro de RAM frente a `v0.1.6` provienen de usar Chrome en vez de Firefox, `chromedp-chrome` supera igualmente a `playwright-chrome` en cada métrica (`35.9 s` vs `38.6 s`, arranque `501 ms` vs `1,407 ms`, `Peak PSS` `1,512 MiB` vs `1,673 MiB`) y elimina por completo **`130–427 MiB`** en disco, el proceso externo Node.js y el parcheo frágil de `coreBundle.js`.
3. **Migración segura y reversible:** conservar `--engine playwright` dentro de `lazyteams-auth` (`+~1 MiB`) sin borrar `browser-session/` ni `tokens.env` permite volver inmediatamente al motor anterior ante cualquier problema en un tenant o sistema sin navegador Chromium.

### Requisitos obligatorios previos a liberar `v0.1.7` (una vez aprobada la implementación)

1. **Documentación oficial:** promover este informe a **`docs/auth-engine-benchmark.md`**, enlazarlo desde **`README.md`** y las **notas de versión de `v0.1.7`**, y documentar en **`SECURITY.md`** el uso de `--password-store=basic` en perfiles Linux `0700`.
2. **Portabilidad Windows/macOS:** ejecutar al menos una verificación empírica en **Windows** (Edge `msedge.exe` + perfil aislado + ABE) y **macOS** (Chrome/Edge + comportamiento de Keychain en `--headless=new`), o declarar explícitamente el nivel de soporte verificado por plataforma en las notas de versión con fallback documentado `--engine playwright`.
3. **Fabric Stage 7B intacto:** mantener excluido Fabric en ambos motores sin cambios de política.
