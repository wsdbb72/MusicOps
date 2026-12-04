package app

// appCSS implements the MusicOps Mastering Console design system, crafted under
// frontend-design principles: carbon-slate ground (#111110), brushed-chassis
// surfaces (#181816 / #21201D), warm ivory ink (#F2EFE9), and a single analog
// Hi-Res brass accent (#E2A857). Restraint over decoration, hairline structure
// over floating card kits, and hardware-accelerated layout containment.
const appCSS = `/* MusicOps — Mastering Console Design System (frontend-design) */
:root{
  --bg:#111110;
  --surface:#181816;
  --surface-2:#21201d;
  --surface-3:#2a2925;
  --well:#141412;
  --fg:#f2efe9;
  --fg-muted:#98938a;
  --fg-subtle:#6e6a62;
  --line:rgba(242,239,233,.085);
  --line-strong:rgba(242,239,233,.16);
  --line-focus:rgba(226,168,87,.58);
  --accent:#e2a857;
  --accent-hover:#edb96e;
  --accent-fg:#15130f;
  --accent-soft:rgba(226,168,87,.13);
  --ok:#5ec28a;
  --ok-soft:rgba(94,194,138,.12);
  --warn:#e5b567;
  --warn-soft:rgba(229,181,103,.13);
  --danger:#e06c65;
  --danger-soft:rgba(224,108,101,.13);
  --info:#e2a857;
  --info-soft:rgba(226,168,87,.13);
  --font-display:"PingFang SC","Hiragino Sans GB","Microsoft YaHei UI","Segoe UI",system-ui,-apple-system,sans-serif;
  --font-sans:"PingFang SC","Hiragino Sans GB","Microsoft YaHei UI","Segoe UI",system-ui,-apple-system,sans-serif;
  --font-ui:"PingFang SC","Hiragino Sans GB","Microsoft YaHei UI","Segoe UI",system-ui,-apple-system,sans-serif;
  --font-mono:"JetBrains Mono","Cascadia Mono","SFMono-Regular",ui-monospace,Consolas,monospace;
  --ring:0 0 0 3px var(--accent-soft);
  --t-xs:12.5px;
  --t-sm:13.5px;
  --t-base:14.5px;
  --t-md:16px;
  --t-lg:19px;
  --t-xl:23px;
  --t-2xl:26px;
  --s-1:4px;
  --s-2:8px;
  --s-3:12px;
  --s-4:16px;
  --s-5:24px;
  --s-6:32px;
  --s-7:48px;
  --r-sm:6px;
  --r-md:10px;
  --r-lg:14px;
  --r-pill:999px;
  --ease:cubic-bezier(.22,1,.36,1);
  --dur:140ms;
}

*,*::before,*::after{box-sizing:border-box}
html,body{margin:0;padding:0;min-height:100%}
html{background:var(--bg);color:var(--fg);font-family:var(--font-sans);font-size:var(--t-base);line-height:1.6;-webkit-font-smoothing:antialiased;-moz-osx-font-smoothing:grayscale;text-rendering:optimizeLegibility;color-scheme:dark}
body{min-height:100vh;background:var(--bg);color:var(--fg)}

::selection{background:var(--accent);color:var(--accent-fg)}
[hidden]{display:none!important}

/* ---------- accessibility ---------- */
.skip{position:fixed;top:-64px;left:var(--s-4);z-index:200;background:var(--accent);color:var(--accent-fg);padding:8px 14px;border-radius:var(--r-sm);font-size:var(--t-sm);font-weight:600;text-decoration:none;transition:top var(--dur) var(--ease)}
.skip:focus{top:var(--s-3)}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px}

/* ---------- typography ---------- */
h1,h2,h3{font-family:var(--font-display);margin:0;color:var(--fg);letter-spacing:-.025em;line-height:1.25}
h1{font-size:var(--t-2xl);font-weight:600}
h2{font-size:var(--t-md);font-weight:600}
h3{font-size:var(--t-base);font-weight:600}
p{margin:var(--s-2) 0;max-width:74ch}
a{color:var(--accent);text-decoration:none}
a:hover{text-decoration:underline}
small,.meta{color:var(--fg-muted);font-size:var(--t-sm);line-height:1.55}
code{font-family:var(--font-mono);font-size:.88em;padding:2px 6px;border-radius:5px;background:var(--well);border:1px solid var(--line);color:var(--fg)}
kbd{display:inline-flex;align-items:center;justify-content:center;min-width:20px;height:20px;padding:0 5px;border-radius:4px;background:var(--well);border:1px solid var(--line-strong);color:var(--fg-muted);font-family:var(--font-mono);font-size:11px;line-height:1}

/* ---------- shell & frameless console bar ---------- */
.app{min-height:100vh;display:flex;flex-direction:column}
.app-bar{position:sticky;top:0;z-index:40;background:rgba(17,17,16,.96);border-bottom:1px solid var(--line);--wails-draggable:drag;user-select:none}
.app-bar-inner{max-width:74rem;margin:0 auto;padding:0 var(--s-5);min-height:48px;display:flex;align-items:center;justify-content:space-between;gap:var(--s-4)}
.mark{display:flex;align-items:center;gap:9px;margin:0;white-space:nowrap;flex:0 0 auto;max-width:none}
.brand-icon{width:22px;height:22px;border-radius:5px;flex:0 0 auto;box-shadow:0 0 0 1px var(--line-strong)}
.mark .brand-name{font-size:14.5px;font-weight:650;color:var(--fg);letter-spacing:-.02em}
.mark .app-version{font-family:var(--font-mono);font-size:11px;color:var(--fg-muted);padding:1px 6px;border-radius:4px;background:var(--surface);border:1px solid var(--line)}

nav#nav{display:flex;align-items:center;gap:2px;overflow-x:auto;scrollbar-width:none;--wails-draggable:no-drag}
nav#nav::-webkit-scrollbar{display:none}
nav#nav button{position:relative;border:0;background:transparent;color:var(--fg-muted);padding:6px 12px;min-height:32px;border-radius:var(--r-sm);font-size:13.5px;font-weight:500;white-space:nowrap;transition:color var(--dur) var(--ease),background var(--dur) var(--ease)}
nav#nav button:hover{color:var(--fg);background:rgba(242,239,233,.05)}
nav#nav button[aria-current="page"]{color:var(--fg);font-weight:600;background:var(--surface-2)}
nav#nav button[aria-current="page"]::after{content:"";position:absolute;left:10px;right:10px;bottom:-8px;height:2px;background:var(--accent);border-radius:2px 2px 0 0}

.win-controls{display:inline-flex;align-items:center;gap:2px;margin-left:6px;padding-left:10px;border-left:1px solid var(--line);--wails-draggable:no-drag}
.win-controls button{min-height:26px;width:28px;height:26px;padding:0;border:0;border-radius:5px;background:transparent;color:var(--fg-muted)}
.win-controls button:hover{background:var(--surface-2);color:var(--fg)}
.win-controls button.win-close:hover{background:rgba(224,108,101,.22);color:#f3a09b}

/* ---------- main canvas ---------- */
main#main{flex:1 1 auto;width:100%;max-width:74rem;margin:0 auto;padding:var(--s-5) var(--s-5) var(--s-7)}
main#main:focus{outline:none}

.view-head{display:flex;align-items:center;justify-content:space-between;gap:var(--s-4);margin:0 0 var(--s-5);padding-bottom:var(--s-3);border-bottom:1px solid var(--line)}
.view-head>div:first-child{display:flex;align-items:baseline;flex-wrap:wrap;gap:6px 14px}
.view-head h1{font-size:var(--t-2xl);font-weight:600}
.view-subtitle{margin:0;color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
.view-live{display:inline-flex;align-items:center;gap:8px;min-height:28px;padding:0 11px;border-radius:var(--r-pill);border:1px solid var(--line);background:var(--surface);color:var(--fg-muted);font-size:var(--t-xs);font-weight:500;white-space:nowrap}
.view-live.running{color:var(--accent);border-color:rgba(226,168,87,.35);background:var(--accent-soft)}
.view-live.waiting{color:var(--fg);border-color:var(--line-strong);background:var(--surface-2)}
.view-live.paused{color:var(--warn);border-color:rgba(229,181,103,.35);background:var(--warn-soft)}
.live-dot{width:6px;height:6px;border-radius:50%;background:currentColor}

#status{display:flex;align-items:center;gap:8px;margin:0 0 var(--s-4);padding:9px 13px;border-radius:var(--r-sm);background:var(--surface);border:1px solid var(--line);color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
#status:empty{display:none}
#status::before{content:"";width:6px;height:6px;border-radius:50%;background:currentColor;flex:0 0 auto}
#status.ok{color:var(--ok);border-color:rgba(94,194,138,.32);background:var(--ok-soft)}
#status.fail{color:var(--danger);border-color:rgba(224,108,101,.34);background:var(--danger-soft)}
#status.review{color:var(--warn);border-color:rgba(229,181,103,.34);background:var(--warn-soft)}
#status.info{color:var(--accent);border-color:rgba(226,168,87,.32);background:var(--accent-soft)}

/* ---------- buttons (restraint & crisp tactile states) ---------- */
button{font:inherit;font-size:var(--t-sm);font-weight:500;display:inline-flex;align-items:center;justify-content:center;gap:7px;min-height:34px;padding:6px 13px;border-radius:var(--r-sm);border:1px solid var(--line-strong);background:var(--surface-2);color:var(--fg);cursor:pointer;transition:background var(--dur) var(--ease),border-color var(--dur) var(--ease),color var(--dur) var(--ease)}
button:hover{background:var(--surface-3);border-color:rgba(242,239,233,.26)}
button:active{background:var(--well)}
button:disabled{opacity:.38;cursor:not-allowed}
button.primary{background:var(--accent);border-color:var(--accent);color:var(--accent-fg);font-weight:600}
button.primary:hover{background:var(--accent-hover);border-color:var(--accent-hover)}
button.danger{background:var(--danger-soft);border-color:rgba(224,108,101,.36);color:var(--danger)}
button.danger:hover{background:rgba(224,108,101,.2);border-color:rgba(224,108,101,.55)}
button.quiet{background:transparent;border-color:transparent;color:var(--fg-muted)}
button.quiet:hover{background:var(--surface-2);color:var(--fg);border-color:var(--line)}

/* ---------- segmented sub-tabs ---------- */
.sub-tabs{display:inline-flex;flex-wrap:wrap;align-items:center;gap:2px;padding:3px;margin:0 0 var(--s-5);background:var(--well);border:1px solid var(--line);border-radius:var(--r-md)}
.sub-tabs button{border:0;background:transparent;color:var(--fg-muted);border-radius:var(--r-sm);padding:6px 14px;min-height:32px;font-size:var(--t-sm);font-weight:500}
.sub-tabs button:hover{color:var(--fg);background:var(--surface)}
.sub-tabs button[aria-pressed="true"]{background:var(--surface-2);color:var(--accent);font-weight:600;box-shadow:inset 0 0 0 1px rgba(226,168,87,.26)}

/* ---------- mastering status console (unified deck, not fragmented cards) ---------- */
.ops-overview{position:relative;border-radius:var(--r-md);padding:var(--s-5);margin:0 0 var(--s-5);background:var(--surface);border:1px solid var(--line)}
.ops-overview::before{content:"";position:absolute;top:0;left:0;right:0;height:1px;background:linear-gradient(90deg,transparent,rgba(226,168,87,.55) 20%,rgba(226,168,87,.55) 80%,transparent)}
.ops-main{display:flex;align-items:flex-start;justify-content:space-between;gap:var(--s-4);margin-bottom:var(--s-4)}
.ops-state{display:inline-flex;align-items:center;gap:7px;padding:4px 11px;border-radius:var(--r-pill);background:var(--well);border:1px solid var(--line);font-size:var(--t-xs);font-weight:600;color:var(--fg-muted);white-space:nowrap;flex:0 0 auto;margin-top:2px}
.ops-overview.running .ops-state{color:var(--accent);border-color:rgba(226,168,87,.4);background:var(--accent-soft)}
.ops-overview.waiting .ops-state{color:var(--fg);border-color:var(--line-strong);background:var(--surface-2)}
.ops-overview.paused .ops-state{color:var(--warn);border-color:rgba(229,181,103,.38);background:var(--warn-soft)}
.ops-copy{flex:1 1 auto;min-width:0}
.ops-copy h2{font-size:var(--t-lg);font-weight:600;margin:0}
.ops-copy p{margin:3px 0 0;color:var(--fg-muted);font-size:var(--t-sm);max-width:none}
.ops-actions{display:flex;align-items:center;gap:8px;flex:0 0 auto}

.ops-metrics{display:grid;grid-template-columns:repeat(5,minmax(0,1fr));border-top:1px solid var(--line);border-bottom:1px solid var(--line);margin:0 calc(var(--s-5) * -1) var(--s-4);padding:0 var(--s-5)}
.ops-metrics>div{padding:14px 14px 14px 0;border-right:1px solid var(--line);display:flex;flex-direction:column;gap:2px}
.ops-metrics>div:not(:first-child){padding-left:16px}
.ops-metrics>div:last-child{border-right:0}
.metric-value{font-family:var(--font-mono);font-size:24px;font-weight:500;line-height:1.15;color:var(--fg);font-variant-numeric:tabular-nums;letter-spacing:-.02em}
.metric-label{font-size:var(--t-xs);color:var(--fg-muted)}

.pipeline-track{list-style:none;margin:0 0 var(--s-3);padding:0;display:grid;grid-template-columns:repeat(7,minmax(0,1fr));gap:6px}
.pipeline-stage{display:flex;align-items:center;justify-content:space-between;gap:6px;padding:7px 10px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);font-size:var(--t-xs);color:var(--fg-muted)}
.pipeline-index{font-family:var(--font-mono);color:var(--fg-subtle);font-size:11px}
.pipeline-name{color:var(--fg-muted);font-weight:500;flex:1 1 auto}
.pipeline-count{font-family:var(--font-mono);color:var(--fg-subtle)}
.pipeline-stage.is-active{border-color:rgba(226,168,87,.45);background:var(--accent-soft)}
.pipeline-stage.is-active .pipeline-name,.pipeline-stage.is-active .pipeline-count,.pipeline-stage.is-active .pipeline-index{color:var(--accent);font-weight:600}
.ops-foot{margin:0;font-size:var(--t-xs);color:var(--fg-subtle);display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);max-width:none}

/* ---------- collapsible composer & advanced folds ---------- */
.task-composer{border:1px solid var(--line);border-radius:var(--r-md);background:var(--surface);margin:0 0 var(--s-5);overflow:hidden}
.task-composer:hover{border-color:var(--line-strong)}
.task-composer>summary{list-style:none;cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:var(--s-4);padding:12px 16px}
.task-composer>summary::-webkit-scrollbar,.task-composer>summary::-webkit-details-marker{display:none}
.composer-mark{width:28px;height:28px;border-radius:var(--r-sm);background:var(--accent-soft);border:1px solid rgba(226,168,87,.32);position:relative;flex:0 0 auto}
.composer-mark::before,.composer-mark::after{content:"";position:absolute;left:50%;top:50%;background:var(--accent);border-radius:1px;transform:translate(-50%,-50%)}
.composer-mark::before{width:11px;height:1.6px}
.composer-mark::after{width:1.6px;height:11px}
.composer-copy{flex:1 1 auto;display:flex;flex-direction:column;gap:1px}
.composer-copy strong{font-size:var(--t-base);font-weight:600;color:var(--fg)}
.composer-copy small{font-size:var(--t-xs);color:var(--fg-muted)}
.composer-toggle{font-size:var(--t-xs);color:var(--accent);font-weight:550;padding:3px 10px;border-radius:var(--r-pill);background:var(--accent-soft)}
.composer-body{padding:var(--s-5);border-top:1px solid var(--line);background:var(--well)}
.composer-grid{display:grid;gap:var(--s-4)}
.composer-section{padding:var(--s-4);border-radius:var(--r-md);background:var(--surface);border:1px solid var(--line)}
.composer-section-primary{border-color:rgba(226,168,87,.3)}
.field-grid{display:grid;grid-template-columns:minmax(140px,200px) minmax(0,1fr);gap:var(--s-3);align-items:end}
.field-grid label{margin:0}
.section-badge{display:inline-flex;align-items:center;padding:2px 9px;border-radius:var(--r-pill);background:var(--accent-soft);color:var(--accent);font-size:12px;font-weight:600;white-space:nowrap}
.section-count{display:inline-flex;align-items:center;justify-content:center;min-width:24px;height:22px;padding:0 7px;border-radius:var(--r-pill);background:var(--well);border:1px solid var(--line);font-family:var(--font-mono);font-size:11.5px;color:var(--fg-muted)}
.saved-list{display:grid;gap:6px;margin-top:var(--s-3)}
.saved-playlist{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:9px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line)}
.saved-playlist strong{display:block;font-size:var(--t-sm);color:var(--fg);font-weight:600}
.saved-playlist span{font-size:var(--t-xs);color:var(--fg-muted)}
.saved-playlist-id{font-family:var(--font-mono);font-size:12px;color:var(--fg-subtle)}
.inline-actions{display:flex;align-items:center;flex-wrap:wrap;gap:6px;flex:0 0 auto}
.inline-empty{padding:var(--s-4);text-align:center;border-radius:var(--r-sm);border:1px dashed var(--line);color:var(--fg-subtle);font-size:var(--t-sm)}
.form-note{font-size:var(--t-xs);color:var(--fg-subtle)}
.composer-group{border:1px solid var(--line);border-radius:var(--r-md);background:var(--surface);overflow:hidden}
.composer-group>summary{list-style:none;cursor:pointer;display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:11px 15px}
.composer-group>summary::-webkit-details-marker{display:none}
.composer-group>summary strong{display:block;font-size:var(--t-sm);color:var(--fg)}
.composer-group>summary small{display:block;font-size:var(--t-xs);color:var(--fg-muted)}
.composer-group-body{padding:var(--s-4);border-top:1px solid var(--line);background:var(--well)}

.advanced-fold{margin:var(--s-4) 0;border:1px solid var(--line);border-radius:var(--r-md);background:var(--well);overflow:hidden}
.advanced-fold>summary{cursor:pointer;list-style:none;padding:10px 14px;font-size:var(--t-sm);font-weight:500;color:var(--fg-muted);display:flex;align-items:center;justify-content:space-between}
.advanced-fold>summary::-webkit-details-marker{display:none}
.advanced-fold>summary::after{content:"展开";font-size:var(--t-xs);color:var(--accent)}
.advanced-fold[open]>summary::after{content:"收起"}
.advanced-fold[open]>summary{border-bottom:1px solid var(--line);color:var(--fg)}
.advanced-fold-body{padding:var(--s-4)}

/* ---------- filter bar & batch bar ---------- */
.task-filter-bar{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);margin:0 0 var(--s-3)}
.task-filters{display:flex;align-items:center;flex-wrap:wrap;gap:4px}
.task-filters button{border:1px solid transparent;background:transparent;color:var(--fg-muted);border-radius:var(--r-sm);padding:5px 11px;min-height:30px;font-size:var(--t-sm)}
.task-filters button span{font-family:var(--font-mono);font-size:12px;opacity:.75;margin-left:5px}
.task-filters button:hover{color:var(--fg);background:var(--surface)}
.task-filters button[aria-pressed="true"]{background:var(--surface-2);border-color:rgba(226,168,87,.35);color:var(--accent);font-weight:600}
.loaded-count{font-size:var(--t-xs);color:var(--fg-subtle);font-family:var(--font-mono)}

.batch{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:var(--s-3);padding:9px 14px;margin:0 0 var(--s-3);border-radius:var(--r-md);background:var(--surface-2);border:1px solid rgba(226,168,87,.34)}
.batch-count{font-size:var(--t-sm);font-weight:600;color:var(--accent);font-family:var(--font-mono)}
.batch-selection,.batch-actions{display:flex;align-items:center;flex-wrap:wrap;gap:6px}
.batch button[data-batch-select]{min-height:28px;padding:3px 10px;font-size:var(--t-xs)}
.batch button[data-batch-action=resume]{border-color:rgba(226,168,87,.45);color:var(--accent);background:var(--accent-soft)}

/* ---------- hairline task ledger (unified list, zero hover bounce) ---------- */
.task-list{display:flex;flex-direction:column;border:1px solid var(--line);border-radius:var(--r-md);background:var(--surface);overflow:hidden}
.task-item{display:grid;grid-template-columns:40px minmax(0,1fr);align-items:stretch;border-bottom:1px solid var(--line);contain:layout style;transition:background var(--dur) var(--ease)}
.task-item:last-child{border-bottom:0}
.task-item.is-active{box-shadow:inset 3px 0 0 var(--accent)}
.task-item:hover{background:var(--surface-2)}
.task-select{display:flex;align-items:center;justify-content:center;border-right:1px solid var(--line);background:var(--well)}
.task-select input{width:15px;height:15px;accent-color:var(--accent);cursor:pointer;margin:0}
.task-item .card-link{display:flex;align-items:center;justify-content:space-between;gap:12px;width:100%;border:0;border-radius:0;background:transparent;padding:12px 16px;text-align:left;min-height:0}
.task-item .card-link:hover{background:transparent}
.task-main{flex:1 1 auto;min-width:0;display:flex;flex-direction:column;gap:4px}
.task-top{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3)}
.task-title{font-size:var(--t-base);font-weight:600;color:var(--fg);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.task-status{display:flex;align-items:center;gap:6px;flex:0 0 auto}
.task-exec{font-size:12px;color:var(--fg-muted)}
.task-summary{font-size:var(--t-sm);color:var(--fg-muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.task-foot{display:flex;align-items:center;justify-content:space-between;gap:12px;font-size:12px;color:var(--fg-subtle);font-family:var(--font-mono)}
.task-caret{color:var(--fg-subtle);font-size:16px;flex:0 0 auto}

.pill{display:inline-flex;align-items:center;padding:2px 8px;border-radius:var(--r-pill);font-size:11.5px;font-weight:550;background:var(--well);border:1px solid var(--line);color:var(--fg-muted);white-space:nowrap}
.pill.queue{color:var(--accent);border-color:rgba(226,168,87,.38);background:var(--accent-soft)}
.pill.review{color:var(--warn);border-color:rgba(229,181,103,.38);background:var(--warn-soft)}
.pill.fail{color:var(--danger);border-color:rgba(224,108,101,.38);background:var(--danger-soft)}
.pill.partial{color:var(--ok);border-color:rgba(94,194,138,.36);background:var(--ok-soft)}

.empty-state{padding:var(--s-7) var(--s-5);text-align:center;border-radius:var(--r-md);border:1px dashed var(--line-strong);background:var(--surface)}
.empty-state h2{font-size:var(--t-md);margin-bottom:6px}
.empty-state p{margin:0 auto var(--s-4);color:var(--fg-muted);font-size:var(--t-sm)}

.review-summary{display:flex;align-items:center;justify-content:space-between;gap:var(--s-4);padding:var(--s-4) var(--s-5);margin:0 0 var(--s-4);border-radius:var(--r-md);background:var(--surface);border:1px solid rgba(229,181,103,.32)}
.section-kicker{display:inline-block;font-size:12px;font-weight:600;color:var(--warn);margin-bottom:4px}

/* ---------- settings / library / sources deck & command search ---------- */
.cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,460px),1fr));gap:var(--s-4);align-items:start}
.cards article{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-5);contain:layout style}
.cards article:hover{border-color:var(--line-strong)}

.cmd-stage{max-width:48rem;margin:var(--s-5) auto var(--s-6)}
.cmd-bar{display:flex;align-items:center;gap:12px;padding:8px 8px 8px 18px;border-radius:var(--r-lg);background:var(--surface);border:1px solid var(--line-strong);box-shadow:inset 0 1px 0 rgba(242,239,233,.05),0 20px 44px -24px rgba(0,0,0,.82);transition:border-color var(--dur) var(--ease),box-shadow var(--dur) var(--ease)}
.cmd-bar:focus-within{border-color:var(--accent);box-shadow:inset 0 1px 0 rgba(242,239,233,.08),0 0 0 3px var(--accent-soft),0 20px 44px -24px rgba(0,0,0,.82)}
.cmd-icon{color:var(--fg-muted);flex:0 0 auto;display:inline-flex}
.cmd-bar:focus-within .cmd-icon{color:var(--accent)}
.cmd-input{flex:1 1 auto;min-width:0;border:0!important;background:transparent!important;box-shadow:none!important;margin:0!important;padding:10px 4px!important;font-size:16px!important;color:var(--fg)!important}
.cmd-input::placeholder{color:var(--fg-subtle)}
.cmd-submit{min-height:38px;padding:0 18px;border-radius:var(--r-md);font-size:14px;flex:0 0 auto}
.cmd-modes{display:flex;align-items:center;flex-wrap:wrap;gap:6px;margin:var(--s-3) 0}
.cmd-mode{border:1px solid var(--line);background:var(--surface);color:var(--fg-muted);border-radius:var(--r-sm);padding:5px 12px;min-height:30px;font-size:13px}
.cmd-mode:hover{color:var(--fg);border-color:var(--line-strong)}
.cmd-mode[aria-pressed="true"]{background:var(--accent-soft);border-color:rgba(226,168,87,.45);color:var(--accent);font-weight:600}
.cmd-meta-row{display:grid;grid-template-columns:1fr 1fr;gap:var(--s-3);margin:var(--s-3) 0}
.cmd-meta-row label{margin:0;font-size:12.5px}

.priority-ribbon{display:flex;align-items:center;flex-wrap:wrap;gap:8px;padding:10px 14px;margin:0 0 var(--s-4);border-radius:var(--r-md);background:var(--surface);border:1px solid var(--line);font-size:13px;color:var(--fg-muted)}
.priority-node{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);color:var(--fg-muted);font-weight:500}
.priority-node.on{background:var(--accent-soft);border-color:rgba(226,168,87,.42);color:var(--accent);font-weight:600}
.priority-arrow{color:var(--fg-subtle);font-family:var(--font-mono)}
.priority-chain{display:flex;align-items:center;flex-wrap:wrap;gap:6px;margin:var(--s-2) 0 var(--s-3);font-size:12.5px}
.priority-step{padding:3px 9px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);color:var(--fg-muted)}
.priority-step.active{background:var(--accent-soft);border-color:rgba(226,168,87,.42);color:var(--accent);font-weight:600}

.cards article h2{font-size:var(--t-md);margin:0 0 6px;display:flex;align-items:center;justify-content:space-between;gap:var(--s-2)}
.section-heading{display:flex;align-items:flex-start;justify-content:space-between;gap:var(--s-3);margin-bottom:var(--s-3)}
.section-copy{margin:4px 0 0;color:var(--fg-muted);font-size:var(--t-sm)}
.run-state{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:var(--r-pill);font-size:12px;font-weight:600;background:var(--well);border:1px solid var(--line);color:var(--fg-muted);white-space:nowrap}
.run-state.running{color:var(--accent);border-color:rgba(226,168,87,.38);background:var(--accent-soft)}
.maintenance-status{padding:10px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);color:var(--fg-muted);font-size:var(--t-sm);margin:var(--s-3) 0}
.maintenance-status.running{border-color:rgba(226,168,87,.4);color:var(--fg)}

/* ---------- forms & recessed controls ---------- */
label{display:block;margin:var(--s-3) 0 var(--s-2);font-size:var(--t-sm);color:var(--fg-muted);font-weight:500}
input[type="text"],input[type="password"],input[type="number"],input[type="url"],select,textarea{display:block;width:100%;margin-top:5px;padding:8px 11px;border-radius:var(--r-sm);border:1px solid var(--line-strong);background:var(--well);color:var(--fg);font:inherit;font-size:var(--t-sm);transition:border-color var(--dur) var(--ease),box-shadow var(--dur) var(--ease)}
input:hover,select:hover,textarea:hover{border-color:rgba(242,239,233,.24)}
input:focus,select:focus,textarea:focus{outline:none;border-color:var(--accent);box-shadow:0 0 0 3px var(--accent-soft)}
input[type="checkbox"],input[type="radio"]{width:15px;height:15px;accent-color:var(--accent);vertical-align:middle;margin-right:6px;cursor:pointer}
fieldset{border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-3) var(--s-4);margin:var(--s-3) 0;background:var(--well)}
legend{padding:0 6px;font-size:var(--t-xs);color:var(--fg-muted);font-weight:600}

.option-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(185px,1fr));gap:var(--s-2) var(--s-4);margin:var(--s-3) 0}
.option-grid label{margin:0;display:flex;align-items:center;gap:6px;color:var(--fg);white-space:nowrap}
.option-grid input[type="text"]{width:72px;margin-top:0;padding:6px 10px}
.action-row{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin:var(--s-3) 0}
.action-row.compact{margin:var(--s-2) 0}
.selection-toolbar{display:flex;align-items:center;justify-content:space-between;gap:var(--s-3);padding:8px 12px;border-radius:var(--r-sm);background:var(--well);border:1px solid var(--line);margin:var(--s-3) 0}
.selection-count{font-family:var(--font-mono);font-size:var(--t-xs);color:var(--accent);font-weight:600}
.pagination{display:flex;align-items:center;gap:var(--s-3);margin:var(--s-3) 0}
.pick-list,.file-picker{display:grid;gap:2px;max-height:22rem;overflow:auto;border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-2) var(--s-3);margin:var(--s-3) 0;background:var(--well)}
.pick-row{display:flex;align-items:center;gap:8px;font-size:var(--t-sm);padding:5px 4px;border-bottom:1px solid rgba(242,239,233,.04);color:var(--fg);contain:layout style}
.pick-row:last-child{border-bottom:0}

/* ---------- detail view & notes ---------- */
#detail,#note{background:var(--surface);border:1px solid var(--line);border-radius:var(--r-md);padding:var(--s-5);margin:var(--s-4) 0}
#detail h2{font-size:var(--t-xl);margin:var(--s-4) 0 var(--s-3)}
dl{display:grid;grid-template-columns:160px minmax(0,1fr);gap:10px var(--s-4);margin:var(--s-4) 0;padding:var(--s-4);border-radius:var(--r-md);background:var(--well);border:1px solid var(--line)}
dt{color:var(--fg-muted);font-size:var(--t-xs);font-weight:600}
dd{margin:0;color:var(--fg);font-size:var(--t-sm);word-break:break-word}
#detail-actions,#torrent-actions{display:flex;flex-wrap:wrap;gap:8px;margin:var(--s-4) 0}

/* ---------- responsive ---------- */
@media (max-width:960px){
  .app-bar-inner,main#main{padding-left:var(--s-4);padding-right:var(--s-4)}
  .ops-metrics{grid-template-columns:repeat(3,minmax(0,1fr))}
  .pipeline-track{grid-template-columns:repeat(4,minmax(0,1fr))}
}
@media (max-width:720px){
  .app-bar-inner{flex-direction:column;align-items:stretch;padding-top:8px;padding-bottom:6px;gap:6px}
  .view-head{flex-direction:column;align-items:flex-start;gap:var(--s-2)}
  .ops-main{flex-direction:column}
  .ops-metrics{grid-template-columns:repeat(2,minmax(0,1fr));margin:0 0 var(--s-4);padding:0}
  .ops-metrics>div{border-right:0;padding:10px 8px}
  .pipeline-track{grid-template-columns:repeat(2,minmax(0,1fr))}
  .cards{grid-template-columns:minmax(0,1fr)}
  dl{grid-template-columns:minmax(0,1fr);gap:4px}
  .selection-toolbar{flex-direction:column;align-items:flex-start}
  .review-summary{flex-direction:column;align-items:flex-start}
  #detail{padding:var(--s-4)}
}
@media (prefers-color-scheme:dark){
  :root{--bg:#111110;--surface:#181816;--fg:#f2efe9;--fg-muted:#98938a;--accent:#e2a857}
}
@media (prefers-reduced-motion:reduce){
  *,*::before,*::after{transition:none!important;animation:none!important}
}
`
