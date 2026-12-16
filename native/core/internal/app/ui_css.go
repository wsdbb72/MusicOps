package app

// appCSS implements the MusicOps "Studio Nameplate" (录音棚铭牌) dual-theme
// design system under frontend-design guidance:
//   - Light: bone-paper ground (#f3f1ec), nameplate surface (#faf9f5), deep
//     carbon-olive ink (#1b1f1d), level-meter green (#2f7d5c), clip red (#c8553d).
//   - Dark: studio slate-pine (#151a18), brushed chassis (#1c2220), warm bone
//     ink (#eceae4), level-meter green (#47a77e), clip red (#e06b53).
//
// Follows system prefers-color-scheme by default, with optional manual override
// via html[data-theme="light"|"dark"].
const appCSS = `/* MusicOps — Studio Nameplate Dual-Theme Design System */
:root,html[data-theme="light"]{
  --bg:#f3f1ec;
  --surface:#faf9f5;
  --surface-2:#eeebe3;
  --surface-3:#e3dfd5;
  --well:#eae7df;
  --bar-bg:rgba(243,241,236,.95);
  --fg:#1b1f1d;
  --fg-muted:#5a625d;
  --fg-subtle:#828a84;
  --line:rgba(27,31,29,.11);
  --line-strong:rgba(27,31,29,.2);
  --line-focus:rgba(47,125,92,.55);
  --accent:#2f7d5c;
  --accent-hover:#26694d;
  --accent-fg:#f8faf8;
  --accent-soft:rgba(47,125,92,.12);
  --ok:#2f7d5c;
  --ok-soft:rgba(47,125,92,.11);
  --warn:#b87d24;
  --warn-soft:rgba(184,125,36,.12);
  --danger:#c8553d;
  --danger-soft:rgba(200,85,61,.11);
  --info:#2f7d5c;
  --info-soft:rgba(47,125,92,.11);
  --backdrop:rgba(18,22,20,.38);
  --shadow-drawer:-16px 0 40px rgba(15,20,18,.16);
  --shadow-modal:0 24px 56px -16px rgba(15,20,18,.28);
  --font-display:"HarmonyOS Sans SC","Source Han Sans SC","PingFang SC","Microsoft YaHei UI","Segoe UI",system-ui,sans-serif;
  --font-sans:"HarmonyOS Sans SC","Source Han Sans SC","PingFang SC","Microsoft YaHei UI","Segoe UI",system-ui,sans-serif;
  --font-ui:"HarmonyOS Sans SC","Source Han Sans SC","PingFang SC","Microsoft YaHei UI","Segoe UI",system-ui,sans-serif;
  --font-mono:"JetBrains Mono","Cascadia Mono","SFMono-Regular",ui-monospace,Consolas,monospace;
  --ring:0 0 0 3px var(--accent-soft);
  --t-xs:12px;
  --t-sm:13.5px;
  --t-base:14.5px;
  --t-md:16px;
  --t-lg:18.5px;
  --t-xl:22px;
  --t-2xl:25px;
  --s-1:4px;
  --s-2:8px;
  --s-3:12px;
  --s-4:16px;
  --s-5:24px;
  --s-6:32px;
  --s-7:48px;
  --r-sm:6px;
  --r-md:9px;
  --r-lg:12px;
  --r-pill:999px;
  --ease:cubic-bezier(.22,1,.36,1);
  --dur:140ms;
  color-scheme:light;
}

@media (prefers-color-scheme:dark){
  :root:not([data-theme="light"]){
    --bg:#151a18;
    --surface:#1c2220;
    --surface-2:#232b28;
    --surface-3:#2c3632;
    --well:#111614;
    --bar-bg:rgba(21,26,24,.96);
    --fg:#eceae4;
    --fg-muted:#919b95;
    --fg-subtle:#67726c;
    --line:rgba(236,234,228,.09);
    --line-strong:rgba(236,234,228,.17);
    --line-focus:rgba(71,167,126,.55);
    --accent:#3f8f6b;
    --accent-hover:#4ba17a;
    --accent-fg:#0d1310;
    --accent-soft:rgba(71,167,126,.15);
    --ok:#47a77e;
    --ok-soft:rgba(71,167,126,.14);
    --warn:#df9f3f;
    --warn-soft:rgba(223,159,63,.14);
    --danger:#e06b53;
    --danger-soft:rgba(224,107,83,.14);
    --info:#47a77e;
    --info-soft:rgba(71,167,126,.14);
    --backdrop:rgba(6,9,8,.62);
    --shadow-drawer:-20px 0 48px rgba(0,0,0,.55);
    --shadow-modal:0 28px 64px -16px rgba(0,0,0,.7);
    color-scheme:dark;
  }
}

html[data-theme="dark"]{
  --bg:#151a18;
  --surface:#1c2220;
  --surface-2:#232b28;
  --surface-3:#2c3632;
  --well:#111614;
  --bar-bg:rgba(21,26,24,.96);
  --fg:#eceae4;
  --fg-muted:#919b95;
  --fg-subtle:#67726c;
  --line:rgba(236,234,228,.09);
  --line-strong:rgba(236,234,228,.17);
  --line-focus:rgba(71,167,126,.55);
  --accent:#3f8f6b;
  --accent-hover:#4ba17a;
  --accent-fg:#0d1310;
  --accent-soft:rgba(71,167,126,.15);
  --ok:#47a77e;
  --ok-soft:rgba(71,167,126,.14);
  --warn:#df9f3f;
  --warn-soft:rgba(223,159,63,.14);
  --danger:#e06b53;
  --danger-soft:rgba(224,107,83,.14);
  --info:#47a77e;
  --info-soft:rgba(71,167,126,.14);
  --backdrop:rgba(6,9,8,.62);
  --shadow-drawer:-20px 0 48px rgba(0,0,0,.55);
  --shadow-modal:0 28px 64px -16px rgba(0,0,0,.7);
  color-scheme:dark;
}

*,*::before,*::after{box-sizing:border-box}
html,body{margin:0;padding:0;min-height:100%}
html{background:var(--bg);color:var(--fg);font-family:var(--font-sans);font-size:var(--t-base);line-height:1.58;-webkit-font-smoothing:antialiased;-moz-osx-font-smoothing:grayscale;text-rendering:optimizeLegibility}
body{min-height:100vh;background:var(--bg);color:var(--fg)}

::selection{background:var(--accent);color:var(--accent-fg)}
[hidden]{display:none!important}

/* ---------- accessibility ---------- */
.skip{position:fixed;top:-64px;left:var(--s-4);z-index:300;background:var(--accent);color:var(--accent-fg);padding:8px 14px;border-radius:var(--r-sm);font-size:var(--t-sm);font-weight:600;text-decoration:none;transition:top var(--dur) var(--ease)}
.skip:focus{top:var(--s-3)}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px}

/* ---------- typography ---------- */
h1,h2,h3{font-family:var(--font-display);margin:0;color:var(--fg);letter-spacing:-.02em;line-height:1.28}
h1{font-size:var(--t-2xl);font-weight:600}
h2{font-size:var(--t-md);font-weight:600}
h3{font-size:var(--t-base);font-weight:600}
p{margin:var(--s-2) 0;max-width:74ch}
a{color:var(--accent);text-decoration:none}
a:hover{text-decoration:underline}
small,.meta{color:var(--fg-muted);font-size:var(--t-sm);line-height:1.5}
code{font-family:var(--font-mono);font-size:.88em;padding:2px 6px;border-radius:4px;background:var(--well);border:1px solid var(--line);color:var(--fg)}
kbd{display:inline-flex;align-items:center;justify-content:center;min-width:20px;height:19px;padding:0 5px;border-radius:4px;background:var(--well);border:1px solid var(--line-strong);color:var(--fg-muted);font-family:var(--font-mono);font-size:11px;line-height:1}

/* ---------- top nameplate bar ---------- */
.app{min-height:100vh;display:flex;flex-direction:column}
.app-bar{position:sticky;top:0;z-index:40;background:var(--bar-bg);border-bottom:1px solid var(--line);--wails-draggable:drag;user-select:none}
.app-bar-inner{max-width:76rem;margin:0 auto;padding:0 var(--s-5);min-height:48px;display:flex;align-items:center;justify-content:space-between;gap:var(--s-4)}
.mark{display:flex;align-items:center;gap:9px;margin:0;white-space:nowrap;flex:0 0 auto;max-width:none}
.brand-icon{width:22px;height:22px;border-radius:5px;flex:0 0 auto;box-shadow:0 0 0 1px var(--line-strong)}
.mark .brand-name{font-size:14.5px;font-weight:650;color:var(--fg);letter-spacing:-.02em}
.mark .app-version{font-family:var(--font-mono);font-size:11px;color:var(--fg-muted);padding:1px 6px;border-radius:4px;background:var(--well);border:1px solid var(--line);font-variant-numeric:tabular-nums}

nav#nav{display:flex;align-items:center;gap:3px;overflow-x:auto;scrollbar-width:none;--wails-draggable:no-drag}
nav#nav::-webkit-scrollbar{display:none}
nav#nav button{position:relative;border:1px solid transparent;background:transparent;color:var(--fg-muted);padding:5px 13px;min-height:32px;border-radius:var(--r-sm);font-size:13.5px;font-weight:500;white-space:nowrap;transition:color var(--dur) var(--ease),background var(--dur) var(--ease)}
nav#nav button:hover{color:var(--fg);background:var(--surface-2)}
nav#nav button[aria-current="page"]{color:var(--fg);font-weight:600;background:var(--surface);border-color:var(--line)}
nav#nav button[aria-current="page"]::after{content:"";position:absolute;left:10px;right:10px;bottom:-9px;height:2px;background:var(--accent);border-radius:2px 2px 0 0}
.nav-badge{display:inline-flex;align-items:center;justify-content:center;min-width:18px;height:17px;padding:0 5px;margin-left:5px;border-radius:var(--r-pill);background:var(--accent-soft);color:var(--accent);font-family:var(--font-mono);font-size:11px;font-weight:600;font-variant-numeric:tabular-nums}

.bar-end{display:flex;align-items:center;gap:6px;--wails-draggable:no-drag}
.cmd-trigger,.theme-trigger{min-height:28px;padding:3px 9px;font-size:12.5px;background:var(--surface);border:1px solid var(--line);color:var(--fg-muted)}
.cmd-trigger:hover,.theme-trigger:hover{color:var(--fg);background:var(--surface-2);border-color:var(--line-strong)}

.win-controls{display:inline-flex;align-items:center;gap:2px;margin-left:4px;padding-left:8px;border-left:1px solid var(--line);--wails-draggable:no-drag}
.win-controls button{min-height:26px;width:28px;height:26px;padding:0;border:0;border-radius:5px;background:transparent;color:var(--fg-muted)}
.win-controls button:hover{background:var(--surface-2);color:var(--fg)}
.win-controls button.win-close:hover{background:var(--danger-soft);color:var(--danger)}

/* ---------- main canvas ---------- */
main#main{flex:1 1 auto;width:100%;max-width:76rem;margin:0 auto;padding:var(--s-5) var(--s-5) var(--s-7)}
main#main:focus{outline:none}

.view-head{display:flex;align-items:center;justify-content:space-between;gap:var(--s-4);margin:0 0 var(--s-4);padding-bottom:var(--s-3);border-bottom:1px solid var(--line)}
.view-head>div:first-child{display:flex;align-items:baseline;flex-wrap:wrap;gap:6px 14px}
.view-head h1{font-size:var(--t-2xl);font-weight:600}
.view-subtitle{margin:0;color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
.view-live{display:inline-flex;align-items:center;gap:8px;min-height:28px;padding:0 11px;border-radius:var(--r-pill);border:1px solid var(--line);background:var(--surface);color:var(--fg-muted);font-size:var(--t-xs);font-weight:550;white-space:nowrap}
.view-live.running{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 40%,transparent);background:var(--ok-soft)}
.view-live.waiting{color:var(--fg);border-color:var(--line-strong);background:var(--surface-2)}
.view-live.paused{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 40%,transparent);background:var(--warn-soft)}
.live-dot{width:7px;height:7px;border-radius:50%;background:currentColor}

#status{display:flex;align-items:center;gap:8px;margin:0 0 var(--s-4);padding:8px 13px;border-radius:var(--r-sm);background:var(--surface);border:1px solid var(--line);color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
#status:empty{display:none}
#status::before{content:"";width:7px;height:7px;border-radius:50%;background:currentColor;flex:0 0 auto}
#status.ok{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 36%,transparent);background:var(--ok-soft)}
#status.fail{color:var(--danger);border-color:color-mix(in srgb,var(--danger) 38%,transparent);background:var(--danger-soft)}
#status.review{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 38%,transparent);background:var(--warn-soft)}
#status.info{color:var(--accent);border-color:color-mix(in srgb,var(--accent) 36%,transparent);background:var(--accent-soft)}

/* ---------- inline non-blocking confirm bar ---------- */
.confirm-bar{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);padding:10px 14px;margin:0 0 var(--s-4);border-radius:var(--r-md);background:var(--danger-soft);border:1px solid color-mix(in srgb,var(--danger) 42%,transparent);color:var(--fg);font-size:var(--t-sm)}
.confirm-actions{display:flex;align-items:center;gap:8px}

/* ---------- buttons ---------- */
button{font:inherit;font-size:var(--t-sm);font-weight:500;display:inline-flex;align-items:center;justify-content:center;gap:7px;min-height:34px;padding:6px 13px;border-radius:var(--r-sm);border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);cursor:pointer;transition:background var(--dur) var(--ease),border-color var(--dur) var(--ease),color var(--dur) var(--ease)}
button:hover{background:var(--surface-2);border-color:color-mix(in srgb,var(--fg) 28%,transparent)}
button:active{background:var(--surface-3)}
button:disabled{opacity:.42;cursor:not-allowed}
button.primary{background:var(--accent);border-color:var(--accent);color:var(--accent-fg);font-weight:600}
button.primary:hover{background:var(--accent-hover);border-color:var(--accent-hover)}
button.danger{background:var(--danger-soft);border-color:color-mix(in srgb,var(--danger) 42%,transparent);color:var(--danger);font-weight:550}
button.danger:hover{background:color-mix(in srgb,var(--danger) 20%,transparent);border-color:var(--danger)}
button.quiet{background:transparent;border-color:transparent;color:var(--fg-muted)}
button.quiet:hover{background:var(--surface-2);color:var(--fg);border-color:var(--line)}

/* ---------- segmented sub-tabs ---------- */
.sub-tabs{display:inline-flex;flex-wrap:wrap;align-items:center;gap:2px;padding:3px;margin:0 0 var(--s-4);background:var(--well);border:1px solid var(--line);border-radius:var(--r-md)}
.sub-tabs button{border:0;background:transparent;color:var(--fg-muted);border-radius:var(--r-sm);padding:6px 14px;min-height:31px;font-size:var(--t-sm);font-weight:500}
.sub-tabs button:hover{color:var(--fg);background:var(--surface)}
.sub-tabs button[aria-pressed="true"]{background:var(--surface);color:var(--fg);font-weight:600;box-shadow:0 1px 2px rgba(0,0,0,.08),inset 0 0 0 1px var(--line)}

/* ---------- studio level-meter overview deck ---------- */
.ops-overview{border-radius:var(--r-lg);padding:var(--s-5);margin:0 0 var(--s-4);background:var(--surface);border:1px solid var(--line)}
.ops-main{display:flex;align-items:flex-start;justify-content:space-between;gap:var(--s-4);margin-bottom:var(--s-4)}
.ops-state{display:inline-flex;align-items:center;gap:7px;padding:4px 11px;border-radius:var(--r-pill);background:var(--well);border:1px solid var(--line);font-size:var(--t-xs);font-weight:600;color:var(--fg-muted);white-space:nowrap;flex:0 0 auto;margin-top:2px}
.ops-overview.running .ops-state{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 40%,transparent);background:var(--ok-soft)}
.ops-overview.waiting .ops-state{color:var(--fg);border-color:var(--line-strong);background:var(--surface-2)}
.ops-overview.paused .ops-state{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 40%,transparent);background:var(--warn-soft)}
.ops-copy{flex:1 1 auto;min-width:0}
.ops-copy h2{font-size:var(--t-lg);font-weight:600;margin:0}
.ops-copy p{margin:3px 0 0;color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
.ops-actions{display:flex;align-items:center;gap:8px;flex:0 0 auto}

.ops-metrics{display:grid;grid-template-columns:repeat(5,minmax(0,1fr));border-top:1px solid var(--line);border-bottom:1px solid var(--line);margin:0 calc(var(--s-5) * -1) var(--s-4);padding:0 var(--s-5)}
.ops-metrics>div{padding:13px 14px 13px 0;border-right:1px solid var(--line);display:flex;flex-direction:column;gap:2px}
.ops-metrics>div:not(:first-child){padding-left:16px}
.ops-metrics>div:last-child{border-right:0}
.metric-value{font-family:var(--font-mono);font-size:23px;font-weight:600;line-height:1.15;color:var(--fg);font-variant-numeric:tabular-nums;letter-spacing:-.02em}
.metric-label{font-size:var(--t-xs);color:var(--fg-muted)}

/* Segmented Studio VU Level Meter */
.pipeline-track{list-style:none;margin:0 0 var(--s-3);padding:0;display:grid;grid-template-columns:repeat(7,minmax(0,1fr));gap:6px}
.pipeline-stage{position:relative;display:flex;flex-direction:column;gap:6px;padding:8px 10px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);font-size:var(--t-xs);color:var(--fg-muted)}
.pipeline-stage::before{content:"";display:block;height:4px;border-radius:2px;background:var(--line-strong);transition:background var(--dur) var(--ease)}
.pipeline-row{display:flex;align-items:center;justify-content:space-between;gap:6px}
.pipeline-index{font-family:var(--font-mono);color:var(--fg-subtle);font-size:11px;display:none}
.pipeline-name{color:var(--fg-muted);font-weight:550;flex:1 1 auto}
.pipeline-count{font-family:var(--font-mono);color:var(--fg-subtle);font-variant-numeric:tabular-nums}
.pipeline-stage.is-active{border-color:color-mix(in srgb,var(--ok) 45%,transparent);background:var(--ok-soft)}
.pipeline-stage.is-active::before{background:var(--ok)}
.pipeline-stage.is-active .pipeline-name,.pipeline-stage.is-active .pipeline-count{color:var(--ok);font-weight:600}
.ops-foot{margin:0;font-size:var(--t-xs);color:var(--fg-subtle);display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);max-width:none}

/* Overview Strips */
.overview-grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:var(--s-4);margin:0 0 var(--s-4)}
.overview-card{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-lg);padding:var(--s-4) var(--s-5);display:flex;flex-direction:column;justify-content:space-between;gap:var(--s-3)}
.overview-card.alert{border-color:color-mix(in srgb,var(--danger) 42%,transparent);background:var(--danger-soft)}
.overview-card.warn{border-color:color-mix(in srgb,var(--warn) 42%,transparent);background:var(--warn-soft)}
.overview-shortcuts{display:flex;flex-wrap:wrap;gap:10px;margin:var(--s-4) 0}

/* ---------- Acquire Page (Unified Link & Search Input) ---------- */
.acquire-stage{max-width:52rem;margin:0 auto var(--s-5)}
.cmd-stage{max-width:52rem;margin:0 auto var(--s-5)}
.cmd-bar{display:flex;align-items:center;gap:10px;padding:7px 7px 7px 16px;border-radius:var(--r-lg);background:var(--surface);border:1px solid var(--line-strong);transition:border-color var(--dur) var(--ease),box-shadow var(--dur) var(--ease)}
.cmd-bar:focus-within{border-color:var(--accent);box-shadow:var(--ring)}
.cmd-icon{color:var(--fg-muted);flex:0 0 auto;display:inline-flex}
.cmd-bar:focus-within .cmd-icon{color:var(--accent)}
.cmd-input{flex:1 1 auto;min-width:0;border:0!important;background:transparent!important;box-shadow:none!important;margin:0!important;padding:9px 4px!important;font-size:15.5px!important;color:var(--fg)!important}
.cmd-input::placeholder{color:var(--fg-subtle)}
.cmd-submit{min-height:38px;padding:0 18px;border-radius:var(--r-md);font-size:14px;flex:0 0 auto}
.acquire-hint-bar{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:8px;margin:var(--s-3) 0}
.cmd-modes{display:flex;align-items:center;flex-wrap:wrap;gap:6px;margin:var(--s-2) 0}
.cmd-mode{border:1px solid var(--line);background:var(--surface);color:var(--fg-muted);border-radius:var(--r-sm);padding:4px 11px;min-height:29px;font-size:13px}
.cmd-mode:hover{color:var(--fg);border-color:var(--line-strong)}
.cmd-mode[aria-pressed="true"]{background:var(--accent-soft);border-color:color-mix(in srgb,var(--accent) 45%,transparent);color:var(--accent);font-weight:600}
.cmd-meta-row{display:grid;grid-template-columns:1fr 1fr;gap:var(--s-3);margin:var(--s-3) 0}
.cmd-meta-row label{margin:0;font-size:12.5px}
.acquire-lists{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:var(--s-4);margin-top:var(--s-5)}

/* ---------- composer / folds / saved lists ---------- */
.task-composer{border:1px solid var(--line);border-radius:var(--r-md);background:var(--surface);margin:0 0 var(--s-4);overflow:hidden}
.task-composer>summary,.composer-group>summary,.advanced-fold>summary{list-style:none;cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:11px 15px}
.task-composer>summary::-webkit-details-marker,.composer-group>summary::-webkit-details-marker,.advanced-fold>summary::-webkit-details-marker{display:none}
.composer-group{border:1px solid var(--line);border-radius:var(--r-md);background:var(--surface);margin-top:var(--s-4);overflow:hidden}
.composer-group>summary strong{display:block;font-size:var(--t-sm);color:var(--fg)}
.composer-group>summary small{display:block;font-size:var(--t-xs);color:var(--fg-muted)}
.composer-group-body,.composer-body{padding:var(--s-4);border-top:1px solid var(--line);background:var(--well)}
.field-grid{display:grid;grid-template-columns:minmax(140px,200px) minmax(0,1fr);gap:var(--s-3);align-items:end}
.field-grid label{margin:0}
.section-badge{display:inline-flex;align-items:center;padding:2px 9px;border-radius:var(--r-pill);background:var(--accent-soft);color:var(--accent);font-size:12px;font-weight:600;white-space:nowrap}
.section-count{display:inline-flex;align-items:center;justify-content:center;min-width:24px;height:22px;padding:0 7px;border-radius:var(--r-pill);background:var(--well);border:1px solid var(--line);font-family:var(--font-mono);font-size:11.5px;color:var(--fg-muted);font-variant-numeric:tabular-nums}
.saved-list{display:grid;gap:6px;margin-top:var(--s-3)}
.saved-playlist{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:9px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line)}
.saved-playlist strong{display:block;font-size:var(--t-sm);color:var(--fg);font-weight:600}
.saved-playlist span{font-size:var(--t-xs);color:var(--fg-muted)}
.saved-playlist-id{font-family:var(--font-mono);font-size:12px;color:var(--fg-subtle)}
.inline-actions{display:flex;align-items:center;flex-wrap:wrap;gap:6px;flex:0 0 auto}
.inline-empty{padding:var(--s-4);text-align:center;border-radius:var(--r-sm);border:1px dashed var(--line-strong);color:var(--fg-subtle);font-size:var(--t-sm)}
.form-note{font-size:var(--t-xs);color:var(--fg-subtle)}

.advanced-fold{margin:var(--s-3) 0;border:1px solid var(--line);border-radius:var(--r-md);background:var(--well);overflow:hidden}
.advanced-fold>summary{font-size:var(--t-sm);font-weight:500;color:var(--fg-muted)}
.advanced-fold>summary::after{content:"展开";font-size:var(--t-xs);color:var(--accent)}
.advanced-fold[open]>summary::after{content:"收起"}
.advanced-fold[open]>summary{border-bottom:1px solid var(--line);color:var(--fg)}
.advanced-fold-body{padding:var(--s-4)}

/* ---------- filter bar & batch bar ---------- */
.task-filter-bar{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);margin:0 0 var(--s-3)}
.task-filters{display:flex;align-items:center;flex-wrap:wrap;gap:4px}
.task-filters button{border:1px solid transparent;background:transparent;color:var(--fg-muted);border-radius:var(--r-sm);padding:5px 11px;min-height:30px;font-size:var(--t-sm)}
.task-filters button span{font-family:var(--font-mono);font-size:12px;opacity:.78;margin-left:5px;font-variant-numeric:tabular-nums}
.task-filters button:hover{color:var(--fg);background:var(--surface)}
.task-filters button[aria-pressed="true"]{background:var(--surface);border-color:color-mix(in srgb,var(--accent) 42%,transparent);color:var(--accent);font-weight:600}
.loaded-count{font-size:var(--t-xs);color:var(--fg-subtle);font-family:var(--font-mono);font-variant-numeric:tabular-nums}

.batch{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);padding:9px 14px;margin:0 0 var(--s-3);border-radius:var(--r-md);background:var(--surface);border:1px solid color-mix(in srgb,var(--accent) 40%,transparent)}
.batch-count{font-size:var(--t-sm);font-weight:600;color:var(--accent);font-family:var(--font-mono)}
.batch-selection,.batch-actions{display:flex;align-items:center;flex-wrap:wrap;gap:6px}
.batch button[data-batch-select]{min-height:28px;padding:3px 10px;font-size:var(--t-xs)}
.batch button[data-batch-action=resume]{border-color:color-mix(in srgb,var(--accent) 45%,transparent);color:var(--accent);background:var(--accent-soft)}

/* ---------- task ledger & status meter ---------- */
.task-list{display:flex;flex-direction:column;border:1px solid var(--line);border-radius:var(--r-lg);background:var(--surface);overflow:hidden}
.task-item{display:grid;grid-template-columns:40px minmax(0,1fr);align-items:stretch;border-bottom:1px solid var(--line);contain:layout style;transition:background var(--dur) var(--ease)}
.task-item:last-child{border-bottom:0}
.task-item.is-active{box-shadow:inset 3px 0 0 var(--ok)}
.task-item.is-review{box-shadow:inset 3px 0 0 var(--warn)}
.task-item.is-failed{box-shadow:inset 3px 0 0 var(--danger)}
.task-item:hover{background:var(--surface-2)}
.task-select{display:flex;align-items:center;justify-content:center;border-right:1px solid var(--line);background:var(--well)}
.task-select input{width:15px;height:15px;accent-color:var(--accent);cursor:pointer;margin:0}
.task-item .card-link{display:flex;align-items:center;justify-content:space-between;gap:12px;width:100%;border:0;border-radius:0;background:transparent;padding:11px 16px;text-align:left;min-height:0}
.task-item .card-link:hover{background:transparent}
.task-main{flex:1 1 auto;min-width:0;display:flex;flex-direction:column;gap:3px}
.task-top{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3)}
.task-title{font-size:var(--t-base);font-weight:600;color:var(--fg);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.task-status{display:flex;align-items:center;gap:6px;flex:0 0 auto}
.task-exec{font-size:12px;color:var(--fg-muted)}
.task-summary{font-size:var(--t-sm);color:var(--fg-muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.task-foot{display:flex;align-items:center;justify-content:space-between;gap:12px;font-size:12px;color:var(--fg-subtle);font-family:var(--font-mono);font-variant-numeric:tabular-nums}
.task-caret{color:var(--fg-subtle);font-size:16px;flex:0 0 auto}

.pill{display:inline-flex;align-items:center;padding:2px 8px;border-radius:var(--r-pill);font-size:11.5px;font-weight:550;background:var(--well);border:1px solid var(--line);color:var(--fg-muted);white-space:nowrap}
.pill.queue{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 38%,transparent);background:var(--ok-soft)}
.pill.review{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 38%,transparent);background:var(--warn-soft)}
.pill.fail{color:var(--danger);border-color:color-mix(in srgb,var(--danger) 38%,transparent);background:var(--danger-soft)}
.pill.partial{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 38%,transparent);background:var(--ok-soft)}

.empty-state{padding:var(--s-6) var(--s-5);text-align:center;border-radius:var(--r-lg);border:1px dashed var(--line-strong);background:var(--surface)}
.empty-state h2{font-size:var(--t-md);margin-bottom:6px}
.empty-state p{margin:0 auto var(--s-4);color:var(--fg-muted);font-size:var(--t-sm)}

.review-summary{display:flex;align-items:center;justify-content:space-between;gap:var(--s-4);padding:var(--s-4) var(--s-5);margin:0 0 var(--s-4);border-radius:var(--r-md);background:var(--surface);border:1px solid color-mix(in srgb,var(--warn) 38%,transparent)}
.section-kicker{display:inline-block;font-size:12px;font-weight:600;color:var(--warn);margin-bottom:3px}

/* ---------- Library Maintenance Plan Nameplate ---------- */
.maintenance-plan{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-lg);padding:var(--s-5);margin:0 0 var(--s-4)}
.plan-grid{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:var(--s-3);margin:var(--s-3) 0}
.plan-item{background:var(--well);border:1px solid var(--line);border-radius:var(--r-md);padding:12px 14px;display:flex;flex-direction:column;justify-content:space-between;gap:10px}
.plan-item-head{display:flex;align-items:center;justify-content:space-between;gap:8px}
.plan-item-head label{margin:0;color:var(--fg);font-weight:600;font-size:var(--t-sm);display:flex;align-items:center;gap:6px}
.plan-stat{font-family:var(--font-mono);font-size:12px;color:var(--fg-muted);font-variant-numeric:tabular-nums}
.plan-foot{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);padding-top:var(--s-3);border-top:1px solid var(--line)}

/* ---------- Settings Left Sidebar + Single Column ---------- */
.settings-layout{display:grid;grid-template-columns:13rem minmax(0,1fr);gap:var(--s-5);align-items:start}
.settings-nav{display:flex;flex-direction:column;gap:3px;position:sticky;top:68px;padding:6px;border-radius:var(--r-md);background:var(--surface);border:1px solid var(--line)}
.settings-nav button{justify-content:flex-start;border:0;background:transparent;color:var(--fg-muted);padding:8px 12px;min-height:34px;border-radius:var(--r-sm);font-size:var(--t-sm);font-weight:500}
.settings-nav button:hover{color:var(--fg);background:var(--surface-2)}
.settings-nav button[aria-pressed="true"]{background:var(--accent-soft);color:var(--accent);font-weight:600}
.settings-main{display:flex;flex-direction:column;gap:var(--s-4);max-width:48rem}
.settings-main article{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-lg);padding:var(--s-5)}

/* ---------- cards & common sections ---------- */
.cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,460px),1fr));gap:var(--s-4);align-items:start}
.cards article{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-lg);padding:var(--s-5);contain:layout style}
.cards article h2,.settings-main article h2{font-size:var(--t-md);margin:0 0 6px;display:flex;align-items:center;justify-content:space-between;gap:var(--s-2)}
.section-heading{display:flex;align-items:flex-start;justify-content:space-between;gap:var(--s-3);margin-bottom:var(--s-3)}
.section-copy{margin:3px 0 0;color:var(--fg-muted);font-size:var(--t-sm)}
.run-state{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:var(--r-pill);font-size:12px;font-weight:600;background:var(--well);border:1px solid var(--line);color:var(--fg-muted);white-space:nowrap}
.run-state.running{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 40%,transparent);background:var(--ok-soft)}
.maintenance-status{padding:9px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);color:var(--fg-muted);font-size:var(--t-sm);margin:var(--s-3) 0}
.maintenance-status.running{border-color:color-mix(in srgb,var(--ok) 40%,transparent);color:var(--fg)}

.priority-ribbon{display:flex;align-items:center;flex-wrap:wrap;gap:8px;padding:10px 14px;border-radius:var(--r-md);background:var(--surface);border:1px solid var(--line);font-size:13px;color:var(--fg-muted)}
.priority-node{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);color:var(--fg-muted);font-weight:500}
.priority-node.on{background:var(--ok-soft);border-color:color-mix(in srgb,var(--ok) 42%,transparent);color:var(--ok);font-weight:600}
.priority-arrow{color:var(--fg-subtle);font-family:var(--font-mono)}

/* ---------- forms & controls ---------- */
label{display:block;margin:var(--s-3) 0 var(--s-2);font-size:var(--t-sm);color:var(--fg-muted);font-weight:500}
input[type="text"],input[type="password"],input[type="number"],input[type="url"],select,textarea{display:block;width:100%;margin-top:5px;padding:8px 11px;border-radius:var(--r-sm);border:1px solid var(--line-strong);background:var(--well);color:var(--fg);font:inherit;font-size:var(--t-sm);transition:border-color var(--dur) var(--ease),box-shadow var(--dur) var(--ease)}
input:focus,select:focus,textarea:focus{outline:none;border-color:var(--accent);box-shadow:var(--ring)}
input[type="checkbox"],input[type="radio"]{width:15px;height:15px;accent-color:var(--accent);vertical-align:middle;margin-right:6px;cursor:pointer}
fieldset{border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-3) var(--s-4);margin:var(--s-3) 0;background:var(--well)}
legend{padding:0 6px;font-size:var(--t-xs);color:var(--fg-muted);font-weight:600}

.option-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:var(--s-2) var(--s-4);margin:var(--s-3) 0}
.option-grid label{margin:0;display:flex;align-items:center;gap:6px;color:var(--fg);white-space:nowrap}
.option-grid input[type="text"]{width:70px;margin-top:0;padding:5px 9px}
.action-row{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin:var(--s-3) 0}
.action-row.compact{margin:var(--s-2) 0}
.selection-toolbar{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:8px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);margin:var(--s-3) 0}
.selection-count{font-family:var(--font-mono);font-size:var(--t-xs);color:var(--accent);font-weight:600;font-variant-numeric:tabular-nums}
.pagination{display:flex;align-items:center;gap:var(--s-3);margin:var(--s-3) 0}
.pick-list,.file-picker{display:grid;gap:2px;max-height:22rem;overflow:auto;border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-2) var(--s-3);margin:var(--s-3) 0;background:var(--well)}
.pick-row{display:flex;align-items:center;gap:8px;font-size:var(--t-sm);padding:5px 4px;border-bottom:1px solid var(--line);color:var(--fg);contain:layout style}
.pick-row:last-child{border-bottom:0}

/* ---------- Slide-Over Detail Drawer (preserves background list context) ---------- */
.drawer-backdrop{position:fixed;inset:0;z-index:80;background:var(--backdrop)}
.detail-drawer{position:fixed;top:0;right:0;bottom:0;z-index:90;width:min(36rem,92vw);background:var(--surface);border-left:1px solid var(--line-strong);box-shadow:var(--shadow-drawer);padding:var(--s-5);overflow-y:auto}
.drawer-head{display:flex;align-items:center;justify-content:space-between;padding-bottom:var(--s-3);margin-bottom:var(--s-3);border-bottom:1px solid var(--line)}
#detail h2{font-size:var(--t-xl);margin:0 0 var(--s-3)}
#note{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-lg);padding:var(--s-5);margin:var(--s-4) 0}
dl{display:grid;grid-template-columns:130px minmax(0,1fr);gap:9px var(--s-4);margin:var(--s-3) 0;padding:var(--s-4);border-radius:var(--r-md);background:var(--well);border:1px solid var(--line)}
dt{color:var(--fg-muted);font-size:var(--t-xs);font-weight:600}
dd{margin:0;color:var(--fg);font-size:var(--t-sm);word-break:break-word}
#detail-actions,#torrent-actions{display:flex;flex-wrap:wrap;gap:8px;margin:var(--s-3) 0}
.review-box{margin-top:var(--s-4);padding-top:var(--s-4);border-top:1px solid var(--line)}

/* ---------- Ctrl+K Command Palette ---------- */
.palette-backdrop{position:fixed;inset:0;z-index:120;background:var(--backdrop);display:flex;align-items:flex-start;justify-content:center;padding:11vh var(--s-4) var(--s-4)}
.palette{width:min(36rem,100%);background:var(--surface);border:1px solid var(--line-strong);border-radius:var(--r-lg);box-shadow:var(--shadow-modal);overflow:hidden}
.palette-input{width:100%;margin:0!important;padding:14px 16px!important;border:0!important;border-bottom:1px solid var(--line)!important;border-radius:0!important;background:var(--surface)!important;font-size:15px!important;box-shadow:none!important}
.palette-list{list-style:none;margin:0;padding:6px;max-height:21rem;overflow-y:auto}
.palette-item{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:9px 12px;border-radius:var(--r-sm);cursor:pointer;font-size:var(--t-sm);color:var(--fg)}
.palette-item:hover,.palette-item[aria-selected="true"]{background:var(--accent-soft);color:var(--accent)}
.palette-item small{color:var(--fg-muted);font-size:12px}

/* ---------- responsive ---------- */
@media (max-width:960px){
  .app-bar-inner,main#main{padding-left:var(--s-4);padding-right:var(--s-4)}
  .ops-metrics{grid-template-columns:repeat(3,minmax(0,1fr))}
  .pipeline-track{grid-template-columns:repeat(4,minmax(0,1fr))}
  .plan-grid{grid-template-columns:repeat(2,minmax(0,1fr))}
  .settings-layout{grid-template-columns:minmax(0,1fr)}
  .settings-nav{position:static;flex-direction:row;flex-wrap:wrap}
  .overview-grid,.acquire-lists{grid-template-columns:minmax(0,1fr)}
}
@media (max-width:720px){
  .app-bar-inner{flex-direction:column;align-items:stretch;padding-top:8px;padding-bottom:6px;gap:6px}
  .view-head{flex-direction:column;align-items:flex-start;gap:var(--s-2)}
  .ops-main{flex-direction:column}
  .ops-metrics{grid-template-columns:repeat(2,minmax(0,1fr));margin:0 0 var(--s-4);padding:0}
  .ops-metrics>div{border-right:0;padding:10px 8px}
  .pipeline-track,.plan-grid,.cmd-meta-row{grid-template-columns:minmax(0,1fr)}
  .cards{grid-template-columns:minmax(0,1fr)}
  dl{grid-template-columns:minmax(0,1fr);gap:4px}
  .selection-toolbar,.review-summary{flex-direction:column;align-items:flex-start}
}
@media (prefers-reduced-motion:reduce){
  *,*::before,*::after{transition:none!important;animation:none!important}
}
/* 曲库自动养护与最近动态卡片视觉精修：柔和内边距、圆角与分割线衔接 */
.overview-card{padding:20px 22px;border-radius:var(--r-lg,14px);gap:14px}
.overview-card .section-heading{margin-bottom:6px;gap:12px;align-items:center}
.overview-card .meta{line-height:1.65;margin:4px 0 8px}
.overview-card .task-list,.overview-card .saved-list{display:flex;flex-direction:column;gap:8px;margin-top:8px}
.overview-card .task-row,.overview-card .saved-playlist{padding:11px 14px;border-radius:10px;border:1px solid var(--line,rgba(128,128,128,.18));background:var(--surface-2,rgba(128,128,128,.04));transition:border-color .15s ease,background .15s ease}
.overview-card .task-row:hover,.overview-card .saved-playlist:hover{border-color:var(--accent,rgba(128,128,128,.35))}
`
