package app

const appJS = `(function () {
  var titles = {overview: "概览", acquire: "获取", tasks: "任务", queue: "任务", review: "任务", library: "曲库", settings: "设置", logs: "运行日志"};
  var subtitles = {overview: "流水线、曲库维护和需要你处理的事", acquire: "粘贴歌单链接，或输入曲名、专辑、歌手", tasks: "全部任务、筛选与批量操作", queue: "正在运行和等待执行的工作", review: "自动核对未收敛的项目", library: "维护计划、文件与整理工具", settings: "下载源、目录、网络、元数据与媒体服务器", logs: "任务、事件和运行记录"};
  var viewAliases = {search: "acquire", sites: "settings", queue: "tasks", review: "tasks", logs: "settings"};
  var siteTab = "qobuz";
  var libraryTab = "maintain";
  var settingsTab = "download";
  function subTabsBar(group, items, current) {
    return '<div class="sub-tabs" role="tablist" aria-label="子分组">' + items.map(function (item) {
      var activeTab = item.id === current;
      return '<button type="button" data-subtab="' + escapeText(group + ":" + item.id) + '" aria-pressed="' + (activeTab ? "true" : "false") + '">' + escapeText(item.label) + '</button>';
    }).join("") + '</div>';
  }
  var active = {preparing: true, identifying: true, snapshotting: true, metadata: true, searching: true, requesting: true, downloading: true, fallback: true, validating: true, publishing: true, notifying: true};
  var view = "overview";
  var jobs = [];
  var activeCount = 0, pipelinePaused = false, globalJobCounts = null, autoReviewStatus = null;
  var currentJob = null;
  var currentActionJobID = "";
  var currentActionStage = "";
  var currentReviewJobID = "";
  var siteRows = [];
  var downloadSettings = null;
  var outboundProxy = null;
  var cookieSettings = [];
  var aiSettings = null;
  var qbtSettings = null;
  var solverSettings = null;
  var solverRuntime = null;
  var neteaseStatus = null;
  var qobuzStatus = null;
  var appleMusicStatus = null;
  var lyricsSettings = null;
  var discogsSettings = null;
  var librarySettings = null;
  var libraryAutomation = null;
  var catalogAllowedBase = "";
  var migrationReport = null;
  var logEvents = [];
  var serverSettings = null;
  var playlistRows = [];
  var subscriptionRows = [];
  var streamingOrder = [];
  var libraryRows = [];
  var duplicateRows = [];
  var duplicateScanStatus = null;
  var twbLegacySuggestions = [];
  var lastTagWritebackChanges = [];
  var libraryFileOffset = 0;
  var libraryFileTotal = 0;
  var libraryPageFiles = [];
  var librarySelectAll = false;
  var selectedTracks = {};
  // The review view pages on the server: the last cursor is kept so more
  // pending jobs can be appended instead of replacing the list (P1-22).
  var jobsNext = "";
  var transcodeRows = [];
  var logRows = [];
  var selectedJobs = {};
  var loading = false;
  var lastLoadedAt = 0;
  var taskFilter = "active";
  var composerOpen = false;
  var status = document.getElementById("status");
  var list = document.getElementById("list");
  var note = document.getElementById("note");
  var detail = document.getElementById("detail");
  var heading = document.querySelector("h1");
  var subtitle = document.getElementById("view-subtitle");
  var viewLive = document.getElementById("view-live");
  var viewLiveLabel = document.getElementById("view-live-label");

  // One feedback channel for every action: kind ok/fail/review/info, and the
  // server's code when the server refused, instead of a generic failure.
  function setStatus(kind, text) {
    status.className = kind || "";
    status.textContent = text;
  }

  function retryAt(job) {
    if (!job) return 0;
    return Number(job.retry_after_ns || (job.root_status && job.root_status.retry_after_ns) || 0);
  }
  function retryPending(job) { return retryAt(job) > Date.now() * 1000000; }
  function retryLabel(value) {
    var when = new Date(Number(value) / 1000000);
    return isNaN(when.getTime()) ? "等待重试" : "等待至 " + when.toLocaleTimeString([], {hour:"2-digit", minute:"2-digit"});
  }
  function autoReviewLabel() {
    if (!autoReviewStatus) return "自动 AI 核对状态未知";
    if (!autoReviewStatus.enabled) return "自动 AI 核对已停止";
    if (autoReviewStatus.active) return "自动 AI 核对正在运行";
    if (autoReviewStatus.next_run_ns) return "自动 AI 核对等待下一轮";
    return "自动 AI 核对空闲";
  }
  function duplicateScanLabel() {
    var status = duplicateScanStatus || null;
    if (!status) return "重复扫描未开始";
    if (status.running) {
      if (status.total > 0) return "正在低频扫描重复项 " + (status.checked || 0) + "/" + status.total;
      return status.message || "正在读取本地索引";
    }
    if (status.cancelled) return (status.message || "扫描已停止；检查点已保留") + (status.warning ? " · " + status.warning : "");
    if (status.error) return "扫描失败：" + status.error + (status.warning ? " · " + status.warning : "");
    return "扫描完成 · " + (status.groups || 0) + " 组" + (status.warning ? " · " + status.warning : "");
  }
  function pill(job) {
    var progress = retryPending(job) ? retryLabel(retryAt(job)) : (job.progress || "未下载");
    var moving = retryPending(job) || progress.indexOf("处理中") >= 0 || progress.indexOf("正在") === 0 || progress === "检索中" || progress === "获取中" || progress === "识别中" || progress === "已排队流媒体" || progress === "正在入库";
    var kind = progress === "待核对" ? "review" : (progress === "未能继续" ? "fail" : (progress === "部分入库" ? "partial" : (moving ? "queue" : "")));
    return '<span class="pill ' + kind + '">' + escapeText(progress) + "</span>";
  }
  function escapeText(value) {
    return String(value == null ? "" : value).replace(/[&<>"']/g, function (ch) {
      return {"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[ch];
    });
  }
  function roots() { return jobs.filter(function (job) { return !job.parent_job_id; }); }
  function taskRepresentativeRank(job) {
    if (job.execution_state === "running") return 0;
    if (job.stage === "requesting" || job.stage === "downloading" || job.stage === "validating" || job.stage === "publishing" || job.stage === "notifying") return 1;
    if (job.stage === "fallback") return 2;
    if (active[job.stage] || job.execution_state === "queued") return 3;
    if (job.stage === "needs_review") return 4;
    if (job.stage === "failed" || job.execution_state === "failed") return 5;
    return 6;
  }
  function taskRows() {
    // The API can add live descendants beside the root page so an active album
    // is never hidden behind old history. Collapse every family here as well:
    // one stable root row, represented by its most actionable live task.
    var groups = {}, order = [];
    jobs.forEach(function (job) {
      var root = job.root_id || job.job_id;
      if (!root) return;
      if (!groups[root]) {
        groups[root] = [];
        order.push(root);
      }
      groups[root].push(job);
    });
    return order.map(function (root) {
      var group = groups[root];
      var rep = group[0];
      for (var i = 1; i < group.length; i++) {
        var candidate = group[i];
        var candidateRank = taskRepresentativeRank(candidate);
        var repRank = taskRepresentativeRank(rep);
        if (candidateRank < repRank ||
            candidateRank === repRank && Number(candidate.updated_ns || 0) > Number(rep.updated_ns || 0) ||
            candidateRank === repRank && Number(candidate.updated_ns || 0) === Number(rep.updated_ns || 0) && candidate.job_id === root) {
          rep = candidate;
        }
      }
      var row = Object.assign({}, rep);
      row.job_id = root;
      row.root_id = root;
      row.parent_job_id = "";
      return row;
    });
  }
  function stageLabel(stage) {
    var names = {preparing: "准备", identifying: "识别", snapshotting: "读取身份", metadata: "元数据", searching: "检索", requesting: "请求", downloading: "下载", fallback: "流媒体回退", validating: "校验", publishing: "入库", notifying: "通知音乐服务", needs_review: "待核对", skipped: "已结束", completed: "已完成", cancelled: "已取消", failed: "失败"};
    return names[stage] || stage || "";
  }
  function queueRows() { return jobs.filter(function (job) { return active[job.stage]; }); }
  function taskBucket(job) {
    if (!job) return "done";
    if (job.stage === "needs_review" || job.progress === "待核对") return "review";
    if (job.stage === "failed" || job.execution_state === "failed" || job.progress === "未能继续") return "failed";
    if (active[job.stage] || job.execution_state === "running" || job.execution_state === "queued" || retryPending(job)) return "active";
    return "done";
  }
  function taskCounts() {
    var running = 0, queued = 0, review = 0, failed = 0, finished = 0;
    roots().forEach(function (job) {
      var bucket = taskBucket(job);
      if (bucket === "active") {
        running++;
        if (job.execution_state !== "running") queued++;
      } else if (bucket === "review") review++;
      else if (bucket === "failed") failed++;
      else finished++;
    });
    return {total: roots().length, running: running - queued, executing: running - queued, queued: queued, review: review, failed: failed, finished: finished};
  }
  function activeTaskCount(counts) {
    return checkCount(counts, "running") + checkCount(counts, "queued");
  }
  function taskFilterRows(rows) {
    if (view !== "tasks" || taskFilter === "all") return rows;
    return rows.filter(function (job) { return taskBucket(job) === taskFilter; });
  }
  function displayNumber(value) { return Number(value || 0).toLocaleString("zh-CN"); }
  function updateLiveChrome() {
    var visible = view === "overview" || view === "tasks" || view === "queue" || view === "review";
    if (viewLive) viewLive.hidden = !visible;
    var counts = globalJobCounts || taskCounts();
    var queued = checkCount(counts, "queued");
    var liveTotal = activeCount + queued;
    var navBadge = document.getElementById("nav-tasks-badge");
    if (navBadge) {
      navBadge.hidden = liveTotal <= 0;
      navBadge.textContent = displayNumber(liveTotal);
    }
    if (!viewLive) return;
    var waiting = !pipelinePaused && activeCount === 0 && queued > 0;
    viewLive.className = "view-live" + (pipelinePaused ? " paused" : (activeCount > 0 ? " running" : (waiting ? " waiting" : " idle")));
    if (viewLiveLabel) {
      viewLiveLabel.textContent = pipelinePaused ? "后台已暂停" : (activeCount > 0 ? displayNumber(activeCount) + " 项运行中" : (waiting ? displayNumber(queued) + " 项等待重试" : "后台待命"));
    }
  }
  function pipelineStages() {
    var groups = [
      {label:"识别", stages:{preparing:true, identifying:true, snapshotting:true, metadata:true}},
      {label:"检索", stages:{searching:true}},
      {label:"回退", stages:{fallback:true}},
      {label:"请求", stages:{requesting:true}},
      {label:"下载", stages:{downloading:true}},
      {label:"校验", stages:{validating:true}},
      {label:"入库", stages:{publishing:true, notifying:true}}
    ];
    var seen = {}, counts = groups.map(function () { return 0; });
    taskRows().forEach(function (job) {
      var id = job.root_id || job.job_id;
      if (seen[id] || !active[job.stage]) return;
      seen[id] = true;
      for (var i = 0; i < groups.length; i++) {
        if (groups[i].stages[job.stage]) { counts[i]++; break; }
      }
    });
    return '<ol class="pipeline-track" aria-label="处理阶段">' + groups.map(function (group, index) {
      var current = counts[index] > 0 ? " is-active" : "";
      return '<li class="pipeline-stage' + current + '"><span class="pipeline-row"><span class="pipeline-index">' + String(index + 1).padStart(2, "0") + '</span><span class="pipeline-name">' + group.label + '</span><span class="pipeline-count">' + (counts[index] ? displayNumber(counts[index]) : "0") + '</span></span></li>';
    }).join("") + '</ol>';
  }
  function checkCount(counts, name) { return counts && counts[name] != null ? counts[name] : 0; }
  function taskSort(left, right) {
    var order = {active:0, review:1, failed:2, done:3};
    var leftOrder = order[taskBucket(left)];
    var rightOrder = order[taskBucket(right)];
    var byState = (leftOrder == null ? 3 : leftOrder) - (rightOrder == null ? 3 : rightOrder);
    if (byState) return byState;
    var running = (right.execution_state === "running" ? 1 : 0) - (left.execution_state === "running" ? 1 : 0);
    if (running) return running;
    return Number(right.updated_ns || 0) - Number(left.updated_ns || 0);
  }
  function visible() {
    var rows = [];
    if (view === "tasks") rows = taskRows();
    else if (view === "queue") rows = queueRows();
    else if (view === "review") rows = jobs.filter(function (job) { return job.stage === "needs_review"; });
    return rows.slice().sort(taskSort);
  }
  function setBusy(next) {
    loading = next;
    document.getElementById("main").setAttribute("aria-busy", next ? "true" : "false");
    var backBtn = document.getElementById("back");
    if (backBtn) backBtn.disabled = next;
  }
  async function fetchTimeout(url, opts, timeoutMs) {
    var ms = timeoutMs || 12000;
    var controller = typeof AbortController !== "undefined" ? new AbortController() : null;
    var timerId = controller ? setTimeout(function () { controller.abort(); }, ms) : 0;
    try {
      var merged = Object.assign({headers: {Accept: "application/json"}}, opts || {});
      if (controller) merged.signal = controller.signal;
      return await fetch(url, merged);
    } finally {
      if (timerId) clearTimeout(timerId);
    }
  }
  function executionLabel(state, paused, retryAfterNS) {
    if (paused) return "已暂停";
    if (Number(retryAfterNS || 0) > Date.now() * 1000000) return retryLabel(retryAfterNS);
    return ({queued:"排队中", running:"运行中", paused:"已暂停", failed:"已失败", cancelled:"已取消", blocked:"待核对", recovery_required:"已中断", completed:"已完成"})[state] || "";
  }
  function reviewJobIDs(job) {
    if (!job) return [];
    if (Array.isArray(job.review_job_ids) && job.review_job_ids.length) {
      return job.review_job_ids.filter(Boolean);
    }
    if (!job.ai_review_eligible) return [];
    return [(job.root_status && job.root_status.job_id) || job.job_id].filter(Boolean);
  }
  function actionJobIDs(job, action) {
    if (!job) return [];
    if (view === "review" && action === "retry") {
      var reviews = reviewJobIDs(job);
      if (reviews.length) return reviews;
    }
    return [(job.root_status && job.root_status.job_id) || job.job_id].filter(Boolean);
  }
  function operationsPanel(counts) {
    var running = displayNumber(activeCount);
    var queued = displayNumber(checkCount(counts, "queued"));
    var waiting = !pipelinePaused && activeCount === 0 && checkCount(counts, "queued") > 0;
    var stateClass = pipelinePaused ? "paused" : (activeCount > 0 ? "running" : (waiting ? "waiting" : "idle"));
    var stateTitle = pipelinePaused ? "后台执行已暂停" : (activeCount > 0 ? "流水线正在运行" : (waiting ? "后台正在等待重试" : "后台待命"));
    var stateCopy = pipelinePaused ? "未开始的任务会保留在队列中，继续后可接着处理。" : (activeCount > 0 ? "任务会依次经过识别、检索、回退、下载、校验和入库。" : (waiting ? queued + " 项正在冷却或等待空闲线程，到点后会自动继续。" : "导入歌单或启动整库维护后，这里会显示实时进度。"));
    return '<section class="ops-overview ' + stateClass + '" id="ops-overview" aria-label="运行总览">' +
      '<div class="ops-main"><div class="ops-state"><span class="live-dot" aria-hidden="true"></span><span>' + (pipelinePaused ? "已暂停" : (activeCount > 0 ? "运行中" : (waiting ? "等待中" : "待命"))) + '</span></div>' +
      '<div class="ops-copy"><h2 id="ops-live-title">' + stateTitle + '</h2><p id="ops-live-copy">' + stateCopy + '</p></div>' +
      '<div class="ops-actions"><button type="button" id="pipeline-pause"' + (pipelinePaused ? " disabled" : "") + '>暂停调度</button><button type="button" id="pipeline-resume" class="primary"' + (!pipelinePaused ? " disabled" : "") + '>继续调度</button></div></div>' +
      '<div class="ops-metrics">' +
      '<div><span class="metric-value" id="stat-active">' + running + '</span><span class="metric-label">正在执行</span></div>' +
      '<div><span class="metric-value" id="stat-queued">' + displayNumber(checkCount(counts, "queued")) + '</span><span class="metric-label">等待执行</span></div>' +
      '<div><span class="metric-value" id="stat-review">' + displayNumber(checkCount(counts, "review")) + '</span><span class="metric-label">待核对</span></div>' +
      '<div><span class="metric-value" id="stat-failed">' + displayNumber(checkCount(counts, "failed")) + '</span><span class="metric-label">需处理</span></div>' +
      '<div><span class="metric-value" id="stat-finished">' + displayNumber(checkCount(counts, "finished")) + '</span><span class="metric-label">已完成</span></div>' +
      '</div>' + pipelineStages() +
      '<p class="ops-foot" id="pipeline-status">调度' + (pipelinePaused ? "已暂停" : "已开启") + ' · ' + autoReviewLabel() + ' · <span id="loaded-at">' + loadedAtLabel() + '</span></p></section>';
  }
  function filterBar(counts, rows, shown) {
    var modes = [
      {id:"all", label:"全部", count:checkCount(counts, "total")},
      {id:"active", label:"执行中", count:activeTaskCount(counts)},
      {id:"review", label:"待核对", count:checkCount(counts, "review")},
      {id:"failed", label:"失败", count:checkCount(counts, "failed")},
      {id:"done", label:"已完成", count:checkCount(counts, "finished")}
    ];
    return '<div class="task-filter-bar"><div class="task-filters" role="group" aria-label="筛选任务">' + modes.map(function (mode) {
      var pressed = taskFilter === mode.id ? "true" : "false";
      return '<button type="button" data-task-filter="' + mode.id + '" aria-pressed="' + pressed + '">' + mode.label + '<span>' + displayNumber(mode.count) + '</span></button>';
    }).join("") + '</div><span class="loaded-count">显示 ' + displayNumber(shown.length) + ' · 已载入 ' + displayNumber(rows.length) + ' 条' + (jobsNext ? " · 可继续加载" : "") + '</span></div>';
  }
  function loadedAtLabel() {
    if (!lastLoadedAt) return "正在读取";
    var seconds = Math.max(0, Math.round((Date.now() - lastLoadedAt) / 1000));
    if (seconds < 8) return "刚刚更新";
    if (seconds < 60) return seconds + " 秒前更新";
    return Math.floor(seconds / 60) + " 分钟前更新";
  }
  function formatTaskTime(value) {
    var ns = Number(value || 0);
    if (!ns) return "";
    var date = new Date(ns / 1000000);
    if (isNaN(date.getTime())) return "";
    return date.toLocaleString([], {month:"2-digit", day:"2-digit", hour:"2-digit", minute:"2-digit"});
  }
  function emptyResults(rows) {
    var text = taskFilter === "all" ? "还没有任务。" : "当前筛选下没有任务。";
    return '<div class="empty-state"><h2>' + text + '</h2><p>' + (taskFilter === "all" ? "导入歌单后，任务会自动进入这条流水线。" : "切换到全部任务查看其他状态。") + '</p>' + (taskFilter === "all" ? "" : '<button type="button" data-task-filter="all">查看全部任务</button>') + '</div>';
  }
  function reviewSummary(counts) {
    var count = checkCount(counts, "review");
    return '<section class="review-summary"><div><span class="section-kicker">自动核对</span><h2>' + (count ? displayNumber(count) + ' 项等待判断' : '没有待核对任务') + '</h2><p>' + autoReviewLabel() + '。单项可在任务详情里处理；批量核对会逐项提交并显示最终去向。</p></div><button type="button" id="review-ai-all" class="primary"' + (count ? "" : " disabled") + '>AI 核对全部</button></section>';
  }
  function taskCard(job) {
    var checked = selectedJobs[job.job_id] ? " checked" : "";
    var bucket = taskBucket(job);
    var state = retryPending(job) ? "" : executionLabel(job.execution_state, job.paused, retryAt(job));
    var stage = stageLabel(job.stage);
    if (stage === job.progress) stage = "";
    var selectable = bucket !== "done";
    var control = selectable ? '<label class="task-select"><input type="checkbox" data-batch="' + escapeText(job.job_id) + '"' + checked + ' aria-label="选择 ' + escapeText(job.label || "任务") + '"><span aria-hidden="true"></span></label>' : '<span class="task-select placeholder" aria-hidden="true"></span>';
    return '<article class="task-item is-' + bucket + '">' + control +
      '<button type="button" class="card-link" data-job="' + escapeText(job.job_id) + '"><span class="task-main"><span class="task-top"><span class="task-title">' + escapeText(job.label || "未命名") + '</span><span class="task-status">' + pill(job) + (state && state !== job.progress ? '<span class="task-exec">' + escapeText(state) + '</span>' : '') + '</span></span>' +
      '<span class="task-summary">' + escapeText(job.headline || "等待下一步") + '</span><span class="task-foot"><span>' + escapeText(stage) + '</span><span>' + escapeText(formatTaskTime(job.updated_ns)) + '</span></span></span><span class="task-caret" aria-hidden="true">›</span></button></article>';
  }  async function reviewAllAI() {
    if (loading) return;
    setBusy(true);
    var ids = new Set(), skipOnlyIds = new Set(), checked = 0, submitted = 0, settled = 0, held = 0, failed = 0, already = 0, failures = {};
    try {
      var cursor = "";
      setStatus("info", "正在读取全部待核对任务");
      do {
        var response = await fetch("/v1/jobs?review=1&after=" + encodeURIComponent(cursor), {headers: {Accept: "application/json"}});
        if (!response.ok) throw new Error("读取待核对任务失败");
        var page = await response.json();
        (page.jobs || []).forEach(function(job) {
          var eligible = reviewJobIDs(job);
          if (eligible.length) {
            eligible.forEach(function(id) { ids.add(id); });
          } else {
            var pending = Array.isArray(job.needs_review_job_ids) ? job.needs_review_job_ids.filter(Boolean) : [];
            if (pending.length) {
              pending.forEach(function(id) { skipOnlyIds.add(id); });
            } else {
              var jid = job.job_id || "";
              if (jid) skipOnlyIds.add(jid);
            }
          }
        });
        cursor = page.next || "";
      } while (cursor);
      if (!ids.size && !skipOnlyIds.size) {
        await reloadThen("ok", "没有待核对任务。");
        return;
      }
      for (var sid of skipOnlyIds) {
        try {
          var sr = await fetch("/v1/jobs/" + encodeURIComponent(sid) + "/review", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({action:"skip"})});
          var sbody = await sr.json().catch(function() { return {}; });
          if (sr.ok && sbody && sbody.ok) {
            if (sbody.held || sbody.stage === "needs_review") held++;
            else if (sbody.stage === "skipped") settled++;
            else submitted++;
          } else {
            failed++;
            var sreason = (sbody && sbody.code) || ("HTTP " + sr.status);
            failures[sreason] = (failures[sreason] || 0) + 1;
          }
        } catch (e) {
          failed++;
          failures["NETWORK_ERROR"] = (failures["NETWORK_ERROR"] || 0) + 1;
        }
      }
      var index = 0;
      for (var id of ids) {
        index++;
        setStatus("info", "AI 核对中 " + index + " / " + ids.size);
        var aiResponse = await fetch("/v1/jobs/" + encodeURIComponent(id) + "/review", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({action:"ai"})});
        var result = await aiResponse.json();
        if (result.code === "AI_UNAVAILABLE") throw new Error(result.message || "AI 未启用");
        if (result.already_processed) { already++; continue; }
        if (!aiResponse.ok && result.code === "AI_NO_CONFIRMED_MATCH") {
          checked++;
          var skipResponse = await fetch("/v1/jobs/" + encodeURIComponent(id) + "/review", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({action:"skip"})});
          var skipResult = await skipResponse.json();
          if (skipResponse.ok && skipResult.ok) {
            if (skipResult.held || skipResult.stage === "needs_review") held++;
            else if (skipResult.stage === "skipped") settled++;
            else submitted++;
          } else {
            failed++;
            var skipReason = skipResult.code || ("HTTP " + skipResponse.status);
            failures[skipReason] = (failures[skipReason] || 0) + 1;
          }
          continue;
        }
        if (!aiResponse.ok || !result.ok) {
          failed++;
          var reason = result.code || ("HTTP " + aiResponse.status);
          failures[reason] = (failures[reason] || 0) + 1;
          continue;
        }
        checked++;
        if (result.held || result.stage === "needs_review") held++;
        else if (result.stage === "skipped") settled++;
        else submitted++;
      }
      var details = Object.keys(failures).map(function(code) { return code + " " + failures[code] + " 项"; }).join(" · ");
      await reloadThen(failed ? "review" : "ok", "核对完成：检查 " + checked + " 项，继续处理 " + submitted + " 项，自动结束 " + settled + " 项，等待状态对账 " + held + " 项，失败 " + failed + " 项，此前已处理 " + already + " 项。" + (details ? " " + details : ""));
    } catch(err) {
      setStatus("fail", err.message + "。已检查 " + checked + " 项，继续处理 " + submitted + " 项。");
    } finally { setBusy(false); }
  }
  var pendingConfirm = null;
  function askConfirm(message, onConfirm) {
    var bar = document.getElementById("confirm-bar");
    var text = document.getElementById("confirm-text");
    if (!bar || !text) { onConfirm(); return; }
    pendingConfirm = onConfirm;
    text.textContent = message;
    bar.hidden = false;
    var yes = document.getElementById("confirm-yes");
    if (yes) yes.focus();
  }
  function closeConfirm() {
    pendingConfirm = null;
    var bar = document.getElementById("confirm-bar");
    if (bar) bar.hidden = true;
  }
  function closeDrawer() {
    detail.hidden = true;
    var bd = document.getElementById("drawer-backdrop");
    if (bd) bd.hidden = true;
  }
  function renderOverview() {
    var counts = globalJobCounts || taskCounts();
    var reviewCount = checkCount(counts, "review");
    var failedCount = checkCount(counts, "failed");
    var autoRunning = !!(libraryAutomation && libraryAutomation.running);
    var autoReport = (libraryAutomation && libraryAutomation.report) || {};
    var autoSummary = libraryAutomation ? libraryAutomationSummary(autoReport, autoRunning) : "打开「曲库」可配置并启动全库刮削、音质升级、去重与补专。";
    var attentionClass = failedCount > 0 ? "alert" : (reviewCount > 0 ? "warn" : "");
    var attentionTitle = (failedCount || reviewCount)
      ? ("需要处理：" + (reviewCount ? displayNumber(reviewCount) + " 项待核对" : "") + (reviewCount && failedCount ? " · " : "") + (failedCount ? displayNumber(failedCount) + " 项失败" : ""))
      : "当前没有需要人工介入的异常";
    var attentionCopy = (failedCount || reviewCount)
      ? "待核对项可一键交给 AI 批量核验；失败项可在右侧详情抽屉查看诊断并重试。"
      : "歌单入库与曲库养护均按既定规则自动收敛。";
    var recentRows = taskRows().slice().sort(taskSort).slice(0, 6);
    setStatus("", "");
    var html = operationsPanel(counts) +
      '<div class="overview-grid">' +
      '<section class="overview-card"><div><div class="section-heading"><h2>曲库自动养护</h2><span class="run-state ' + (autoRunning ? "running" : "") + '">' + (autoRunning ? "运行中" : "待命") + '</span></div>' +
      '<p class="meta">' + escapeText(autoSummary) + '</p></div>' +
      '<div class="action-row compact"><button type="button" data-go-view="library" class="primary">管理维护计划</button></div></section>' +
      '<section class="overview-card ' + attentionClass + '"><div><h2>' + attentionTitle + '</h2><p class="meta">' + attentionCopy + '</p></div>' +
      '<div class="action-row compact">' +
      (reviewCount ? '<button type="button" id="review-ai-all" class="primary">AI 核对全部 (' + displayNumber(reviewCount) + ')</button>' : '') +
      '<button type="button" data-go-tasks="' + (failedCount ? "failed" : (reviewCount ? "review" : "all")) + '">查看任务队列</button></div></section>' +
      '</div>' +
      '<div class="overview-shortcuts">' +
      '<button type="button" class="primary" data-go-view="acquire">获取新音乐（歌单 / 搜索）</button>' +
      '<button type="button" data-go-view="tasks">全部任务 (' + displayNumber(checkCount(counts, "total")) + ')</button>' +
      '<button type="button" data-go-view="settings">下载源与系统设置</button>' +
      '</div>';
    if (recentRows.length) {
      html += '<div class="task-filter-bar"><h2>最近动态</h2><span class="loaded-count">点击任一任务在右侧抽屉查看详情</span></div>' +
        '<section class="task-list" aria-label="最近任务">' + recentRows.map(taskCard).join("") + '</section>';
    }
    list.innerHTML = html;
    bindPipeline();
    var aiAll = document.getElementById("review-ai-all");
    if (aiAll) aiAll.addEventListener("click", reviewAllAI);
    scheduleQueueRefresh();
  }
  function render() {
    if (viewAliases[view]) view = viewAliases[view];
    heading.textContent = titles[view] || "概览";
    if (subtitle) subtitle.textContent = subtitles[view] || "";
    updateLiveChrome();
    document.querySelectorAll("#nav button[data-view]").forEach(function (button) {
      button.setAttribute("aria-current", button.getAttribute("data-view") === view ? "page" : "false");
    });
    note.hidden = true;
    list.hidden = false;
    if (view === "overview") { renderOverview(); return; }
    if (view === "acquire") { renderAcquire(); return; }
    if (view === "settings") { renderSettings(); return; }
    if (view === "library") { renderLibrary(); return; }
    var rows = visible();
    var counts = globalJobCounts || taskCounts();
    var shown = taskFilterRows(rows);
    setStatus("", "");
    var html = filterBar(counts, rows, shown);
    if (taskFilter === "review") html += reviewSummary(counts);
    html += batchBar();
    if (shown.length) {
      html += '<section class="task-list" aria-label="任务列表">' + shown.map(taskCard).join("") + '</section>';
    } else {
      html += emptyResults(rows);
    }
    if (jobsNext) html += '<div class="pagination"><button type="button" id="review-more">加载更多任务</button><span>当前已载入 ' + displayNumber(rows.length) + ' 条</span></div>';
    list.innerHTML = html;
    var aiAll = document.getElementById("review-ai-all");
    if (aiAll) aiAll.addEventListener("click", reviewAllAI);
    scheduleQueueRefresh();
  }
  function updateOpsState(body) {
    var counts = body && body.counts ? body.counts : {};
    globalJobCounts = counts;
    activeCount = Number(body && body.active_count || 0);
    pipelinePaused = !!(body && body.pipeline_paused);
    autoReviewStatus = (body && body.auto_review) || autoReviewStatus;
    var values = {active:activeCount, queued:checkCount(counts, "queued"), review:checkCount(counts, "review"), failed:checkCount(counts, "failed"), finished:checkCount(counts, "finished")};
    Object.keys(values).forEach(function (name) {
      var node = document.getElementById("stat-" + name);
      if (node) node.textContent = displayNumber(values[name]);
    });
    var filterCounts = {all:checkCount(counts, "total"), active:activeTaskCount(counts), review:checkCount(counts, "review"), failed:checkCount(counts, "failed"), done:checkCount(counts, "finished")};
    document.querySelectorAll("button[data-task-filter]").forEach(function (button) {
      var badge = button.querySelector("span");
      var value = filterCounts[button.getAttribute("data-task-filter")];
      if (badge && value != null) badge.textContent = displayNumber(value);
    });
    var statusLine = document.getElementById("pipeline-status");
    if (statusLine) statusLine.innerHTML = "调度" + (pipelinePaused ? "已暂停" : "已开启") + " · " + autoReviewLabel() + " · <span id=\"loaded-at\">" + loadedAtLabel() + "</span>";
    var pause = document.getElementById("pipeline-pause");
    if (pause) pause.disabled = pipelinePaused;
    var resume = document.getElementById("pipeline-resume");
    if (resume) resume.disabled = !pipelinePaused;
    var queued = checkCount(counts, "queued");
    var waiting = !pipelinePaused && activeCount === 0 && queued > 0;
    var title = document.getElementById("ops-live-title");
    if (title) title.textContent = pipelinePaused ? "后台执行已暂停" : (activeCount > 0 ? "流水线正在运行" : (waiting ? "后台正在等待重试" : "后台待命"));
    var copy = document.getElementById("ops-live-copy");
    if (copy) copy.textContent = pipelinePaused ? "未开始的任务会保留在队列中，继续后可接着处理。" : (activeCount > 0 ? "任务会依次经过识别、检索、回退、下载、校验和入库。" : (waiting ? displayNumber(queued) + " 项正在冷却或等待空闲线程，到点后会自动继续。" : "导入歌单或启动整库维护后，这里会显示实时进度。"));
    updateLiveChrome();
  }
  // The queue is a live view: counts refresh without disturbing a collapsed
  // composer, while the full queue refreshes on the same cadence.
  var queueTimer = null;
  function scheduleQueueRefresh() {
    if (queueTimer) { clearTimeout(queueTimer); queueTimer = null; }
    if (document.hidden || (view !== "overview" && view !== "queue" && view !== "tasks")) return;
    queueTimer = setTimeout(async function () {
      if (document.hidden) return;
      if (view === "queue") {
        await load(true);
      } else if ((view === "overview" || view === "tasks") && !loading && detail.hidden) {
        try {
          var response = await fetchTimeout("/v1/jobs?counts=only", {}, 8000);
          if (response.ok && (view === "overview" || view === "tasks")) {
            updateOpsState(await response.json());
            if ((activeCount > 0 || checkCount(globalJobCounts || {}, "queued") > 0) && Date.now() - lastLoadedAt > 4000) await load(true);
          }
        } catch (err) { /* The next refresh retries a transient connection failure. */ }
      }
      scheduleQueueRefresh();
    }, (pipelinePaused || (activeCount === 0 && checkCount(globalJobCounts || {}, "queued") === 0)) ? 10000 : 3000);
  }
  // The composer stays out of the way until someone needs to import a list.
  function newTaskCard() {
    return '<details class="task-composer" id="task-composer"' + (composerOpen ? ' open' : '') + '><summary><span class="composer-mark" aria-hidden="true"></span><span class="composer-copy"><strong>导入歌单</strong><small>粘贴平台链接、M3U 或表格；可同时创建整专补全任务</small></span><span class="composer-toggle" id="composer-toggle-label">' + (composerOpen ? "收起" : "展开") + '</span></summary><div class="composer-body">' + playlistsCard() + '</div></details>';
  }
  function bindPipeline() {
    var pause = document.getElementById("pipeline-pause");
    var resume = document.getElementById("pipeline-resume");
    if (pause) pause.addEventListener("click", function () { postSetting("/v1/control", {action: "pause"}).then(function () { return reloadThen("ok", "后台已暂停。未开始的任务保持排队，不会新扣令牌。"); }).catch(function () { setStatus("fail", "暂停失败。"); }); });
    if (resume) resume.addEventListener("click", function () { postSetting("/v1/control", {action: "resume"}).then(function () { return reloadThen("ok", "后台已继续。"); }).catch(function () { setStatus("fail", "继续失败。"); }); });
  }
  function selectedCount() {
    var count = 0;
    Object.keys(selectedJobs).forEach(function (id) { if (selectedJobs[id]) count++; });
    return count;
  }
  function updateBatchCount() {
    var count = selectedCount();
    var bar = document.querySelector(".batch-count");
    if (bar) bar.textContent = "已选 " + count + " 个";
    var wrap = document.querySelector(".batch");
    if (wrap) wrap.hidden = count === 0;
  }
  function setBatchSelection(mode) {
    var byID = {};
    jobs.forEach(function (job) { byID[job.job_id] = job; });
    Object.keys(selectedJobs).forEach(function (id) { selectedJobs[id] = false; });
    document.querySelectorAll("input[data-batch]").forEach(function (box) {
      var id = box.getAttribute("data-batch");
      var job = byID[id] || {};
      var retryable = job.stage === "needs_review" || job.stage === "failed";
      var selected = mode === "all" || (mode === "retryable" && retryable);
      selectedJobs[id] = selected;
      box.checked = selected;
    });
    updateBatchCount();
  }
  function batchBar() {
    var count = selectedCount();
    return '<div class="batch" aria-label="批量操作"' + (count ? "" : " hidden") + '><span class="batch-count">已选 ' + count + ' 个</span>' +
      '<div class="batch-selection"><button type="button" data-batch-select="all">全选已显示</button>' +
      '<button type="button" data-batch-select="retryable">选择可处理项</button>' +
      '<button type="button" data-batch-select="none" class="quiet">清空</button></div>' +
      '<div class="batch-actions"><button type="button" data-batch-action="resume">批量继续</button>' +
      '<button type="button" data-batch-action="pause">批量暂停</button>' +
      '<button type="button" data-batch-action="retry">批量重试</button>' +
      '<button type="button" data-batch-action="cancel" class="danger">批量取消</button></div></div>';
  }
  async function batchAction(action) {
    var selectedRoots = Object.keys(selectedJobs).filter(function (id) { return selectedJobs[id]; });
    var byID = {};
    jobs.forEach(function (job) { byID[job.job_id] = job; });
    var ids = [];
    var seen = {};
    selectedRoots.forEach(function (rootID) {
      actionJobIDs(byID[rootID] || {job_id: rootID}, action).forEach(function (id) {
        if (!seen[id]) { seen[id] = true; ids.push(id); }
      });
    });
    if (!ids.length) { setStatus("fail", "先勾选要批量操作的任务。"); return; }
    if (loading) return;
    if (action === "cancel" || action === "retry") {
      askConfirm(action === "cancel" ? "取消选中的 " + ids.length + " 个任务？未开始的阶段不会继续。" : "重新执行选中的 " + ids.length + " 个任务？", function () { runBatchActionConfirmed(action, ids); });
      return;
    }
    await runBatchActionConfirmed(action, ids);
  }
  async function runBatchActionConfirmed(action, ids) {
    setBusy(true);
    setStatus("info", "正在批量处理");
    try {
      var succeeded = 0, failedCount = 0, failed = [];
      for (var start = 0; start < ids.length; start += 50) {
        var chunk = ids.slice(start, start + 50);
        setStatus("info", "正在批量处理 " + Math.min(start + chunk.length, ids.length) + " / " + ids.length);
        var response = await fetch("/v1/jobs/batch", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({job_ids: chunk, action: action})});
        var body = await response.json();
        if (!response.ok || !body || !body.ok) {
          var codeText = body && body.code ? "（" + body.code + "）" : "";
          if (succeeded > 0 || failedCount > 0) {
            await reloadThen("review", "批量操作中途失败" + codeText + "：已成功 " + succeeded + " 个，失败 " + failedCount + " 个，剩余未提交。");
          } else {
            setStatus("fail", "批量操作失败。" + codeText);
          }
          return;
        }
        succeeded += Number(body.succeeded || 0);
        failedCount += Number(body.failed || 0);
        (body.results || []).forEach(function (item) { if (!item.ok) failed.push(item.job_id + "：" + (item.code || "失败")); });
      }
      Object.keys(selectedJobs).forEach(function (id) { selectedJobs[id] = false; });
      if (failedCount) await reloadThen("review", "批量完成：成功 " + succeeded + " 个，失败 " + failedCount + " 个。" + failed.slice(0, 8).join("；") + (failed.length > 8 ? "；另有 " + (failed.length - 8) + " 项" : ""));
      else await reloadThen("ok", "批量完成：成功 " + succeeded + " 个。");
    } catch (err) {
      if (succeeded > 0 || failedCount > 0) {
        await reloadThen("review", "批量操作中途中断：已成功 " + succeeded + " 个，失败 " + failedCount + " 个，剩余未提交。");
      } else {
        setStatus("fail", "批量操作中断。");
      }
    } finally {
      setBusy(false);
    }
  }
  function renderSites() {
    setStatus("", "");
    var tabs = subTabsBar("sites", [
      {id: "qobuz", label: "① Qobuz 优先"},
      {id: "pt", label: "② 四站 PT"},
      {id: "streaming", label: "③ 流媒体回退"}
    ], siteTab);
    var bodyHtml = "";
    if (siteTab === "qobuz") {
      bodyHtml = qobuzCard();
    } else if (siteTab === "pt") {
      var allowCard = '<article><h2>全局允许站点</h2><p class="meta">控制允许访问的 PT 站点；全部取消后将跳过四站检索与种子下载，仅走 Qobuz 与流媒体回退。</p>';
      if (!siteRows.length) {
        allowCard += '<p class="meta">还没有站点设置。</p>';
      } else {
        siteRows.forEach(function (site) {
          allowCard += '<label><input type="checkbox" data-site="' + escapeText(site.name) + '"' + (site.enabled ? " checked" : "") + "> " + escapeText(site.name) + "（" + escapeText(site.host || "") + "）</label><br>";
        });
        allowCard += '<p><button type="button" id="save-sites" class="primary">保存</button></p>';
      }
      allowCard += '</article>';
      var preflightCard = '<article><h2>站点登录检查</h2><p class="meta">只读检查登录与令牌余额，不下载、不消耗令牌。</p>' +
        '<label>站点<select id="preflight-site">' + siteRows.map(function (site) { return '<option value="' + escapeText(site.name) + '">' + escapeText(site.name) + "</option>"; }).join("") + '</select></label>' +
        '<label>临时 Cookie（留空则用已保存的）<input type="password" id="preflight-cookie" autocomplete="off"></label>' +
        '<p><button type="button" id="run-preflight" class="primary">检查登录</button></p><p id="preflight-result" class="meta"></p></article>';
      bodyHtml = allowCard + cookieCard() + preflightCard;
    } else {
      bodyHtml = neteaseCard() + appleMusicCard() + downloadCard();
    }
    var qOn = !!(qobuzStatus && qobuzStatus.enabled && qobuzStatus.saved);
    var ptCount = siteRows.filter(function (s) { return s.enabled; }).length;
    var stOn = !!(downloadSettings && downloadSettings.streaming_enabled);
    var ribbon = '<div class="priority-ribbon" aria-label="下载优先级链路">' +
      '<span class="priority-node' + (qOn ? ' on' : '') + '">① Qobuz 无损优先' + (qOn ? ' · 已启用' : ' · 未启用') + '</span>' +
      '<span class="priority-arrow">→</span>' +
      '<span class="priority-node' + (ptCount > 0 ? ' on' : '') + '">② 四站 PT · ' + (ptCount > 0 ? ('已启 ' + ptCount + ' 站') : '全部禁用') + '</span>' +
      '<span class="priority-arrow">→</span>' +
      '<span class="priority-node' + (stOn ? ' on' : '') + '">③ 流媒体回退' + (stOn ? ' · 已启用' : ' · 已关闭') + '</span></div>';
    list.innerHTML = ribbon + tabs + '<div class="cards">' + bodyHtml + '</div>';
    var save = document.getElementById("save-sites");
    if (save) save.addEventListener("click", saveSites);
    var saveQobuzButton = document.getElementById("save-qobuz");
    if (saveQobuzButton) saveQobuzButton.addEventListener("click", saveQobuz);
    var testQobuzButton = document.getElementById("test-qobuz");
    if (testQobuzButton) testQobuzButton.addEventListener("click", testQobuz);
    var clearQobuzButton = document.getElementById("clear-qobuz");
    if (clearQobuzButton) clearQobuzButton.addEventListener("click", async function () {
      if (!window.confirm("确定清除已保存的 Qobuz 凭据并停用 Qobuz 最高优先级下载吗？")) return;
      var result = document.getElementById("qobuz-result");
      try {
        var resp = await fetch("/v1/settings/streaming/qobuz", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({clear: true})});
        var body = await resp.json();
        if (result) result.textContent = (resp.ok && body && body.ok) ? "已清除 Qobuz 凭据。" : "清除失败。";
        load(true);
      } catch (err) {
        if (result) result.textContent = "清除中断：" + err.message;
      }
    });
    var saveNeteaseButton = document.getElementById("save-netease");
    if (saveNeteaseButton) saveNeteaseButton.addEventListener("click", saveNetease);
    var saveAppleMusicButton = document.getElementById("save-applemusic");
    if (saveAppleMusicButton) saveAppleMusicButton.addEventListener("click", saveAppleMusic);
    var testAppleMusicButton = document.getElementById("test-applemusic");
    if (testAppleMusicButton) testAppleMusicButton.addEventListener("click", testAppleMusic);
    var clearAppleMusicButton = document.getElementById("clear-applemusic");
    if (clearAppleMusicButton) clearAppleMusicButton.addEventListener("click", async function () {
      if (!window.confirm("确定清除已保存的 Apple Music Cookie 并停用 gamdl 下载吗？")) return;
      var result = document.getElementById("applemusic-result");
      try {
        var resp = await fetch("/v1/settings/streaming/applemusic", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({clear: true})});
        var body = await resp.json();
        if (result) result.textContent = (resp.ok && body && body.ok) ? "已清除 Apple Music Cookie。" : "清除失败。";
        load(true);
      } catch (err) {
        if (result) result.textContent = "清除中断：" + err.message;
      }
    });
    var saveDownloadButton = document.getElementById("save-download");
    if (saveDownloadButton) saveDownloadButton.addEventListener("click", saveDownload);
    document.querySelectorAll("[data-order-move]").forEach(function (button) {
      button.addEventListener("click", function () {
        var parts = button.getAttribute("data-order-move").split(":");
        moveOrder(parseInt(parts[0], 10), parseInt(parts[1], 10));
      });
    });
    var checkCookies = document.getElementById("check-cookies");
    if (checkCookies) checkCookies.addEventListener("click", checkCookieLogins);
    document.querySelectorAll("[data-cookie-site]").forEach(function (button) {
      button.addEventListener("click", function () { saveCookie(button.getAttribute("data-cookie-site")); });
    });
    var run = document.getElementById("run-preflight");
    if (run) run.addEventListener("click", preflight);
  }
  async function saveSites() {
    if (loading) return;
    var enabled = [];
    document.querySelectorAll("input[data-site]:checked").forEach(function (box) { enabled.push(box.getAttribute("data-site")); });
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var response = await fetch("/v1/sites", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({enabled_sites: enabled})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", "保存失败。" + (body && body.code ? "（" + body.code + "）" : ""));
        return;
      }
      siteRows = Array.isArray(body.sites) ? body.sites : [];
      render();
      setStatus("ok", "已保存。");
    } catch (err) {
      setStatus("fail", "保存失败。");
    } finally {
      setBusy(false);
    }
  }
  function detectPlaylistPlatform(text) {
    var v = String(text || "").trim().toLowerCase();
    if (!v) return "";
    if (v.indexOf("music.163.com") >= 0 || v.indexOf("163cn.tv") >= 0 || /^netease[-:]/.test(v)) return "netease";
    if (v.indexOf("y.qq.com") >= 0 || v.indexOf("qq.com") >= 0) return "qqmusic";
    if (v.indexOf("spotify.com") >= 0) return "spotify";
    if (v.indexOf("music.apple.com") >= 0) return "applemusic";
    if (v.indexOf("youtube.com") >= 0 || v.indexOf("youtu.be") >= 0) return "youtube";
    if (v.indexOf("kugou.com") >= 0) return "kugou";
    if (v.indexOf("kuwo.cn") >= 0) return "kuwo";
    if (v.indexOf("qishui") >= 0 || v.indexOf("douyin") >= 0) return "qishui";
    if (v.indexOf("migu.cn") >= 0) return "migu";
    return "";
  }
  function renderAcquire() {
    setStatus("", "");
    var savedHtml = playlistRows.map(function (row) {
      return '<div class="saved-playlist"><div><strong>' + escapeText(row.name || row.id) + '</strong><span>' + displayNumber(row.track_count) + ' 首' + (row.error ? ' · ' + escapeText(row.error) : '') + '</span></div><span class="saved-playlist-id">' + escapeText(row.id) + '</span></div>';
    }).join("") || '<div class="inline-empty">保存或导入歌单后会显示在这里。</div>';
    var subsHtml = subscriptionRows.map(function (row) {
      return '<div class="saved-playlist"><div><strong>' + escapeText(row.name || row.playlist_id) + '</strong><span>每 ' + escapeText(row.interval_hours) + ' 小时 · ' + (row.paused ? '已暂停' : row.next_check ? '下次 ' + escapeText(new Date(row.next_check).toLocaleString()) : '等待检查') + (row.last_result ? ' · ' + escapeText(row.last_result) : '') + '</span></div><div class="inline-actions"><button type="button" data-sub-check="' + escapeText(row.playlist_id) + '">立即检查</button><button type="button" data-sub-pause="' + escapeText(row.playlist_id) + '" data-paused="' + (row.paused ? "1" : "0") + '">' + (row.paused ? "恢复" : "暂停") + '</button><button type="button" data-sub-delete="' + escapeText(row.playlist_id) + '" class="quiet">删除</button></div></div>';
    }).join("") || '<div class="inline-empty">还没有自动订阅。</div>';

    var html = '<div class="acquire-stage">' +
      '<article class="overview-card" style="margin-bottom:16px"><div class="section-heading"><div><h2>快速入库与周期订阅</h2><p class="section-copy">按歌手名搜索订阅全部正规专辑/EP（MusicBrainz），或直接粘贴全平台歌单 / 专辑 / 单曲链接。</p></div><span class="section-badge">全平台</span></div>' +
      '<div class="field-grid"><label>歌手名（搜歌手订阅全部正规专辑 / EP）<input type="text" id="intake-artist-q" placeholder="如 The Weeknd / Avicii / 周杰伦"></label><div class="action-row" style="align-items:flex-end"><button type="button" id="intake-artist-search" class="primary">搜索歌手</button></div></div><div id="intake-artist-results" class="saved-list"></div>' +
      '<div class="field-grid" style="margin-top:10px"><label>全平台链接（歌单 / 专辑 / 单曲）<input type="text" id="intake-url" placeholder="Qobuz / Deezer / Apple / Spotify / 网易云 / QQ / 汽水 / 酷我 / 酷狗 / YouTube"></label><label>歌单下载范围<select id="intake-scope"><option value="single" selected>仅下载歌单里的单曲</option><option value="album">下载每首歌所属的整张专辑</option></select></label><label>订阅间隔（小时）<input type="number" id="intake-hours" min="1" max="168" value="6"></label></div>' +
      '<div class="action-row"><button type="button" id="intake-url-once">链接单次入库</button><button type="button" id="intake-url-sub">链接周期订阅</button></div><p id="intake-url-result" class="meta" aria-live="polite"></p>' +
      '<details class="advanced-fold" style="margin-top:8px"><summary>按歌手 + 专辑名 + 年份直接入库整张专辑</summary><div class="advanced-fold-body"><div class="field-grid"><label>歌手名<input type="text" id="intake-album-artist" placeholder="歌手名"></label><label>专辑名<input type="text" id="intake-album-name" placeholder="专辑名"></label><label>年份（可选）<input type="text" id="intake-album-year" placeholder="如 2020"></label></div><div class="action-row"><button type="button" id="intake-album-submit">单次入库整张专辑</button></div><p id="intake-album-result" class="meta" aria-live="polite"></p></div></details></article>' +
      '<form id="search-form">' +
      '<div class="cmd-bar">' +
      '<span class="cmd-icon" aria-hidden="true"><svg width="18" height="18" viewBox="0 0 24 24" fill="none"><circle cx="11" cy="11" r="7" stroke="currentColor" stroke-width="2"/><path d="M20 20l-3.5-3.5" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg></span>' +
      '<input type="text" id="search-query" class="cmd-input" placeholder="粘贴歌单链接自动导入，或输入曲名 / 专辑 / 歌手直接检索入库…" autocomplete="off" required>' +
      '<button type="submit" id="acquire-submit" class="primary cmd-submit">搜索并入库</button>' +
      '</div>' +
      '<div class="acquire-hint-bar">' +
      '<div class="cmd-modes" id="acquire-kind-switch" role="group" aria-label="获取方式">' +
      '<button type="button" class="cmd-mode" data-acquire-kind="search" aria-pressed="true">关键词检索</button>' +
      '<button type="button" class="cmd-mode" data-acquire-kind="playlist" aria-pressed="false">平台歌单链接 / ID</button>' +
      '</div>' +
      '<small id="acquire-detect-hint">输入链接会自动切到歌单导入</small>' +
      '</div>' +
      '<div id="acquire-search-panel">' +
      '<div class="cmd-modes" role="group" aria-label="入库类型">' +
      '<button type="button" class="cmd-mode" data-search-mode="upgrade" aria-pressed="true">单曲 / 专辑无损</button>' +
      '<button type="button" class="cmd-mode" data-search-mode="expand" aria-pressed="false">整专扩展</button>' +
      '<button type="button" class="cmd-mode" data-search-mode="fill" aria-pressed="false">专辑补缺</button>' +
      '<button type="button" class="cmd-mode" data-search-mode="playlist" aria-pressed="false">指定曲目 ID</button>' +
      '</div>' +
      '<select id="search-scene" hidden><option value="upgrade" selected>单曲 / 专辑无损入库</option><option value="expand">整专扩展</option><option value="fill">专辑补缺</option><option value="playlist">歌单指定曲目 ID</option></select>' +
      '<div class="cmd-meta-row">' +
      '<label>期望艺人（可选）<input type="text" id="search-artist" placeholder="如：周杰伦 / Pink Floyd"></label>' +
      '<label>期望标题（可选，留空同关键词）<input type="text" id="search-title" placeholder="精确指定曲名或专辑名"></label>' +
      '</div>' +
      '<details class="advanced-fold"><summary>检索高级项（曲目 ID / 已存歌单 / 站点范围 / 身份证据 / 临时 Cookie）</summary><div class="advanced-fold-body">' +
      '<label>来源曲目 ID（逗号分隔）<input type="text" id="search-tracks" placeholder="例如 186016"></label>' +
      '<label>已存歌单（回退时读取）<select id="search-playlist"><option value="">不使用已存歌单</option>' + playlistRows.map(function (row) { return '<option value="' + escapeText(row.id) + '">' + escapeText((row.name || row.id) + "（" + row.track_count + " 首）") + "</option>"; }).join("") + '</select></label>' +
      '<label>流媒体回退<select id="search-streaming"><option value="">跟随下载源设置</option><option value="true">开</option><option value="false">关</option></select></label>' +
      '<fieldset><legend>检索站点</legend><span id="search-sites"></span></fieldset>' +
      '<fieldset><legend>身份证据（目录来源才算确认）</legend>' +
      '<label>证据来源<select id="search-identity-kind"><option value="catalog">目录</option><option value="api">接口</option><option value="website">网站</option></select></label>' +
      '<label>来源名称<input type="text" id="search-identity-source" value="musicbrainz"></label>' +
      '<label>来源条目 ID<input type="text" id="search-identity-subject" placeholder="如 MusicBrainz Release ID"></label>' +
      '<label>备注<input type="text" id="search-identity-payload" placeholder="可选"></label>' +
      '<label><input type="checkbox" id="search-identity-tracklist"> 已核对曲目清单</label>' +
      '<label><input type="checkbox" id="search-identity-confirmed"> 确认这是同一发行（须先核对曲目清单）</label></fieldset>' +
      '<label>本次临时 Cookie（不保存）<input type="password" id="search-cookie" autocomplete="off"></label>' +
      '</div></details>' +
      '</div>' +
      '<div id="acquire-playlist-panel" hidden>' +
      '<div class="field-grid">' +
      '<label>平台<select id="remote-platform"><option value="netease">网易云音乐</option><option value="qqmusic">QQ 音乐</option><option value="spotify">Spotify</option><option value="applemusic">Apple Music</option><option value="youtube">YouTube</option><option value="kugou">酷狗</option><option value="kuwo">酷我</option><option value="qishui">汽水</option><option value="migu">咪咕</option></select></label>' +
      '<label>入库范围<select id="playlist-mode"><option value="all">全部曲目直接入库</option><option value="pick">先预览并勾选曲目</option></select></label>' +
      '</div>' +
      '<input type="hidden" id="remote-playlist-id">' +
      '<div class="option-grid">' +
      '<label><input type="checkbox" id="playlist-enqueue" checked> 立即创建入库任务</label>' +
      '<label><input type="checkbox" id="playlist-auto-subscribe" checked> 开启周期自动订阅</label>' +
      '<label><input type="checkbox" id="playlist-album" checked> 补全缺失的整张专辑</label>' +
      '</div>' +
      '<details class="advanced-fold"><summary>歌单调试与链接识别</summary><div class="advanced-fold-body">' +
      '<label>本机测试地址（留空访问公开接口）<input type="text" id="remote-base" placeholder="留空访问平台公开接口"></label>' +
      '<label>仅本地解析分享链接<input type="text" id="playlist-link" placeholder="粘贴分享文案解析平台与 ID"></label>' +
      '<div class="action-row compact"><button type="button" id="locate-playlist">识别链接</button></div><p id="playlist-locate-result" class="meta"></p>' +
      '</div></details>' +
      '<p id="playlist-fetch-result" class="meta" aria-live="polite"></p><div id="playlist-pick"></div>' +
      '</div>' +
      '</form>' +
      '<div class="acquire-lists">' +
      '<article><div class="section-heading"><h2>已存歌单</h2><span class="section-count">' + displayNumber(playlistRows.length) + '</span></div>' +
      '<div class="saved-list">' + savedHtml + '</div>' +
      '<details class="composer-group"><summary><span><strong>导入本地文件或文本</strong><small>支持 M3U / CSV / JSON / TXT / XLSX</small></span></summary><div class="composer-group-body">' +
      '<div class="field-grid"><label>歌单名称<input type="text" id="playlist-name" placeholder="留空使用原文件名"></label><label>文本顺序<select id="playlist-order"><option value="artist-title">歌手 - 歌名</option><option value="title-artist">歌名 - 歌手</option></select></label></div>' +
      '<label>上传文件<input type="file" id="playlist-file" accept=".m3u,.m3u8,.json,.csv,.tsv,.txt,.xlsx"></label>' +
      '<label>或粘贴文本<textarea id="playlist-content" rows="3" placeholder="歌手 - 歌名，一行一首"></textarea></label>' +
      '<div class="action-row compact"><button type="button" id="save-playlist" class="primary">保存歌单</button></div>' +
      '</div></details></article>' +
      '<article><div class="section-heading"><h2>自动订阅</h2><span class="section-count">' + displayNumber(subscriptionRows.length) + '</span></div>' +
      '<div class="saved-list">' + subsHtml + '</div>' +
      '<details class="composer-group"><summary><span><strong>新增歌单或网易云歌手订阅</strong><small>按周期自动检查新歌入库</small></span></summary><div class="composer-group-body">' +
      '<div class="field-grid"><label>已存歌单<select id="subscription-playlist"><option value="">选择歌单</option>' + playlistRows.map(function (row) { return '<option value="' + escapeText(row.id) + '">' + escapeText(row.name || row.id) + '</option>'; }).join("") + '</select></label>' +
      '<label>或网易云歌手<input type="text" id="subscription-artist" placeholder="歌手链接或 ID"></label></div>' +
      '<div class="option-grid"><label>间隔（小时）<input type="number" id="subscription-hours" min="1" max="168" value="6"></label><label><input type="checkbox" id="subscription-existing"> 现有曲目也入库</label></div>' +
      '<div class="action-row compact"><button type="button" id="save-subscription" class="primary">添加订阅</button></div>' +
      '</div></details></article>' +
      '</div></div>';

    list.innerHTML = html;
    var acquireKind = "search";
    var qInput = document.getElementById("search-query");
    var submitBtn = document.getElementById("acquire-submit");
    var searchPanel = document.getElementById("acquire-search-panel");
    var playlistPanel = document.getElementById("acquire-playlist-panel");
    var hintEl = document.getElementById("acquire-detect-hint");
    function syncAcquireKind(nextKind, detectedPlatform) {
      acquireKind = nextKind;
      if (searchPanel) searchPanel.hidden = acquireKind !== "search";
      if (playlistPanel) playlistPanel.hidden = acquireKind !== "playlist";
      document.querySelectorAll("button[data-acquire-kind]").forEach(function (b) {
        b.setAttribute("aria-pressed", b.getAttribute("data-acquire-kind") === acquireKind ? "true" : "false");
      });
      if (detectedPlatform) {
        var pf = document.getElementById("remote-platform");
        if (pf) pf.value = detectedPlatform;
      }
      updateAcquireButtonLabel();
      if (hintEl) {
        hintEl.textContent = acquireKind === "playlist" ? "已切为歌单导入模式（自动识别公开链接或歌单 ID）" : "输入链接会自动切到歌单导入";
      }
    }
    function updateAcquireButtonLabel() {
      if (!submitBtn) return;
      if (acquireKind === "playlist") {
        var enq = document.getElementById("playlist-enqueue");
        var sub = document.getElementById("playlist-auto-subscribe");
        var modeEl = document.getElementById("playlist-mode");
        if (modeEl && modeEl.value === "pick") submitBtn.textContent = "读取并挑选曲目";
        else if (enq && !enq.checked) submitBtn.textContent = "仅保存歌单";
        else if (sub && sub.checked) submitBtn.textContent = "入库并订阅";
        else submitBtn.textContent = "拉取并入库";
      } else {
        submitBtn.textContent = "搜索并入库";
      }
    }
    var autoSwitchedPlaylist = false;
    document.querySelectorAll("button[data-acquire-kind]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        autoSwitchedPlaylist = false;
        syncAcquireKind(btn.getAttribute("data-acquire-kind"), "");
      });
    });
    if (qInput) {
      qInput.addEventListener("input", function () {
        var val = qInput.value.trim();
        var pf = detectPlaylistPlatform(val);
        var rid = document.getElementById("remote-playlist-id");
        if (rid) rid.value = val;
        if (pf) {
          if (acquireKind !== "playlist") autoSwitchedPlaylist = true;
          syncAcquireKind("playlist", pf);
        } else if (autoSwitchedPlaylist && acquireKind === "playlist") {
          autoSwitchedPlaylist = false;
          syncAcquireKind("search", "");
        }
      });
    }
    ["playlist-enqueue", "playlist-auto-subscribe", "playlist-mode"].forEach(function (id) {
      var el = document.getElementById(id);
      if (el) el.addEventListener("change", updateAcquireButtonLabel);
    });
    document.querySelectorAll("button[data-search-mode]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var mode = btn.getAttribute("data-search-mode");
        var sel = document.getElementById("search-scene");
        if (sel) sel.value = mode;
        document.querySelectorAll("button[data-search-mode]").forEach(function (other) {
          other.setAttribute("aria-pressed", other === btn ? "true" : "false");
        });
      });
    });
    var sitesBox = document.getElementById("search-sites");
    if (sitesBox) {
      var siteHtml = "";
      siteRows.forEach(function (site) {
        siteHtml += '<label><input type="checkbox" data-search-site="' + escapeText(site.name) + '"' + (site.enabled ? " checked" : "") + "> " + escapeText(site.name) + "</label><br>";
      });
      sitesBox.innerHTML = siteHtml || "还没有站点设置。";
    }
    var form = document.getElementById("search-form");
    if (form) form.addEventListener("submit", function (ev) {
      if (acquireKind === "playlist") {
        ev.preventDefault();
        var rid = document.getElementById("remote-playlist-id");
        if (rid && qInput) rid.value = qInput.value.trim();
        fetchRemotePlaylist();
        return;
      }
      submitSearch(ev);
    });
    bindPlaylists();
  }
  var renderSearch = renderAcquire;
  async function submitSearch(event) {
    event.preventDefault();
    if (loading) return;
    var query = document.getElementById("search-query").value.trim();
    var title = document.getElementById("search-title").value.trim() || query;
    if (!query) { setStatus("fail", "先填写检索关键词。"); return; }
    var confirmed = document.getElementById("search-identity-confirmed").checked;
    var tracklist = document.getElementById("search-identity-tracklist").checked;
    if (confirmed && !tracklist) { setStatus("fail", "确认身份前须先核对曲目清单。"); return; }
    var tracks = document.getElementById("search-tracks").value.split(",").map(function (v) { return v.trim(); }).filter(function (v) { return v; });
    var scene = document.getElementById("search-scene").value;
    if (scene === "playlist" && !tracks.length) { setStatus("fail", "歌单场景需要至少一个来源曲目 ID。"); return; }
    var sites = [];
    document.querySelectorAll("input[data-search-site]:checked").forEach(function (box) { sites.push(box.getAttribute("data-search-site")); });
    var streaming = document.getElementById("search-streaming").value;
    var jobID = "web-" + Date.now().toString(36);
    var identity = {
      evidence_id: "web-ev-" + Date.now().toString(36),
      kind: document.getElementById("search-identity-kind").value,
      source: document.getElementById("search-identity-source").value.trim() || "manual",
      subject_id: document.getElementById("search-identity-subject").value.trim(),
      tracklist_verified: tracklist,
      identity_confirmed: confirmed,
      payload: document.getElementById("search-identity-payload").value.trim()
    };
    var body = {job_id: jobID, batch_id: jobID, scene: scene, query: query, expected_title: title, expected_artist: document.getElementById("search-artist").value.trim(), source_track_ids: tracks, identity: identity, cookie: document.getElementById("search-cookie").value, synthetic: false};
    var playlistID = document.getElementById("search-playlist").value;
    if (playlistID) body.playlist_id = playlistID;
    if (sites.length) body.enabled_sites = sites;
    if (streaming !== "") body.streaming_enabled = streaming === "true";
    setBusy(true);
    setStatus("info", "正在提交搜索");
    try {
      var response = await fetch("/v1/search", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});
      var result = await response.json();
      if (!response.ok || !result || !result.ok) {
        setStatus("fail", "提交失败。" + (result && result.code ? "（" + result.code + "）" : ""));
        return;
      }
      view = "tasks";
      await reloadThen("ok", "已提交搜索，任务 " + jobID + "。");
    } catch (err) {
      setStatus("fail", "提交中断。");
    } finally {
      setBusy(false);
    }
  }
  async function postSetting(path, body) {
    var response = await fetch(path, {method: "POST", headers: {"Content-Type": "application/json", "X-MusicOps-Client": "1"}, body: JSON.stringify(body)});
    var result = await response.json();
    if (!response.ok || !result || !result.ok) throw new Error((result && (result.error || result.code)) || "请求失败");
    return result;
  }
  function savedMark(saved) {
    // The revision is the vault's internal write counter; showing "版本 3"
    // next to a password only makes people think something is wrong.
    return saved ? "已保存" : "未保存";
  }
  function moveOrder(index, delta) {
    var next = index + delta;
    if (next < 0 || next >= streamingOrder.length) return;
    var tmp = streamingOrder[index];
    streamingOrder[index] = streamingOrder[next];
    streamingOrder[next] = tmp;
    render();
  }
  function downloadCard() {
    if (!downloadSettings) return "";
    var statusByName = {};
    (downloadSettings.streaming_source_status || []).forEach(function (step) { statusByName[step.name] = step; });
    var orderHtml = streamingOrder.map(function (name, index) {
      var step = statusByName[name] || {};
      var note = step.enabled === false ? "（默认不启用，不会去请求）" : "";
      return '<p class="meta">' + escapeText(name) + escapeText(note) +
        ' <button type="button" data-order-move="' + index + ':-1">↑</button>' +
        ' <button type="button" data-order-move="' + index + ':1">↓</button></p>';
    }).join("");
    return '<article><h2>下载默认</h2><p class="meta">搜索时不指定流媒体回退，就用这里的选择。</p>' +
      '<label><input type="checkbox" id="download-streaming"' + (downloadSettings.streaming_enabled ? " checked" : "") + '> 流媒体回退（已启用的站点都没有精确匹配时，再尝试流媒体）</label>' +
      '<label>令牌下载预算（每个歌单批次，0 表示不花令牌）<input type="number" id="download-token-budget" min="0" max="100000" value="' + (downloadSettings.token_budget || 0) + '"></label>' +
      '<p class="meta">dicmusic、orpheus 几乎没有免费种子，正常下载就是用 FL 令牌。这里填每个歌单批次最多用多少个令牌；0 表示只用免费种子。流媒体引擎用随程序启动的内嵌引擎，不需要填地址（远程引擎用环境变量 MUSICOPS_ENGINE_URL）。</p>' +
      '<p><button type="button" id="save-download" class="primary">保存</button></p>' +
      '<p class="meta">流媒体回退顺序（可上下调整）：</p>' + orderHtml +
      '<p class="meta">统一下载顺序：1. Qobuz（最高优先级，启用并保存凭据后优先于四站）→ 2. 四站 PT（仅检索已启用的站点，服务器端保持禁用）→ 3. 流媒体回退（按上方顺序尝试 Tidal、Apple Music、QQ 音乐、网易云及歌单文件）。所有音频均须通过 FLAC 校验后才会刮削入库。</p></article>';
  }
  // A staled cookie answers as a guest: search still works, the download
  // does not. Ask each site instead of letting the job fail much later.
  async function checkCookieLogins() {
    var out = document.getElementById("cookie-check-result");
    if (!out) return;
    out.textContent = "正在问四个站点…";
    try {
      var response = await fetch("/v1/settings/cookies/check", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        out.textContent = "检查失败。";
        return;
      }
      out.innerHTML = (body.sites || []).map(function (row) {
        return escapeText(row.site) + "：" + (row.logged_in ? "已登录" : "未登录") + "（" + escapeText(row.detail || "") + "）";
      }).join("<br>");
    } catch (err) {
      out.textContent = "检查中断：" + err.message;
    }
  }
  function cookieCard() {
    var rows = cookieSettings.map(function (site) {
      return '<label>' + escapeText(site.name) + '（' + escapeText(site.host || "") + '）· ' + escapeText(savedMark(site.saved, site.revision)) +
        '<textarea id="cookie-' + escapeText(site.name) + '" rows="3" placeholder="粘贴 Cookie-Editor JSON；留空保留已保存的值"></textarea></label>' +
        '<p><button type="button" data-cookie-site="' + escapeText(site.name) + '">保存 ' + escapeText(site.name) + ' Cookie</button></p>';
    }).join("");
    return '<article><h2>站点 Cookie</h2><p class="meta">每站的 Cookie 加密保存在本机，只显示“已保存”，不回显内容。搜索、登录检查和下载优先用这里保存的 Cookie；检索时临时填写的 Cookie 只用于那一次。</p>' + rows + '<p><button type="button" id="check-cookies">检查登录状态</button></p><p id="cookie-check-result" class="meta"></p></article>';
  }
  function proxyCard() {
    if (!outboundProxy) return "";
    var current = outboundProxy.enabled ? ("已启用：" + escapeText(outboundProxy.active_url || outboundProxy.url)) : "未配置代理，外部请求直连";
    return '<article><h2>出站代理</h2><p class="meta">核心、流媒体引擎、FlareSolverr 和桌面更新检查的外部 HTTP/HTTPS 请求统一走这里，保存后立即生效。访问 qBittorrent、FlareSolverr、内置引擎和本机 API 的 localhost、127.0.0.0/8、::1 地址仍会直连。可填完整地址，也可直接填“主机:端口”。</p>' +
      '<p class="meta">当前：' + current + '</p>' +
      '<label>代理地址<input type="text" id="proxy-url" value="' + escapeText(outboundProxy.url || "") + '" placeholder="192.168.31.11:7890" autocomplete="off"></label>' +
      '<p><button type="button" id="save-proxy" class="primary">保存并切换</button> <button type="button" id="test-proxy">测试连接</button></p>' +
      '<p class="meta">留空并保存会关闭代理。地址不得包含用户名、密码、路径或查询参数。</p><p id="proxy-test-result" class="meta">' + escapeText(outboundProxy.config_error || "") + '</p></article>';
  }
  function aiCard() {
    if (!aiSettings) return "";
    return '<article><h2>AI 设置</h2><p class="meta">启用后，后台会持续自动核对可安全重放的项目，并保留单项/全部按钮用于手动加跑。旧网易云任务先按持久化的歌曲与专辑 ID 自证；模型不能单独放行，仍要通过本地的标题、艺人和版本校验。DicMusic/Orpheus 的未确认令牌不会自动重试或消费，仍按 FL 规则等待明确决定。API Key 加密保存在本机，不回显。</p>' +
      '<label><input type="checkbox" id="ai-enabled"' + (aiSettings.enabled ? " checked" : "") + '> 启用自动 AI 核对</label>' +
      '<label>AI 地址<input type="text" id="ai-base-url" value="' + escapeText(aiSettings.base_url || "") + '" placeholder="如 https://ai.example.com/v1"></label>' +
      '<label>模型<input type="text" id="ai-model" value="' + escapeText(aiSettings.model || "") + '"></label>' +
      '<label>API Key（' + escapeText(savedMark(aiSettings.key_saved, aiSettings.key_revision)) + '，留空保留）<input type="password" id="ai-key" autocomplete="off"></label>' +
      '<label>超时（秒）<input type="text" id="ai-timeout" value="' + escapeText(aiSettings.timeout) + '"></label>' +
      '<label>最大输出 token<input type="text" id="ai-max-tokens" value="' + escapeText(aiSettings.max_output_tokens) + '"></label>' +
      '<label>温度<input type="text" id="ai-temperature" value="' + escapeText(aiSettings.temperature) + '"></label>' +
      '<p><button type="button" id="save-ai" class="primary">保存</button> <button type="button" id="test-ai">测试连接</button></p><p id="ai-test-result" class="meta"></p></article>';
  }
  function qbtCard() {
    if (!qbtSettings) return "";
    return '<article><h2>qBittorrent</h2><p class="meta">下载用的 qBittorrent 地址和登录。登录加密保存在本机，不回显。用户名和密码要一起填；密码留空则保留已保存的登录。</p>' +
      '<label>地址<input type="text" id="qbt-base-url" value="' + escapeText(qbtSettings.base_url || "") + '" placeholder="http://127.0.0.1:8080"></label>' +
      '<label>用户名<input type="text" id="qbt-username" autocomplete="off"></label>' +
      '<label>密码（' + escapeText(savedMark(qbtSettings.login_saved, qbtSettings.login_revision)) + '，留空保留）<input type="password" id="qbt-password" autocomplete="off"></label>' +
      '<label>分类<input type="text" id="qbt-category" value="' + escapeText(qbtSettings.category || "") + '"></label>' +
      '<label>标签<input type="text" id="qbt-tags" value="' + escapeText(qbtSettings.tags || "") + '"></label>' +
      '<p><button type="button" id="save-qbt" class="primary">保存</button> <button type="button" id="test-qbt">测试连接</button> <button type="button" id="unify-qbt-tags">统一旧标签</button></p><p id="qbt-test-result" class="meta"></p></article>';
  }
  function solverCard() {
    if (!solverSettings) return "";
    var runtime = solverRuntime && solverRuntime.state ? "当前：" + (solverRuntime.state === "ready" ? "可用" : (solverRuntime.state === "starting" ? "正在启动" : "启动失败")) + (solverRuntime.detail ? "，" + solverRuntime.detail : "") + (solverRuntime.version ? "，版本 " + solverRuntime.version : "") : "当前：未由本程序启动。";
    return '<article><h2>FlareSolverr</h2><p class="meta">浏览器验证服务，地址须为本机回环地址。只有遇到浏览器挑战的只读请求会交给它重试：直连仍是首选，登录失效、限流和取种子的请求不会被重放。启用后若勾选自动启动并填好可执行程序，程序启动时会自行拉起服务，退出时一并停止。</p>' +
      '<p class="meta">' + escapeText(runtime) + '</p>' +
      '<label><input type="checkbox" id="solver-managed"' + (solverSettings.managed ? " checked" : "") + '> 由引擎管理（用内置 FlareSolverr）</label>' +
      '<label><input type="checkbox" id="solver-enabled"' + (solverSettings.enabled ? " checked" : "") + '> 启用浏览器验证</label>' +
      '<label>地址<input type="text" id="solver-base-url" value="' + escapeText(solverSettings.base_url || "") + '"></label>' +
      '<label>超时（秒，10–120）<input type="text" id="solver-timeout" value="' + escapeText(solverSettings.timeout) + '"></label>' +
      '<label>可执行程序（仅 Windows，.exe 绝对路径）<input type="text" id="solver-executable" value="' + escapeText(solverSettings.executable || "") + '"></label>' +
      '<label><input type="checkbox" id="solver-auto-start"' + (solverSettings.auto_start ? " checked" : "") + '> 程序启动时一并启动（Windows，需填可执行程序）</label>' +
      '<p><button type="button" id="save-solver" class="primary">保存</button> <button type="button" id="test-solver">测试连接</button></p><p id="solver-test-result" class="meta"></p></article>';
  }
  function qobuzCard() {
    var st = qobuzStatus || {};
    var summary = st.saved ? ((st.enabled ? "已启用（最高优先级）" : "已保存但未启用") + (st.has_token ? " · 已保存 user_auth_token" : " · 已保存账号密码") + (st.user_id ? " · UID " + st.user_id : "")) : "未配置凭据（配置并启用后将作为最高优先级下载源）";
    var fmt = String(st.max_format_id || 27);
    return '<article><h2>Qobuz 直连下载（最高优先级）</h2>' +
      '<p class="meta">启用并保存有效 Qobuz 凭据后，单曲与整专逐轨下载均按 <strong>Qobuz 优先 → 四站 PT → 流媒体回退</strong> 执行；仅下载无损/Hi-Res FLAC（拒绝 MP3 与 30 秒试听），凭据加密保存在本机加密库中，不回显。</p>' +
      '<p class="meta">当前：' + escapeText(summary) + '</p>' +
      '<label><input type="checkbox" id="qobuz-enabled"' + (st.enabled ? " checked" : "") + '> 启用 Qobuz 最高优先级下载</label>' +
      '<label>最高音质档位<select id="qobuz-format">' +
      '<option value="27"' + (fmt === "27" ? " selected" : "") + '>Hi-Res 24-bit / 192 kHz（自动向下兼容）</option>' +
      '<option value="7"' + (fmt === "7" ? " selected" : "") + '>Hi-Res 24-bit / 96 kHz</option>' +
      '<option value="6"' + (fmt === "6" ? " selected" : "") + '>CD 无损 16-bit / 44.1 kHz</option>' +
      '</select></label>' +
      '<label>User Auth Token（推荐：浏览器登录 play.qobuz.com 后从 Local Storage 复制，留空保留已保存值）<input type="password" id="qobuz-token" autocomplete="off" placeholder="留空保留已保存的令牌"></label>' +
      '<label>User ID（可选）<input type="text" id="qobuz-user-id" value="' + escapeText(st.user_id || "") + '" autocomplete="off" placeholder="如 16136588"></label>' +
      '<label>邮箱（可选回退登录）<input type="text" id="qobuz-email" autocomplete="off" placeholder="留空保留已保存值"></label>' +
      '<label>密码（可选，留空保留）<input type="password" id="qobuz-password" autocomplete="off"></label>' +
      '<p class="action-row"><button type="button" id="save-qobuz" class="primary">保存 Qobuz</button> <button type="button" id="test-qobuz">测试连接</button>' + (st.saved ? ' <button type="button" id="clear-qobuz" class="danger">清除凭据</button>' : '') + '</p><p id="qobuz-result" class="meta"></p></article>';
  }
  function appleMusicCard() {
    var st = appleMusicStatus || {};
    var summary = st.ready ? "已就绪（gamdl 与 Cookie 已配置并启用）" : (st.saved ? (st.gamdl_available ? "已保存 Cookie · gamdl 已发现" + (st.enabled ? "" : "（未启用）") : "已保存 Cookie，但未找到 gamdl（设置 MUSICOPS_GAMDL_BIN 或安装到 PATH）") : "未保存 Cookie（保存后自动启用 gamdl）");
    var codec = String(st.codec_priority || "alac-hires,alac-lossless,alac");
    var health = st.health || {};
    var healthText = health.invalid ? ("登录态失效" + (health.reason ? "（" + health.reason + "）" : "") + "，请更新 Cookie") : "登录态正常";
    var wrapperText = st.wrapper_configured ? (st.wrapper_healthy ? ("已连接 · ALAC " + (st.alac_ready ? "就绪" : "未就绪（检查账号）")) : "不可用（已降级直连 gamdl）") : "未配置（可选，设置 MUSICOPS_GAMDL_WRAPPER_URL）";
    return '<article><h2>Apple Music gamdl（无损 / Hi-Res 优先）</h2>' +
      '<p class="meta">配置 gamdl 与 Apple Music Cookie 后，Apple Music 会作为流媒体选源与全库音质升级的优先来源：优先请求 ALAC（最高 24-bit/192kHz），输出无损 FLAC 并走统一刮削、去序号命名与歌词署名（- Presented by : MusicOps -）。未配置时静默跳过，不影响其他来源。</p>' +
      '<p class="meta">当前：' + escapeText(summary) + ' · ' + escapeText(healthText) + ' · wrapper：' + escapeText(wrapperText) + '</p>' +
      '<label><input type="checkbox" id="applemusic-enabled"' + (st.enabled ? " checked" : "") + '> 启用 Apple Music gamdl 优先下载</label>' +
      '<label>编码优先级<select id="applemusic-codec">' +
      '<option value="alac-hires,alac-lossless,alac"' + (codec === "alac-hires,alac-lossless,alac" || codec === "alac" ? " selected" : "") + '>ALAC Hi-Res 无损优先（推荐）</option>' +
      '<option value="alac,aac-web"' + (codec === "alac,aac-web" ? " selected" : "") + '>ALAC 优先，回退 AAC</option>' +
      '</select></label>' +
      '<label>Storefront（默认 cn）<input type="text" id="applemusic-storefront" value="' + escapeText(st.storefront || "cn") + '" autocomplete="off"></label>' +
      '<label>Cookie（Cookie-Editor 导出的 JSON 或 Netscape cookies.txt，只保存在本机加密库）<textarea id="applemusic-cookie" rows="3" placeholder="粘贴 Cookie-Editor 导出的 JSON"></textarea></label>' +
      '<p class="action-row"><button type="button" id="save-applemusic" class="primary">保存 Apple Music</button> <button type="button" id="test-applemusic">检查 Cookie 登录态</button>' + (st.saved ? ' <button type="button" id="clear-applemusic" class="danger">清除 Cookie</button>' : '') + '</p><p id="applemusic-result" class="meta"></p></article>';
  }
  async function saveAppleMusic() {
    var btn = document.getElementById("save-applemusic");
    var result = document.getElementById("applemusic-result");
    if (btn) btn.disabled = true;
    if (result) result.textContent = "正在保存 Apple Music 设置…";
    var payload = {
      enabled: !!(document.getElementById("applemusic-enabled") && document.getElementById("applemusic-enabled").checked),
      codec_priority: (document.getElementById("applemusic-codec") && document.getElementById("applemusic-codec").value) || "alac-hires,alac-lossless,alac",
      storefront: (document.getElementById("applemusic-storefront") && document.getElementById("applemusic-storefront").value.trim()) || "cn"
    };
    var cookie = (document.getElementById("applemusic-cookie") && document.getElementById("applemusic-cookie").value.trim()) || "";
    if (cookie) payload.cookie_json = cookie;
    try {
      var response = await fetch("/v1/settings/streaming/applemusic", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "保存失败。";
        return;
      }
      if (document.getElementById("applemusic-cookie")) document.getElementById("applemusic-cookie").value = "";
      if (result) result.textContent = body.ready ? "已保存，Apple Music gamdl 已就绪。" : "已保存。";
      load(true);
    } catch (err) {
      if (result) result.textContent = "保存中断：" + err.message;
    } finally {
      if (btn) btn.disabled = false;
    }
  }
  async function testAppleMusic() {
    var btn = document.getElementById("test-applemusic");
    var result = document.getElementById("applemusic-result");
    if (btn) btn.disabled = true;
    if (result) result.textContent = "正在检查 Apple Music Cookie 登录态…";
    try {
      var response = await fetch("/v1/settings/streaming/applemusic/status");
      var body = await response.json();
      if (result) result.textContent = body && body.ok ? ((body.logged_in ? "登录态有效" : "登录态失效") + (body.message ? "：" + body.message : "") + (body.alert ? "（已发出管理员告警）" : "")) : ((body && (body.error || body.code)) || "检查失败。");
      load(true);
    } catch (err) {
      if (result) result.textContent = "检查中断：" + err.message;
    } finally {
      if (btn) btn.disabled = false;
    }
  }
  function userEditingForm() {
    var el = document.activeElement;
    if (el) {
      var tag = (el.tagName || "").toUpperCase();
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    }
    return !!document.querySelector(".advanced-fold[open], .composer-group[open]");
  }
  async function saveQobuz() {
    var btn = document.getElementById("save-qobuz");
    var result = document.getElementById("qobuz-result");
    if (btn) btn.disabled = true;
    if (result) result.textContent = "正在保存 Qobuz 设置…";
    var payload = {
      enabled: !!(document.getElementById("qobuz-enabled") && document.getElementById("qobuz-enabled").checked),
      max_format_id: parseInt((document.getElementById("qobuz-format") && document.getElementById("qobuz-format").value) || "27", 10),
      user_id: (document.getElementById("qobuz-user-id") && document.getElementById("qobuz-user-id").value.trim()) || ""
    };
    var tok = (document.getElementById("qobuz-token") && document.getElementById("qobuz-token").value.trim()) || "";
    var email = (document.getElementById("qobuz-email") && document.getElementById("qobuz-email").value.trim()) || "";
    var pass = (document.getElementById("qobuz-password") && document.getElementById("qobuz-password").value) || "";
    if (tok) payload.user_auth_token = tok;
    if (email) payload.email = email;
    if (pass) payload.password = pass;
    try {
      var response = await fetch("/v1/settings/streaming/qobuz", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "保存失败。";
        return;
      }
      if (document.getElementById("qobuz-token")) document.getElementById("qobuz-token").value = "";
      if (document.getElementById("qobuz-password")) document.getElementById("qobuz-password").value = "";
      if (result) result.textContent = "已保存 Qobuz 设置。";
      load(true);
    } catch (err) {
      if (result) result.textContent = "保存中断：" + err.message;
    } finally {
      if (btn) btn.disabled = false;
    }
  }
  async function testQobuz() {
    var btn = document.getElementById("test-qobuz");
    var result = document.getElementById("qobuz-result");
    if (btn) btn.disabled = true;
    if (result) result.textContent = "正在验证 Qobuz 连接与无损流…";
    var payload = {
      max_format_id: parseInt((document.getElementById("qobuz-format") && document.getElementById("qobuz-format").value) || "27", 10)
    };
    var tok = (document.getElementById("qobuz-token") && document.getElementById("qobuz-token").value.trim()) || "";
    var email = (document.getElementById("qobuz-email") && document.getElementById("qobuz-email").value.trim()) || "";
    var pass = (document.getElementById("qobuz-password") && document.getElementById("qobuz-password").value) || "";
    if (tok) payload.user_auth_token = tok;
    if (email) payload.email = email;
    if (pass) payload.password = pass;
    try {
      var response = await fetch("/v1/settings/streaming/qobuz/test", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (result) result.textContent = (body && (body.message || body.error)) || (response.ok ? "连接正常。" : "连接失败。");
    } catch (err) {
      if (result) result.textContent = "测试中断：" + err.message;
    } finally {
      if (btn) btn.disabled = false;
    }
  }
  function neteaseCard() {
    var saved = neteaseStatus && neteaseStatus.saved;
    return '<article><h2>内置网易云</h2><p class="meta">内置源：不需要外部引擎。保存账号 Cookie 后，网易云歌单会优先取无损 FLAC；四站等来源都没有时，账号只返回 320k MP3 也会转成带“有损来源”标记的 FLAC 完成入库，后续音质升级会继续寻找真正无损版本。同一份 Cookie 也用于读取网易云歌单。</p>' +
      '<p class="meta">当前：' + (saved ? "已保存账号 Cookie" : "未保存，内置网易云不会启用") + "</p>" +
      '<label>账号 Cookie（浏览器扩展导出的 JSON，只保存在本机加密库）<textarea id="netease-cookie" rows="3" placeholder="粘贴 Cookie-Editor 导出的 JSON"></textarea></label>' +
      '<p><button type="button" id="save-netease" class="primary">保存 Cookie</button></p><p id="netease-result" class="meta"></p></article>';
  }
  async function saveNetease() {
    var result = document.getElementById("netease-result");
    var value = document.getElementById("netease-cookie").value.trim();
    if (!value) { if (result) result.textContent = "先粘贴 Cookie。"; return; }
    try {
      var response = await fetch("/v1/settings/streaming/netease", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({cookie_json: value})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "没有保存。";
        return;
      }
      document.getElementById("netease-cookie").value = "";
      if (result) result.textContent = body.saved ? "已保存。" + (body.playlist_ref === false ? "（歌单引用未写入，歌单读取可能仍需要旧凭据）" : "歌单读取也使用这份 Cookie。") : "没有保存。";
      load(true);
    } catch (err) {
      if (result) result.textContent = "保存中断。";
    }
  }
  function lyricsCard() {
    if (!lyricsSettings) return "";
    return '<article><h2>歌词与封面服务</h2><p class="meta">地址与路径对应 LrcApi 项目（lyrics_path 返回 LRC 文本，cover_path 返回图片）。主服务须为 HTTPS，本机回环可用 HTTP。鉴权值按原样保存，不会自动加上 Bearer 前缀，并且加密保存在本机——带凭据时不会跟随跳转，避免把凭据发到别的主机。保存后，补齐标签时会按曲名、艺人、专辑取歌词和封面；服务没有这一首（404）就跳过，网络失败则不写文件。</p>' +
      '<label>服务地址<input type="text" id="lyrics-base-url" value="' + escapeText(lyricsSettings.base_url || "") + '"></label>' +
      '<label>歌词路径<input type="text" id="lyrics-path" value="' + escapeText(lyricsSettings.lyrics_path || "") + '"></label>' +
      '<label>候选路径<input type="text" id="lyrics-candidates-path" value="' + escapeText(lyricsSettings.candidates_path || "") + '"></label>' +
      '<label>封面路径<input type="text" id="lyrics-cover-path" value="' + escapeText(lyricsSettings.cover_path || "") + '"></label>' +
      '<label>封面写入<select id="lyrics-write-mode"><option value="sidecar"' + (lyricsSettings.write_mode === "embedded" ? "" : " selected") + '>内嵌并保留同名 jpg</option><option value="embedded"' + (lyricsSettings.write_mode === "embedded" ? " selected" : "") + '>只写入 FLAC 内嵌图片</option></select></label>' +
      '<label>鉴权请求头<input type="text" id="lyrics-auth-header" value="' + escapeText(lyricsSettings.auth_header || "") + '"></label>' +
      '<label>鉴权值（' + escapeText(savedMark(lyricsSettings.auth_saved, lyricsSettings.auth_revision)) + '，留空保留）<input type="password" id="lyrics-auth" autocomplete="off"></label>' +
      '<p><button type="button" id="save-lyrics" class="primary">保存</button> <button type="button" id="test-lyrics">测试连接</button></p><p id="lyrics-test-result" class="meta"></p></article>';
  }
  function discogsCard() {
    if (!discogsSettings) return "";
    return '<article><h2>Discogs</h2><p class="meta">在线专辑识别用的 Token，加密保存在本机。保存后，目录识别会向 Discogs 查询候选；这些候选不能单独确认是哪一张发行。</p>' +
      '<label>Token（' + escapeText(savedMark(discogsSettings.token_saved, discogsSettings.token_revision)) + '，留空保留）<input type="password" id="discogs-token" autocomplete="off"></label>' +
      '<p><button type="button" id="save-discogs" class="primary">保存</button> <button type="button" id="test-discogs">测试连接</button></p><p id="discogs-test-result" class="meta"></p></article>';
  }
  function libraryCard() {
    if (!librarySettings) return "";
    return '<article><h2>音乐库目录</h2><p class="meta">新入库的音频放这里；改目录只影响新入库，已入库的文件不动，各自按入库时的目录解析。目录须为绝对路径，不能是磁盘根目录，不能与状态/备份目录重叠。</p>' +
      '<label>音乐库目录<input type="text" id="library-dir" value="' + escapeText(librarySettings.library_dir || "") + '" placeholder="留空用默认：' + escapeText(librarySettings.default_library_dir || "") + '"></label>' +
      '<p class="meta">当前生效：' + escapeText(librarySettings.effective_library_dir || "") + '</p>' +
      '<h2>临时下载与处理目录</h2><p class="meta">有独立 SSD 时填这里：下载、上传、整理副本和做种副本落在该目录，验证后的成品才写到音乐库。临时缓存上限只限制下载与整理副本；永久做种原件不计入该上限，也不会自动清理。留空沿用状态目录。只影响之后开始的任务，已在进行的任务沿用原路径；不能与音乐库重叠。</p>' +
      '<label>临时目录<input type="text" id="library-work-dir" value="' + escapeText(librarySettings.work_dir || "") + '" placeholder="留空用默认：状态目录"></label>' +
      '<p class="meta">当前生效：' + escapeText(librarySettings.effective_work_dir || "") + '</p>' +
      '<h2>本机 MusicBrainz 目录（可选）</h2><p class="meta">填写本机或内网 MusicBrainz 根地址（如 http://127.0.0.1:5000）并保存后，才允许在定向刮削与歌词补写的「目录地址」中使用同一个地址；留空时始终使用官方 MusicBrainz。HTTP 仅允许本机或内网地址。</p>' +
      '<label>允许的本机 MusicBrainz 地址<input type="text" id="library-catalog-url" value="' + escapeText(librarySettings.catalog_base_url || "") + '" placeholder="http://127.0.0.1:5000（留空不使用）"></label>' +
      '<p class="meta">当前生效：' + escapeText(librarySettings.effective_catalog_base_url || "未配置") + '</p>' +
      '<p><button type="button" id="save-library" class="primary">保存</button></p></article>';
  }
  function serversCard() {
    if (!serverSettings) return "";
    var plex = serverSettings.plex || {};
    var navidrome = serverSettings.navidrome || {};
    return '<article><h2>音乐服务器</h2><p class="meta">入库完成后通知服务器重新扫描：先 Navidrome，再 Plex。通知失败只写在任务说明里，不会挡住入库。Token 和密码加密保存在本机，不回显。</p>' +
      '<h2>Plex</h2>' +
      '<label><input type="checkbox" id="plex-enabled"' + (plex.enabled ? " checked" : "") + '> 启用 Plex 通知</label>' +
      '<label>地址<input type="text" id="plex-url" value="' + escapeText(plex.url || "") + '" placeholder="http://127.0.0.1:32400"></label>' +
      '<label>音乐库 ID<input type="text" id="plex-section-id" value="' + escapeText(plex.section_id || "") + '" placeholder="先测试读取音乐库列表"></label>' +
      '<label>Token（' + escapeText(savedMark(plex.token_saved, plex.token_revision)) + '，留空保留）<input type="password" id="plex-token" autocomplete="off"></label>' +
      '<p><button type="button" id="save-plex" class="primary">保存 Plex</button> <button type="button" id="test-plex">测试并读取音乐库列表</button></p><p id="plex-test-result" class="meta"></p><p id="plex-sections"></p>' +
      '<h2>Navidrome</h2>' +
      '<label><input type="checkbox" id="navidrome-enabled"' + (navidrome.enabled ? " checked" : "") + '> 启用 Navidrome 通知</label>' +
      '<label>地址<input type="text" id="navidrome-url" value="' + escapeText(navidrome.url || "") + '"></label>' +
      '<label>用户名<input type="text" id="navidrome-username" value="' + escapeText(navidrome.username || "") + '" autocomplete="off"></label>' +
      '<label>密码（' + escapeText(savedMark(navidrome.password_saved, navidrome.password_revision)) + '，留空保留）<input type="password" id="navidrome-password" autocomplete="off"></label>' +
      '<p><button type="button" id="save-navidrome" class="primary">保存 Navidrome</button> <button type="button" id="test-navidrome">测试连接</button></p><p id="navidrome-test-result" class="meta"></p>' +
      '<h2>Roon</h2><p class="meta">内嵌扩展：连接后在 Roon 的「设置 → 扩展」里把 MusicOps 打开一次，之后会记住。可以列播放区、播放/暂停/切歌、调音量。</p>' +
      '<label>主机<input type="text" id="roon-host" value="127.0.0.1"></label><label>端口<input type="number" id="roon-port" value="9330"></label>' +
      '<p><button type="button" id="roon-connect" class="primary">连接 Roon</button> <button type="button" id="roon-disconnect">断开</button></p>' +
      '<p id="roon-result" class="meta"></p><div id="roon-zones"></div></article>';
  }
  function playlistsCard() {
    var saved = playlistRows.map(function (row) {
      return '<div class="saved-playlist"><div><strong>' + escapeText(row.name || row.id) + '</strong><span>' + displayNumber(row.track_count) + ' 首' + (row.error ? ' · ' + escapeText(row.error) : '') + '</span></div><span class="saved-playlist-id">' + escapeText(row.id) + '</span></div>';
    }).join("");
    var subs = subscriptionRows.map(function (row) {
      return '<div class="saved-playlist"><div><strong>' + escapeText(row.name || row.playlist_id) + '</strong><span>每 ' + escapeText(row.interval_hours) + ' 小时 · ' + (row.paused ? '已暂停' : row.next_check ? '下次检查 ' + escapeText(new Date(row.next_check).toLocaleString()) : '等待检查') + (row.last_result ? ' · ' + escapeText(row.last_result) : '') + '</span></div><div class="inline-actions"><button type="button" data-sub-check="' + escapeText(row.playlist_id) + '">立即检查</button><button type="button" data-sub-pause="' + escapeText(row.playlist_id) + '" data-paused="' + (row.paused ? "1" : "0") + '">' + (row.paused ? "恢复" : "暂停") + '</button><button type="button" data-sub-delete="' + escapeText(row.playlist_id) + '" class="quiet">删除</button></div></div>';
    }).join("");
    return '<div class="composer-grid"><section class="composer-section composer-section-primary"><div class="section-heading"><div><h2>从平台导入</h2><p class="section-copy">读取公开歌单的曲目信息，再把缺歌和目标专辑送进后台流水线。</p></div><span class="section-badge">自动处理</span></div>' +
      '<div class="field-grid"><label>平台（粘贴链接自动识别）<select id="remote-platform"><option value="netease">网易云音乐</option><option value="kugou">酷狗</option><option value="qishui">汽水</option><option value="migu">咪咕</option><option value="applemusic">Apple Music</option><option value="spotify">Spotify</option><option value="youtube">YouTube</option><option value="qqmusic">QQ 音乐</option><option value="kuwo">酷我</option></select></label><label>歌单链接或 ID<input type="text" id="remote-playlist-id" placeholder="直接粘贴任意平台公开歌单链接或 ID"></label></div>' +
      '<div class="option-grid composer-options"><label><input type="checkbox" id="playlist-enqueue" checked> 拉取后直接创建入库任务</label><label><input type="checkbox" id="playlist-auto-subscribe" checked> 同时开启周期自动订阅</label><label><input type="checkbox" id="playlist-album" checked> 同时补全缺失的整张专辑</label><label>入库范围<select id="playlist-mode"><option value="all">全部曲目</option><option value="pick">先选择部分曲目</option></select></label></div>' +
      '<details class="advanced-fold"><summary>调试选项</summary><div class="advanced-fold-body"><label>本机测试地址（留空访问公开接口）<input type="text" id="remote-base" placeholder="留空访问平台公开接口"></label></div></details>' +
      '<div class="action-row"><button type="button" id="fetch-playlist" class="primary">拉取并创建入库任务</button><span class="form-note">不会直接打开歌单文件里的链接</span></div><p id="playlist-fetch-result" class="meta" aria-live="polite"></p><div id="playlist-pick"></div></section>' +
      '<section class="composer-section"><div class="section-heading"><div><h2>快速入库与周期订阅</h2><p class="section-copy">与 TG Bot 能力完全一致：支持全平台歌单 / 专辑 / 单曲链接、MusicBrainz 歌手正规专辑/EP 与指定专辑入库。</p></div><span class="section-badge">全平台</span></div>' +
      '<div class="field-grid"><label>全平台链接（歌单 / 专辑 / 单曲）<input type="text" id="intake-url" placeholder="Qobuz / Deezer / Apple / Spotify / 网易云 / QQ / 汽水 / 酷我 / 酷狗 / YouTube"></label><label>订阅间隔（小时）<input type="number" id="intake-hours" min="1" max="168" value="6"></label></div>' +
      '<div class="action-row"><button type="button" id="intake-url-once" class="primary">单次入库</button><button type="button" id="intake-url-sub">周期订阅</button></div><p id="intake-url-result" class="meta" aria-live="polite"></p>' +
      '<div class="field-grid" style="margin-top:12px"><label>歌手名（MusicBrainz 正规专辑 / EP）<input type="text" id="intake-artist-q" placeholder="如 Avicii / 周杰伦"></label><div class="action-row" style="align-items:flex-end"><button type="button" id="intake-artist-search">搜索歌手</button></div></div><div id="intake-artist-results" class="saved-list"></div>' +
      '<div class="field-grid" style="margin-top:12px"><label>专辑歌手<input type="text" id="intake-album-artist" placeholder="歌手名"></label><label>专辑名<input type="text" id="intake-album-name" placeholder="专辑名"></label><label>年份（可选）<input type="text" id="intake-album-year" placeholder="如 2013"></label></div>' +
      '<div class="action-row"><button type="button" id="intake-album-submit">单次入库整张专辑</button></div><p id="intake-album-result" class="meta" aria-live="polite"></p></section>' +
      '<section class="composer-section"><div class="section-heading"><div><h2>已存歌单</h2><p class="section-copy">' + (playlistRows.length ? '可在检索页作为流媒体回退来源。' : '还没有已存歌单。') + '</p></div><span class="section-count">' + displayNumber(playlistRows.length) + '</span></div><div class="saved-list">' + (saved || '<div class="inline-empty">保存歌单后会显示在这里。</div>') + '</div></section>' +
      '<details class="composer-group"><summary><span><strong>导入文件或文本</strong><small>M3U、CSV、JSON、TSV、TXT 或 XLSX</small></span><span class="summary-disclosure" aria-hidden="true"></span></summary><div class="composer-group-body"><div class="field-grid"><label>歌单名称<input type="text" id="playlist-name" placeholder="留空使用文件里的名称"></label><label>文本顺序<select id="playlist-order"><option value="artist-title">歌手 - 歌名</option><option value="title-artist">歌名 - 歌手</option></select></label></div><label>上传文件<input type="file" id="playlist-file" accept=".m3u,.m3u8,.json,.csv,.tsv,.txt,.xlsx"></label><label>或粘贴内容<textarea id="playlist-content" rows="4" placeholder="歌手 - 歌名，或带表头的 CSV / JSON"></textarea></label><div class="action-row"><button type="button" id="save-playlist" class="primary">保存歌单</button></div></div></details>' +
      '<details class="composer-group"><summary><span><strong>识别链接</strong><small>只在本地解析平台与歌单 ID</small></span><span class="summary-disclosure" aria-hidden="true"></span></summary><div class="composer-group-body"><label>分享链接或歌单 ID<input type="text" id="playlist-link" placeholder="https://music.163.com/playlist?id=123"></label><div class="action-row"><button type="button" id="locate-playlist">识别链接</button></div><p id="playlist-locate-result" class="meta"></p></div></details>' +
      '<details class="composer-group" open><summary><span><strong>已订阅歌单与歌手管理</strong><small>定时检查新增曲目（新订阅歌手请直接使用上方按名字搜索匹配）</small></span><span class="summary-disclosure" aria-hidden="true"></span></summary><div class="composer-group-body"><div class="field-grid"><label>已存歌单<select id="subscription-playlist"><option value="">选择已存歌单</option>' + playlistRows.map(function (row) { return '<option value="' + escapeText(row.id) + '">' + escapeText(row.name || row.id) + '</option>'; }).join("") + '</select></label><label>间隔（小时）<input type="number" id="subscription-hours" min="1" max="168" value="6"></label></div><label><input type="checkbox" id="subscription-existing"> 现有曲目也入库</label><div class="action-row"><button type="button" id="save-subscription" class="primary">订阅所选歌单</button></div><div class="saved-list">' + (subs || '<div class="inline-empty">还没有订阅。</div>') + '</div></div></details></div>';
  }
  function migrationCard() {
    var report = migrationReport || {};
    var counts = report.report || {};
    var summary = report.found ? ("已迁入曲目 " + (counts.library || 0) + "，待核对任务 " + (counts.jobs || 0) + "，令牌记录 " + (counts.tokens || 0) + "。") : "还没有旧版活动数据回执。";
    return '<article><h2>从旧版迁入</h2><p class="meta">' + escapeText(report.note || "启动时会读取旧版数据库。音乐文件不移动。") + "</p><p>" + escapeText(summary) + "</p>" +
      '<p class="meta">旧库归档' + (report.cold_archive ? "仍保留" : "还没有") + "。自动安装更新：" + (report.auto_install ? "会" : "不会") + "。</p>" +
      '<p><button type="button" id="rollback-migration">回退迁入的索引</button></p><p id="migration-result" class="meta"></p></article>';
  }
  function downloadSourcesSection() {
    var qOn = !!(qobuzStatus && qobuzStatus.enabled && qobuzStatus.saved);
    var ptCount = siteRows.filter(function (s) { return s.enabled; }).length;
    var stOn = !!(downloadSettings && downloadSettings.streaming_enabled);
    var ribbon = '<div class="priority-ribbon" aria-label="下载优先级链路">' +
      '<span class="priority-node' + (qOn ? ' on' : '') + '">① Qobuz 无损优先' + (qOn ? ' · 已启用' : ' · 未启用') + '</span>' +
      '<span class="priority-arrow">→</span>' +
      '<span class="priority-node' + (ptCount > 0 ? ' on' : '') + '">② 四站 PT · ' + (ptCount > 0 ? ('已启 ' + ptCount + ' 站') : '全部禁用') + '</span>' +
      '<span class="priority-arrow">→</span>' +
      '<span class="priority-node' + (stOn ? ' on' : '') + '">③ 流媒体回退' + (stOn ? ' · 已启用' : ' · 已关闭') + '</span></div>';
    var allowCard = '<article><h2>四站 PT 开关</h2><p class="meta">控制允许访问的 PT 站点；全部取消后跳过四站检索与种子下载。</p>';
    if (!siteRows.length) {
      allowCard += '<p class="meta">还没有站点设置。</p>';
    } else {
      siteRows.forEach(function (site) {
        allowCard += '<label><input type="checkbox" data-site="' + escapeText(site.name) + '"' + (site.enabled ? " checked" : "") + "> " + escapeText(site.name) + "（" + escapeText(site.host || "") + "）</label>";
      });
      allowCard += '<div class="action-row compact"><button type="button" id="save-sites" class="primary">保存站点开关</button></div>';
    }
    allowCard += '</article>';
    var preflightCard = '<article><h2>PT 登录与令牌预检</h2><p class="meta">只读检查登录状态与令牌余额，不消耗令牌。</p>' +
      '<label>站点<select id="preflight-site">' + siteRows.map(function (site) { return '<option value="' + escapeText(site.name) + '">' + escapeText(site.name) + "</option>"; }).join("") + '</select></label>' +
      '<label>临时 Cookie（留空用已保存值）<input type="password" id="preflight-cookie" autocomplete="off"></label>' +
      '<div class="action-row compact"><button type="button" id="run-preflight" class="primary">检查登录</button></div><p id="preflight-result" class="meta"></p></article>';
    return ribbon + qobuzCard() + allowCard + cookieCard() + preflightCard + neteaseCard() + appleMusicCard() + downloadCard();
  }
  function bindDownloadSources() {
    var save = document.getElementById("save-sites");
    if (save) save.addEventListener("click", saveSites);
    var saveQobuzButton = document.getElementById("save-qobuz");
    if (saveQobuzButton) saveQobuzButton.addEventListener("click", saveQobuz);
    var testQobuzButton = document.getElementById("test-qobuz");
    if (testQobuzButton) testQobuzButton.addEventListener("click", testQobuz);
    var clearQobuzButton = document.getElementById("clear-qobuz");
    if (clearQobuzButton) clearQobuzButton.addEventListener("click", function () {
      askConfirm("确定清除已保存的 Qobuz 凭据并停用最高优先级下载？", async function () {
        var result = document.getElementById("qobuz-result");
        try {
          var resp = await fetch("/v1/settings/streaming/qobuz", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({clear: true})});
          var body = await resp.json();
          if (result) result.textContent = (resp.ok && body && body.ok) ? "已清除 Qobuz 凭据。" : "清除失败。";
          load(true);
        } catch (err) {
          if (result) result.textContent = "清除中断：" + err.message;
        }
      });
    });
    var saveNeteaseButton = document.getElementById("save-netease");
    if (saveNeteaseButton) saveNeteaseButton.addEventListener("click", saveNetease);
    var saveAppleMusicButton = document.getElementById("save-applemusic");
    if (saveAppleMusicButton) saveAppleMusicButton.addEventListener("click", saveAppleMusic);
    var testAppleMusicButton = document.getElementById("test-applemusic");
    if (testAppleMusicButton) testAppleMusicButton.addEventListener("click", testAppleMusic);
    var clearAppleMusicButton = document.getElementById("clear-applemusic");
    if (clearAppleMusicButton) clearAppleMusicButton.addEventListener("click", async function () {
      if (!window.confirm("确定清除已保存的 Apple Music Cookie 并停用 gamdl 下载吗？")) return;
      var result = document.getElementById("applemusic-result");
      try {
        var resp = await fetch("/v1/settings/streaming/applemusic", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({clear: true})});
        var body = await resp.json();
        if (result) result.textContent = (resp.ok && body && body.ok) ? "已清除 Apple Music Cookie。" : "清除失败。";
        load(true);
      } catch (err) {
        if (result) result.textContent = "清除中断：" + err.message;
      }
    });
    var saveDownloadButton = document.getElementById("save-download");
    if (saveDownloadButton) saveDownloadButton.addEventListener("click", saveDownload);
    document.querySelectorAll("[data-order-move]").forEach(function (button) {
      button.addEventListener("click", function () {
        var parts = button.getAttribute("data-order-move").split(":");
        moveOrder(parseInt(parts[0], 10), parseInt(parts[1], 10));
      });
    });
    var checkCookies = document.getElementById("check-cookies");
    if (checkCookies) checkCookies.addEventListener("click", checkCookieLogins);
    document.querySelectorAll("[data-cookie-site]").forEach(function (button) {
      button.addEventListener("click", function () { saveCookie(button.getAttribute("data-cookie-site")); });
    });
    var run = document.getElementById("run-preflight");
    if (run) run.addEventListener("click", preflight);
  }
  function renderSettings() {
    var sections = [
      {id: "download", label: "下载源"},
      {id: "general", label: "目录与网络"},
      {id: "scrape", label: "元数据与 AI"},
      {id: "media", label: "媒体服务器"},
      {id: "logs", label: "系统与日志"}
    ];
    if (!sections.some(function (s) { return s.id === settingsTab; })) settingsTab = "download";
    var navHtml = '<nav class="settings-nav" role="tablist" aria-label="设置分类">' + sections.map(function (sec) {
      var activeSec = sec.id === settingsTab;
      return '<button type="button" data-subtab="settings:' + sec.id + '" aria-pressed="' + (activeSec ? "true" : "false") + '">' + sec.label + '</button>';
    }).join("") + '</nav>';
    var bodyHtml = "";
    if (settingsTab === "download") {
      bodyHtml = downloadSourcesSection();
    } else if (settingsTab === "general") {
      bodyHtml = libraryCard() + proxyCard() + qbtCard() + solverCard();
    } else if (settingsTab === "scrape") {
      bodyHtml = lyricsCard() + discogsCard() + aiCard();
    } else if (settingsTab === "media") {
      bodyHtml = serversCard();
    } else {
      bodyHtml = migrationCard();
      if (!logRows.length && !logEvents.length) {
        bodyHtml += '<article><h2>运行日志</h2><p class="meta">还没有运行记录。</p></article>';
      } else {
        logEvents.forEach(function (event) {
          bodyHtml += '<article><h2>' + escapeText(event.phase || "事件") + '</h2><p class="meta"><span class="pill">' + escapeText(event.at || "") + "</span> <span class=\"pill\">" + escapeText(event.task_id || "") + "</span></p><p>" + escapeText(event.message || "") + "</p></article>";
        });
        logRows.forEach(function (task) {
          bodyHtml += '<article><h2>' + escapeText(task.task_id || "") + '</h2><p class="meta"><span class="pill">' + escapeText(task.state || "") + '</span> <span class="pill">' + escapeText(task.command || "") + "</span></p><p>" + escapeText(task.message || "") + "</p></article>";
        });
      }
    }
    list.innerHTML = '<div class="settings-layout">' + navHtml + '<div class="settings-main">' + bodyHtml + '</div></div>';
    if (settingsTab === "download") bindDownloadSources();
    var saveProxyButton = document.getElementById("save-proxy");
    if (saveProxyButton) saveProxyButton.addEventListener("click", saveProxy);
    var testProxyButton = document.getElementById("test-proxy");
    if (testProxyButton) testProxyButton.addEventListener("click", testProxy);
    var saveAIButton = document.getElementById("save-ai");
    if (saveAIButton) saveAIButton.addEventListener("click", saveAI);
    var testAIButton = document.getElementById("test-ai");
    if (testAIButton) testAIButton.addEventListener("click", testAI);
    var saveQBTButton = document.getElementById("save-qbt");
    if (saveQBTButton) saveQBTButton.addEventListener("click", saveQBT);
    var testQBTButton = document.getElementById("test-qbt");
    if (testQBTButton) testQBTButton.addEventListener("click", testQBT);
    var saveSolverButton = document.getElementById("save-solver");
    if (saveSolverButton) saveSolverButton.addEventListener("click", saveSolver);
    var testSolverButton = document.getElementById("test-solver");
    if (testSolverButton) testSolverButton.addEventListener("click", testSolver);
    var saveLyricsButton = document.getElementById("save-lyrics");
    if (saveLyricsButton) saveLyricsButton.addEventListener("click", saveLyrics);
    var testLyricsButton = document.getElementById("test-lyrics");
    if (testLyricsButton) testLyricsButton.addEventListener("click", testLyrics);
    var saveDiscogsButton = document.getElementById("save-discogs");
    if (saveDiscogsButton) saveDiscogsButton.addEventListener("click", saveDiscogs);
    var testDiscogsButton = document.getElementById("test-discogs");
    if (testDiscogsButton) testDiscogsButton.addEventListener("click", testDiscogs);
    var saveLibraryButton = document.getElementById("save-library");
    if (saveLibraryButton) saveLibraryButton.addEventListener("click", saveLibrary);
    var rollbackMigrationButton = document.getElementById("rollback-migration");
    if (rollbackMigrationButton) rollbackMigrationButton.addEventListener("click", rollbackMigration);
    var savePlexButton = document.getElementById("save-plex");
    if (savePlexButton) savePlexButton.addEventListener("click", savePlex);
    var testPlexButton = document.getElementById("test-plex");
    if (testPlexButton) testPlexButton.addEventListener("click", testPlex);
    var saveNavidromeButton = document.getElementById("save-navidrome");
    if (saveNavidromeButton) saveNavidromeButton.addEventListener("click", saveNavidrome);
    var testNavidromeButton = document.getElementById("test-navidrome");
    if (testNavidromeButton) testNavidromeButton.addEventListener("click", testNavidrome);
    var unifyQbt = document.getElementById("unify-qbt-tags");
    if (unifyQbt) unifyQbt.addEventListener("click", unifyQbtTags);
    var roonConnect = document.getElementById("roon-connect");
    if (roonConnect) roonConnect.addEventListener("click", connectRoon);
    var roonDisconnect = document.getElementById("roon-disconnect");
    if (roonDisconnect) roonDisconnect.addEventListener("click", disconnectRoon);
    if (document.getElementById("roon-zones")) {
      refreshRoon();
      startRoonPolling();
    }
  }
  // bindPlaylists wires the playlist forms wherever they are rendered.
  function bindPlaylists() {
    var composer = document.getElementById("task-composer");
    if (composer) {
      composerOpen = composer.open;
      composer.addEventListener("toggle", function () {
        composerOpen = composer.open;
        var label = document.getElementById("composer-toggle-label");
        if (label) label.textContent = composerOpen ? "收起" : "展开";
      });
    }
    var savePlaylistButton = document.getElementById("save-playlist");
    var remoteInput = document.getElementById("remote-playlist-id");
    var remotePlatform = document.getElementById("remote-platform");
    if (remoteInput && remotePlatform) {
      remoteInput.addEventListener("input", function () {
        var v = remoteInput.value.toLowerCase();
        if (v.indexOf("music.163.com") >= 0 || v.indexOf("163cn.tv") >= 0) remotePlatform.value = "netease";
        else if (v.indexOf("y.qq.com") >= 0 || v.indexOf("qq.com") >= 0) remotePlatform.value = "qqmusic";
        else if (v.indexOf("spotify.com") >= 0) remotePlatform.value = "spotify";
        else if (v.indexOf("music.apple.com") >= 0) remotePlatform.value = "applemusic";
        else if (v.indexOf("youtube.com") >= 0 || v.indexOf("youtu.be") >= 0) remotePlatform.value = "youtube";
        else if (v.indexOf("kugou.com") >= 0) remotePlatform.value = "kugou";
        else if (v.indexOf("kuwo.cn") >= 0) remotePlatform.value = "kuwo";
        else if (v.indexOf("qishui") >= 0 || v.indexOf("douyin") >= 0) remotePlatform.value = "qishui";
        else if (v.indexOf("migu.cn") >= 0) remotePlatform.value = "migu";
      });
    }
    if (savePlaylistButton) savePlaylistButton.addEventListener("click", savePlaylist);
    var locatePlaylistButton = document.getElementById("locate-playlist");
    if (locatePlaylistButton) locatePlaylistButton.addEventListener("click", locatePlaylist);
    var fetchPlaylistButton = document.getElementById("fetch-playlist");
    if (fetchPlaylistButton) fetchPlaylistButton.addEventListener("click", fetchRemotePlaylist);
    var saveSubscriptionButton = document.getElementById("save-subscription");
    if (saveSubscriptionButton) saveSubscriptionButton.addEventListener("click", saveSubscription);
    var intakeOnceBtn = document.getElementById("intake-url-once");
    if (intakeOnceBtn) intakeOnceBtn.addEventListener("click", function () { submitIntakeURL(false); });
    var intakeSubBtn = document.getElementById("intake-url-sub");
    if (intakeSubBtn) intakeSubBtn.addEventListener("click", function () { submitIntakeURL(true); });
    var intakeArtistBtn = document.getElementById("intake-artist-search");
    if (intakeArtistBtn) intakeArtistBtn.addEventListener("click", searchIntakeArtist);
    var intakeAlbumBtn = document.getElementById("intake-album-submit");
    if (intakeAlbumBtn) intakeAlbumBtn.addEventListener("click", submitIntakeAlbum);
    document.querySelectorAll("[data-sub-check]").forEach(function (button) {
      button.addEventListener("click", function () { checkSubscription(button.getAttribute("data-sub-check")); });
    });
    document.querySelectorAll("[data-sub-pause]").forEach(function (button) {
      button.addEventListener("click", function () { pauseSubscription(button.getAttribute("data-sub-pause"), button.getAttribute("data-paused") !== "1"); });
    });
    document.querySelectorAll("[data-sub-delete]").forEach(function (button) {
      button.addEventListener("click", function () { deleteSubscription(button.getAttribute("data-sub-delete")); });
    });
    var enqueueHint = document.getElementById("playlist-enqueue");
    if (enqueueHint) enqueueHint.addEventListener("change", function () {
      var button = document.getElementById("fetch-playlist");
      if (button) button.textContent = enqueueHint.checked ? "拉取并创建入库任务" : "只拉取曲目名单";
    });
  }
  async function saveProxy() {
    if (loading) return;
    var field = document.getElementById("proxy-url");
    setBusy(true);
    setStatus("info", "正在保存并验证出站代理");
    try {
      var body = await postSetting("/v1/settings/proxy", {url: field ? field.value.trim() : ""});
      outboundProxy = body.proxy || null;
      renderSettings();
      if (!body.reachable && body.check) {
        setStatus("review", "代理已保存并切换，但连接检查失败：" + (body.check.error || "未知错误"));
      } else if (outboundProxy && outboundProxy.enabled) {
        setStatus("ok", "代理已保存并切换，外部连接探测成功。");
      } else {
        setStatus("ok", "出站代理已关闭。");
      }
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testProxy() {
    if (loading) return;
    var field = document.getElementById("proxy-url");
    var result = document.getElementById("proxy-test-result");
    setBusy(true);
    setStatus("info", "正在测试出站代理");
    try {
      var body = await postSetting("/v1/settings/proxy/test", {url: field ? field.value.trim() : ""});
      var text = body.message || "代理连接成功。";
      if (body.check && body.check.latency_ms != null) text += "耗时 " + body.check.latency_ms + " ms。";
      if (result) result.textContent = text;
      setStatus("ok", text);
    } catch (err) {
      var failed = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      if (result) result.textContent = failed;
      setStatus("fail", failed);
    } finally {
      setBusy(false);
    }
  }
  async function saveDownload() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var budgetBox = document.getElementById("download-token-budget");
      var body = await postSetting("/v1/settings/download", {streaming_enabled: document.getElementById("download-streaming").checked, streaming_order: streamingOrder, token_budget: budgetBox ? (parseInt(budgetBox.value, 10) || 0) : 0});
      downloadSettings.streaming_enabled = body.streaming_enabled;
      if (body.streaming_order && body.streaming_order.length) streamingOrder = body.streaming_order.slice();
      setStatus("ok", "已保存。");
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  function preserveUnsavedInputs(skipIds, fn) {
    var skip = {};
    (skipIds || []).forEach(function(id) { if (id) skip[id] = true; });
    var saved = {};
    var activeId = document.activeElement && document.activeElement.id ? document.activeElement.id : "";
    document.querySelectorAll("input[id], textarea[id], select[id]").forEach(function(el) {
      if (!el.id || skip[el.id]) return;
      saved[el.id] = el.type === "checkbox" || el.type === "radio" ? {checked: el.checked} : {value: el.value};
    });
    fn();
    Object.keys(saved).forEach(function(id) {
      var el = document.getElementById(id);
      if (!el) return;
      if ("checked" in saved[id]) el.checked = saved[id].checked;
      else el.value = saved[id].value;
    });
    if (activeId && !skip[activeId]) {
      var target = document.getElementById(activeId);
      if (target && typeof target.focus === "function") target.focus();
    }
  }
  async function saveCookie(site) {
    if (loading) return;
    var field = document.getElementById("cookie-" + site);
    setBusy(true);
    setStatus("info", "正在保存 " + site + " Cookie");
    try {
      var body = await postSetting("/v1/settings/cookies", {site: site, cookie_json: field ? field.value : ""});
      cookieSettings = Array.isArray(body.sites) ? body.sites : [];
      setStatus("ok", site + " Cookie 已保存。");
      preserveUnsavedInputs(["cookie-" + site], renderSettings);
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveAI() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/ai", {
        enabled: document.getElementById("ai-enabled").checked,
        base_url: document.getElementById("ai-base-url").value.trim(),
        model: document.getElementById("ai-model").value.trim(),
        api_key: document.getElementById("ai-key").value,
        timeout: parseInt(document.getElementById("ai-timeout").value, 10) || undefined,
        max_output_tokens: parseInt(document.getElementById("ai-max-tokens").value, 10) || undefined,
        temperature: parseFloat(document.getElementById("ai-temperature").value)
      });
      aiSettings = body.ai;
      setStatus("ok", "已保存。");
      preserveUnsavedInputs(["ai-key"], renderSettings);
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testAI() {
    if (loading) return;
    var result = document.getElementById("ai-test-result");
    setBusy(true);
    setStatus("info", "正在测试 AI 连接");
    try {
      var body = await postSetting("/v1/settings/ai/test", {});
      if (result) result.textContent = body.message || "AI 连接成功。";
      setStatus("ok", body.message || "AI 连接成功。");
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function unifyQbtTags() {
    var result = document.getElementById("qbt-test-result");
    try {
      var body = await postSetting("/v1/settings/qbittorrent/tags", {
        base_url: document.getElementById("qbt-base-url").value.trim(),
        username: document.getElementById("qbt-username").value.trim(),
        password: document.getElementById("qbt-password").value
      });
      if (result) result.textContent = body.note || "已统一旧标签。";
    } catch (err) {
      if (result) result.textContent = err.message;
    }
  }
  // Roon: the app is itself the extension. Registering can wait for a person
  // to click Enable inside Roon, so the page polls the status instead of
  // holding a request open.
  var roonTimer = null;
  var roonZones = [];
  function startRoonPolling() {
    stopRoonPolling();
    roonTimer = setInterval(function () {
      if (!document.getElementById("roon-zones")) { stopRoonPolling(); return; }
      refreshRoon();
    }, 3000);
  }
  function stopRoonPolling() {
    if (roonTimer) { clearInterval(roonTimer); roonTimer = null; }
  }
  async function refreshRoon() {
    try {
      var response = await fetch("/v1/roon/status", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (body) renderRoon(body);
    } catch (err) { /* the poll retries */ }
  }
  function roonStateLabel(state) {
    var names = {connected: "已连接", pending: "等待启用", connecting: "连接中", failed: "连接失败", disconnected: "未连接"};
    return names[state] || state || "未连接";
  }
  function renderRoon(status) {
    var state = document.getElementById("roon-result");
    if (state) {
      var parts = [roonStateLabel(status.state)];
      if (status.core_name) parts.push(status.core_name);
      if (status.note) parts.push(status.note);
      state.textContent = parts.join(" · ");
    }
    roonZones = status.zones || [];
    var host = document.getElementById("roon-zones");
    if (!host) return;
    if (!roonZones.length) {
      host.innerHTML = status.state === "connected" ? '<p class="meta">Roon 里没有可用的播放区。</p>' : "";
      return;
    }
    host.innerHTML = roonZones.map(function (zone) {
      var playing = zone.now_playing || {};
      var line1 = (playing.three_line && playing.three_line.line1) || (playing.two_line && playing.two_line.line1) || "";
      var line2 = (playing.two_line && playing.two_line.line2) || "";
      var line3 = (playing.three_line && playing.three_line.line3) || "";
      var volume = null, outputID = "";
      (zone.outputs || []).forEach(function (output) {
        if (!volume && output.volume && output.volume.max > 0) { volume = output.volume; outputID = output.output_id; }
      });
      var volumeHTML = "";
      if (volume) {
        var percent = Math.round((volume.value - volume.min) * 100 / Math.max(1, volume.max - volume.min));
        volumeHTML = '<label class="meta">音量 ' + escapeText(String(percent)) + '%<input type="range" min="0" max="100" value="' + percent + '" data-roon-volume="' + escapeText(zone.zone_id) + '" data-roon-output="' + escapeText(outputID) + '"></label>';
      }
      return '<div class="roon-zone"><p><strong>' + escapeText(zone.display_name) + '</strong> <span class="meta">' + escapeText(zone.state || "") + '</span></p>' +
        '<p class="meta">' + escapeText([line1, line2, line3].filter(Boolean).join(" · ")) + '</p>' +
        '<p><button type="button" data-roon-control="previous" data-roon-zone="' + escapeText(zone.zone_id) + '">上一首</button> ' +
        '<button type="button" data-roon-control="playpause" data-roon-zone="' + escapeText(zone.zone_id) + '">播放/暂停</button> ' +
        '<button type="button" data-roon-control="next" data-roon-zone="' + escapeText(zone.zone_id) + '">下一首</button></p>' +
        volumeHTML + '</div>';
    }).join("");
    host.querySelectorAll("[data-roon-control]").forEach(function (button) {
      button.addEventListener("click", function () {
        roonControl(button.getAttribute("data-roon-zone"), button.getAttribute("data-roon-control"), 0, "");
      });
    });
    host.querySelectorAll("[data-roon-volume]").forEach(function (slider) {
      slider.addEventListener("change", function () {
        roonControl(slider.getAttribute("data-roon-volume"), "volume", parseInt(slider.value, 10) || 0, slider.getAttribute("data-roon-output"));
      });
    });
  }
  async function connectRoon() {
    var result = document.getElementById("roon-result");
    if (result) result.textContent = "正在连接 Roon…";
    try {
      var response = await fetch("/v1/roon/connect", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({
        host: document.getElementById("roon-host").value.trim(),
        port: parseInt(document.getElementById("roon-port").value, 10) || 9330
      })});
      var body = await response.json();
      renderRoon(body);
      startRoonPolling();
    } catch (err) {
      if (result) result.textContent = err.message;
    }
  }
  async function disconnectRoon() {
    try {
      var response = await fetch("/v1/roon/disconnect", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
      var body = await response.json();
      renderRoon(body);
      stopRoonPolling();
    } catch (err) { /* nothing to undo */ }
  }
  async function roonControl(zoneID, control, value, outputID) {
    var result = document.getElementById("roon-result");
    try {
      var response = await fetch("/v1/roon/control", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({
        zone_id: zoneID, output_id: outputID, control: control, value: value
      })});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "控制没有生效";
        return;
      }
      // The zone state arrives as a subscription push; refresh as well so the
      // line under the buttons is right immediately.
      setTimeout(refreshRoon, 400);
    } catch (err) {
      if (result) result.textContent = err.message;
    }
  }
  async function saveQBT() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/qbittorrent", {
        base_url: document.getElementById("qbt-base-url").value.trim(),
        username: document.getElementById("qbt-username").value.trim(),
        password: document.getElementById("qbt-password").value,
        category: document.getElementById("qbt-category").value.trim(),
        tags: document.getElementById("qbt-tags").value.trim()
      });
      qbtSettings = body.qbittorrent;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testQBT() {
    if (loading) return;
    var resultBox = document.getElementById("qbt-test-result");
    setBusy(true);
    setStatus("info", "正在测试 qBittorrent 连接");
    try {
      var body = await postSetting("/v1/settings/qbittorrent/test", {});
      var info = body.qbittorrent || {};
      var text = body.message || "qBittorrent 连接成功。";
      if (info.version) text += "版本 " + info.version + "，";
      if (info.torrent_count != null) text += "种子 " + info.torrent_count + " 个。";
      if (resultBox) resultBox.textContent = text;
      setStatus("ok", text);
    } catch (err) {
      if (resultBox) resultBox.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveSolver() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/solver", {
        managed: document.getElementById("solver-managed").checked,
        enabled: document.getElementById("solver-enabled").checked,
        base_url: document.getElementById("solver-base-url").value.trim(),
        timeout: parseInt(document.getElementById("solver-timeout").value, 10) || undefined,
        executable: document.getElementById("solver-executable").value.trim(),
        auto_start: document.getElementById("solver-auto-start").checked
      });
      solverSettings = body.solver;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testSolver() {
    if (loading) return;
    var result = document.getElementById("solver-test-result");
    setBusy(true);
    setStatus("info", "正在测试 FlareSolverr 连接");
    try {
      var body = await postSetting("/v1/settings/solver/test", {});
      var text = body.message || "FlareSolverr 连接成功。";
      if (body.sessions != null) text += "会话 " + body.sessions + " 个。";
      if (body.version) text += "版本 " + body.version + "。";
      if (result) result.textContent = text;
      setStatus("ok", text);
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveLyrics() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/lyrics", {
        base_url: document.getElementById("lyrics-base-url").value.trim(),
        lyrics_path: document.getElementById("lyrics-path").value.trim(),
        candidates_path: document.getElementById("lyrics-candidates-path").value.trim(),
        cover_path: document.getElementById("lyrics-cover-path").value.trim(),
        write_mode: document.getElementById("lyrics-write-mode").value,
        auth_header: document.getElementById("lyrics-auth-header").value.trim(),
        authorization: document.getElementById("lyrics-auth").value
      });
      lyricsSettings = body.lyrics;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testLyrics() {
    if (loading) return;
    var result = document.getElementById("lyrics-test-result");
    setBusy(true);
    setStatus("info", "正在测试歌词服务连接");
    try {
      var body = await postSetting("/v1/settings/lyrics/test", {});
      var text = body.message || "歌词服务连接成功。";
      if (body.valid != null) text += "可用候选 " + body.valid + " 条。";
      if (result) result.textContent = text;
      setStatus("ok", text);
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveDiscogs() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/discogs", {token: document.getElementById("discogs-token").value});
      discogsSettings = body.discogs;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testDiscogs() {
    if (loading) return;
    var result = document.getElementById("discogs-test-result");
    setBusy(true);
    setStatus("info", "正在测试 Discogs 连接");
    try {
      var body = await postSetting("/v1/settings/discogs/test", {});
      if (result) result.textContent = body.message || "Discogs Token 可用。";
      setStatus("ok", body.message || "Discogs Token 可用。");
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveLibrary() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/library", {
        library_dir: document.getElementById("library-dir").value.trim(),
        work_dir: document.getElementById("library-work-dir").value.trim(),
        catalog_base_url: document.getElementById("library-catalog-url").value.trim()
      });
      librarySettings = body.library;
      catalogAllowedBase = (body.library && body.library.effective_catalog_base_url) || "";
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function savePlex() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/servers/plex", {
        enabled: document.getElementById("plex-enabled").checked,
        url: document.getElementById("plex-url").value.trim(),
        section_id: document.getElementById("plex-section-id").value.trim(),
        token: document.getElementById("plex-token").value
      });
      serverSettings = body.servers;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testPlex() {
    if (loading) return;
    var result = document.getElementById("plex-test-result");
    var sectionsBox = document.getElementById("plex-sections");
    setBusy(true);
    setStatus("info", "正在测试 Plex 连接");
    try {
      var body = await postSetting("/v1/settings/servers/plex/test", {});
      var text = body.message || "Plex 连接成功。";
      if (result) result.textContent = text + "共 " + (body.count || 0) + " 个音乐库。";
      if (sectionsBox) {
        sectionsBox.innerHTML = (body.sections || []).map(function (section) {
          return '<button type="button" data-plex-section="' + escapeText(section.id) + '">' + escapeText(section.name + "（" + section.id + "）") + "</button> ";
        }).join("");
        sectionsBox.querySelectorAll("[data-plex-section]").forEach(function (button) {
          button.addEventListener("click", function () {
            document.getElementById("plex-section-id").value = button.getAttribute("data-plex-section");
          });
        });
      }
      setStatus("ok", text);
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function saveNavidrome() {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在保存");
    try {
      var body = await postSetting("/v1/settings/servers/navidrome", {
        enabled: document.getElementById("navidrome-enabled").checked,
        url: document.getElementById("navidrome-url").value.trim(),
        username: document.getElementById("navidrome-username").value.trim(),
        password: document.getElementById("navidrome-password").value
      });
      serverSettings = body.servers;
      setStatus("ok", "已保存。");
      renderSettings();
    } catch (err) {
      setStatus("fail", "保存失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function testNavidrome() {
    if (loading) return;
    var result = document.getElementById("navidrome-test-result");
    setBusy(true);
    setStatus("info", "正在测试 Navidrome 连接");
    try {
      var body = await postSetting("/v1/settings/servers/navidrome/test", {});
      if (result) result.textContent = body.message || "Navidrome 连接成功。";
      setStatus("ok", body.message || "Navidrome 连接成功。");
    } catch (err) {
      if (result) result.textContent = "测试失败。" + (err && err.message ? "（" + err.message + "）" : "");
      setStatus("fail", "测试失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function savePlaylist() {
    if (loading) return;
    var fileInput = document.getElementById("playlist-file");
    var name = document.getElementById("playlist-name").value.trim();
    var content = document.getElementById("playlist-content").value;
    setBusy(true);
    setStatus("info", "正在保存歌单");
    try {
      var response;
      if (fileInput && fileInput.files && fileInput.files.length) {
        var form = new FormData();
        form.append("file", fileInput.files[0]);
        if (name) form.append("name", name);
        form.append("text_order", document.getElementById("playlist-order").value);
        response = await fetch("/v1/playlists", {method: "POST", body: form});
      } else if (content.trim()) {
        response = await fetch("/v1/playlists", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({content: content, name: name, text_order: document.getElementById("playlist-order").value})});
      } else {
        setStatus("fail", "先上传歌单文件或粘贴歌单内容。");
        return;
      }
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", "保存失败。" + (body && (body.error || body.code) ? "（" + (body.error || body.code) + "）" : ""));
        return;
      }
      await reloadThen("ok", "歌单已保存：" + (body.playlist.name || body.playlist.id) + "，" + body.playlist.track_count + " 首。");
    } catch (err) {
      setStatus("fail", "保存中断。");
    } finally {
      setBusy(false);
    }
  }
  async function locatePlaylist() {
    if (loading) return;
    var text = document.getElementById("playlist-link").value.trim();
    if (!text) { setStatus("fail", "先粘贴歌单链接或 ID。"); return; }
    setBusy(true);
    setStatus("info", "正在识别链接");
    try {
      var body = await postSetting("/v1/playlists/locate", {text: text, platform: "auto"});
      var lines = (body.playlists || []).map(function (row) {
        return (row.name || row.platform) + (row.playlist_id ? " · " + row.playlist_id : "") + " · " + (row.note || "");
      });
      var result = document.getElementById("playlist-locate-result");
      if (result) result.textContent = lines.join("；") || body.note || "";
      setStatus("ok", body.note || "已识别。");
    } catch (err) {
      setStatus("fail", "识别失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function fetchRemotePlaylist() {
    if (loading) return;
    var id = document.getElementById("remote-playlist-id").value.trim();
    if (!id) { setStatus("fail", "先填写歌单 ID。"); return; }
    setBusy(true);
    var startedAt = Date.now();
    setStatus("info", "正在读取公开歌单…");
    var ticker = setInterval(function () {
      setStatus("info", "正在读取公开歌单，已 " + Math.round((Date.now() - startedAt) / 1000) + " 秒（四千首的名单通常要 10–20 秒）…");
    }, 1000);
    try {
      var enqueue = document.getElementById("playlist-enqueue");
      var autoSub = document.getElementById("playlist-auto-subscribe");
      var modeBox = document.getElementById("playlist-mode");
      var mode = modeBox ? modeBox.value : "all";
      var payload = {platform: document.getElementById("remote-platform").value, playlist_id: id, save: true, subscribe: autoSub ? !!autoSub.checked : true, enqueue: !!(enqueue && enqueue.checked), mode: mode};
      var base = document.getElementById("remote-base");
      if (base && base.value.trim()) payload.base_url = base.value.trim();
      var body = await postSetting("/v1/playlists/fetch", payload);
      var result = document.getElementById("playlist-fetch-result");
      if (result) result.textContent = body.note || "";
      // A job that is created parks in 待核对, which the queue view does not
      // list; switching to tasks is what makes the result visible.
      if (body.job_id && mode === "pick") {
        await reloadThen("ok", (body.note || "") + " 下面是曲目，勾选后点「入库选中」；库里已有的会标出来。");
        try {
          await showPlaylistTracks(body.job_id);
        } catch (trackErr) {
          setStatus("review", "歌单已保存并创建任务，但曲目列表读取失败。" + (trackErr && trackErr.message ? "（" + trackErr.message + "）" : ""));
        }
        return;
      }
      if (body.job_id) view = "tasks";
      await reloadThen("ok", body.note || "已读取曲目名单。");
    } catch (err) {
      setStatus("fail", "没有读到歌单。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      clearInterval(ticker);
      setBusy(false);
    }
  }
  // A playlist is a list; the album is the unit the pipeline works in, so the
  // server groups the selection by album and skips what the library has.
  function playlistNeedsWork(row) {
    return typeof row.album_completion_needed === "boolean" ? row.album_completion_needed : !row.present;
  }
  async function showPlaylistTracks(jobID) {
    var box = document.getElementById("playlist-pick");
    if (!box) return;
    var response = await fetch("/v1/playlists/tracks?job=" + encodeURIComponent(jobID), {headers: {Accept: "application/json"}});
    var body = await response.json();
    if (!response.ok || !body || !body.ok) {
      box.innerHTML = '<p class="meta">读不到曲目名单：' + escapeText((body && (body.error || body.code)) || "") + "</p>";
      return;
    }
    var rows = body.tracks || [];
    var present = rows.filter(function (row) { return row.present; }).length;
    var needsWork = rows.filter(playlistNeedsWork).length;
    var missingAlbums = rows.filter(function (row) { return row.present && row.album_completion_needed && !row.album_present; }).length;
    var incompleteAlbums = rows.filter(function (row) { return row.present && row.album_incomplete; }).length;
    var verification = body.verification === "file_stat" ? "精确磁盘校验" : "曲库索引快照";
    var completionUnknown = rows.filter(function (row) { return row.present && row.album_completion_unknown; }).length;
    var html = '<p class="meta">' + escapeText(body.name || "") + "：共 " + rows.length + " 首，曲目已在库 " + present + " 首；核对方式 " + verification + "；按目标专辑补全仍需处理 " + needsWork + " 首" +
      (missingAlbums || incompleteAlbums ? "（目标专辑缺失 " + missingAlbums + "，目标专辑缺轨 " + incompleteAlbums + "）" : "") +
      (completionUnknown ? "；另有 " + completionUnknown + " 首专辑总轨数待后台目录核验，不计为缺轨" : "") + "。" +
      (rows.length > 500 ? " 列表只列出前 500 首，整张入库请用「全部入库」。" : "") + "</p>" +
      '<p><button type="button" id="pick-all">全选</button> <button type="button" id="pick-none">全不选</button> <button type="button" id="pick-apply" class="primary">入库选中</button></p>' +
      '<div class="pick-list">';
    rows.slice(0, 500).forEach(function (row) {
      var needs = playlistNeedsWork(row);
      var state = "";
      if (row.present && row.album_incomplete) state = ' <span class="meta">曲目已有，目标专辑缺轨</span>';
      else if (row.present && needs && !row.album_present) state = ' <span class="meta">曲目已有，目标专辑待补全</span>';
      else if (row.present) state = ' <span class="meta">已有</span>';
      else state = ' <span class="meta">待入库</span>';
      html += '<label class="pick-row"><input type="checkbox" data-pick="' + row.index + '"' + (needs ? " checked" : "") + "> " +
        escapeText(row.artist || "") + " - " + escapeText(row.title || "") +
        (row.album ? ' <span class="meta">' + escapeText(row.album) + "</span>" : "") +
        state + "</label>";
    });
    box.innerHTML = html + "</div>";
    var setAll = function (checked) { box.querySelectorAll("input[data-pick]").forEach(function (input) { input.checked = checked; }); };
    var all = document.getElementById("pick-all");
    if (all) all.addEventListener("click", function () { setAll(true); });
    var none = document.getElementById("pick-none");
    if (none) none.addEventListener("click", function () { setAll(false); });
    var apply = document.getElementById("pick-apply");
    if (apply) apply.addEventListener("click", async function () {
      var indices = [];
      box.querySelectorAll("input[data-pick]:checked").forEach(function (input) { indices.push(parseInt(input.getAttribute("data-pick"), 10)); });
      if (!indices.length) { setStatus("fail", "先勾选要入库的曲目。"); return; }
      var albumBox = document.getElementById("playlist-album");
      apply.disabled = true;
      try {
        var response = await fetch("/v1/playlists/enqueue", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({job_id: jobID, indices: indices, album_completion: !!(albumBox && albumBox.checked)})});
        var result = await response.json();
        if (!response.ok || !result || !result.ok) {
          setStatus("fail", "入库没有开始。" + ((result && (result.error || result.code)) || ""));
          apply.disabled = false;
          return;
        }
        box.innerHTML = "";
        view = "tasks";
        await reloadThen("ok", result.note || "已开始入库。");
      } catch (err) {
        setStatus("fail", err.message);
        apply.disabled = false;
      }
    });
  }
  async function submitIntakeURL(subscribe) {
    if (loading) return;
    var urlInput = document.getElementById("intake-url");
    var resEl = document.getElementById("intake-url-result");
    var raw = urlInput ? urlInput.value.trim() : "";
    if (!raw) { setStatus("fail", "请先粘贴音乐平台链接。"); return; }
    var hours = parseInt((document.getElementById("intake-hours") || {}).value, 10) || 6;
    var scopeEl = document.getElementById("intake-scope");
    var completeAlbum = !!(scopeEl && scopeEl.value === "album");
    setBusy(true);
    if (resEl) resEl.textContent = "正在解析链接并提交入库...";
    try {
      var body = await postSetting("/v1/intake/url", {url: raw, subscribe: !!subscribe, interval_hours: hours, complete_album: completeAlbum});
      var msg = body.subscribed ? ("已订阅：" + (body.name || body.playlist_id) + "（" + (body.tracks || 0) + " 首）") : ("已入队：" + (body.album || body.name || body.title || raw) + "（" + (body.queued || 1) + " 项）");
      if (resEl) resEl.textContent = msg;
      await reloadThen("ok", msg);
    } catch (err) {
      var errMsg = (err && err.message) ? err.message : "解析或入库失败";
      if (resEl) resEl.textContent = errMsg;
      setStatus("fail", errMsg);
    } finally {
      setBusy(false);
    }
  }
  async function searchIntakeArtist() {
    if (loading) return;
    var qEl = document.getElementById("intake-artist-q");
    var box = document.getElementById("intake-artist-results");
    var q = qEl ? qEl.value.trim() : "";
    if (!q) { setStatus("fail", "请输入歌手名称。"); return; }
    setBusy(true);
    if (box) box.innerHTML = '<div class="inline-empty">正在查询 MusicBrainz...</div>';
    try {
      var body = await postSetting("/v1/intake/artist/search", {query: q});
      var list = body.artists || [];
      if (!list.length) {
        if (box) box.innerHTML = '<div class="inline-empty">未找到匹配歌手。</div>';
      } else if (box) {
        box.innerHTML = list.map(function (a) {
          var meta = [a.country, a.disambiguation].filter(Boolean).join(" · ");
          return '<div class="saved-playlist"><div><strong>' + escapeText(a.name) + '</strong><span>' + escapeText(meta || "MusicBrainz 歌手") + '</span></div><div class="inline-actions"><button type="button" data-mb-once="' + escapeText(a.mbid) + '" data-mb-name="' + escapeText(a.name) + '">单次入库</button><button type="button" class="primary" data-mb-sub="' + escapeText(a.mbid) + '" data-mb-name="' + escapeText(a.name) + '">周期订阅</button></div></div>';
        }).join("");
        box.querySelectorAll("[data-mb-once]").forEach(function (btn) {
          btn.addEventListener("click", function () { applyIntakeArtist(btn.getAttribute("data-mb-once"), btn.getAttribute("data-mb-name"), false); });
        });
        box.querySelectorAll("[data-mb-sub]").forEach(function (btn) {
          btn.addEventListener("click", function () { applyIntakeArtist(btn.getAttribute("data-mb-sub"), btn.getAttribute("data-mb-name"), true); });
        });
      }
    } catch (err) {
      if (box) box.innerHTML = '<div class="inline-empty">查询失败：' + escapeText(err && err.message ? err.message : "网络错误") + '</div>';
    } finally {
      setBusy(false);
    }
  }
  async function applyIntakeArtist(mbid, name, subscribe) {
    if (loading || !mbid) return;
    setBusy(true);
    setStatus("info", "正在拉取 " + name + " 的正规专辑/EP 目录...");
    try {
      var body = await postSetting("/v1/intake/artist/apply", {mbid: mbid, name: name, subscribe: !!subscribe, interval_hours: 24});
      var msg = (subscribe ? "已订阅歌手 " : "已单次入库歌手 ") + name + "：共 " + (body.releases || 0) + " 张正规专辑/EP，已入队 " + (body.queued || 0) + " 张。";
      await reloadThen("ok", msg);
    } catch (err) {
      setStatus("fail", "歌手入库失败：" + (err && err.message ? err.message : "未知错误"));
    } finally {
      setBusy(false);
    }
  }
  async function submitIntakeAlbum() {
    if (loading) return;
    var artist = (document.getElementById("intake-album-artist") || {}).value || "";
    var album = (document.getElementById("intake-album-name") || {}).value || "";
    var year = (document.getElementById("intake-album-year") || {}).value || "";
    var resEl = document.getElementById("intake-album-result");
    if (!artist.trim() || !album.trim()) { setStatus("fail", "请填写歌手名和专辑名。"); return; }
    setBusy(true);
    try {
      var body = await postSetting("/v1/intake/album", {artist: artist.trim(), album: album.trim(), year: year.trim()});
      var msg = "已入队整张专辑：" + body.artist + " - " + body.album;
      if (resEl) resEl.textContent = msg;
      await reloadThen("ok", msg);
    } catch (err) {
      var errMsg = err && err.message ? err.message : "专辑入库失败";
      if (resEl) resEl.textContent = errMsg;
      setStatus("fail", errMsg);
    } finally {
      setBusy(false);
    }
  }
  async function saveSubscription() {
    if (loading) return;
    var playlistID = document.getElementById("subscription-playlist").value;
    if (!playlistID) { setStatus("fail", "请先选择一个已存歌单（订阅歌手请在上方输入歌手名搜索匹配）。"); return; }
    setBusy(true);
    try {
      await postSetting("/v1/subscriptions", {playlist_id: playlistID, interval_hours: parseInt(document.getElementById("subscription-hours").value, 10) || 6, include_existing: document.getElementById("subscription-existing").checked});
      await reloadThen("ok", "已订阅，下一轮调度将自动检查。");
    } catch (err) {
      setStatus("fail", "订阅失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function checkSubscription(playlistID) {
    if (loading || !playlistID) return;
    setBusy(true);
    setStatus("info", "正在检查订阅");
    try {
      var body = await postSetting("/v1/subscriptions/check", {playlist_id: playlistID});
      await reloadThen("ok", body.message || "检查完成。");
    } catch (err) {
      setStatus("fail", "检查失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function pauseSubscription(playlistID, paused) {
    if (loading || !playlistID) return;
    setBusy(true);
    try {
      await postSetting("/v1/subscriptions/pause", {playlist_id: playlistID, paused: paused});
      await reloadThen("ok", paused ? "已暂停订阅。" : "已恢复订阅。");
    } catch (err) {
      setStatus("fail", "操作失败。");
    } finally {
      setBusy(false);
    }
  }
  async function deleteSubscription(playlistID) {
    if (loading || !playlistID) return;
    setBusy(true);
    try {
      await postSetting("/v1/subscriptions/delete", {playlist_id: playlistID});
      await reloadThen("ok", "已删除订阅。");
    } catch (err) {
      setStatus("fail", "删除失败。");
    } finally {
      setBusy(false);
    }
  }
  async function preflight() {
    if (loading) return;
    var cookie = document.getElementById("preflight-cookie").value;
    setBusy(true);
    setStatus("info", "正在检查登录");
    try {
      var response = await fetch("/v1/sites/preflight", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({site: document.getElementById("preflight-site").value, cookie: cookie, synthetic: false})});
      var body = await response.json();
      var result = document.getElementById("preflight-result");
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = "检查失败。" + (body && body.code ? "（" + body.code + "）" : "");
        setStatus("fail", "检查失败。" + (body && body.code ? "（" + body.code + "）" : ""));
        return;
      }
      var text = body.site + "：" + body.status + "，登录" + (body.authenticated ? "成功" : "失败");
      if (body.token_balance != null) text += "，余额 " + body.token_balance;
      if (body.reason) text += "，" + body.reason;
      if (result) result.textContent = text;
      setStatus(body.authenticated ? "ok" : "review", text + "。");
    } catch (err) {
      setStatus("fail", "检查中断。");
    } finally {
      setBusy(false);
    }
  }
  var libraryRunTimer = 0;
  function libraryByteCount(bytes) {
    var value = Number(bytes || 0);
    if (value >= 1073741824) return (value / 1073741824).toFixed(2) + " GiB";
    if (value >= 1048576) return (value / 1048576).toFixed(1) + " MiB";
    return Math.round(value / 1024) + " KiB";
  }
  function libraryAutomationSummary(report, running) {
    report = report || {};
    var phaseNames = {queued:"排队", reindex:"索引", scrape:"刮削", dedupe:"去重", library_workflows:"升级与补专", done:"完成"};
    var text = running ? ("正在运行 · " + (phaseNames[report.phase] || report.phase || "处理中")) : (report.cancelled ? "上次已停止" : (report.finished ? ("上次完成 · " + report.finished) : "尚未运行"));
    if (report.last_progress) text += " · 最近进度 " + report.last_progress;
    if (!running && report.retry_after_sec) text += " · 约 " + Math.ceil(report.retry_after_sec / 60) + " 分钟后自动继续";
    if (report.current) text += " · " + report.current;
    if (report.phase === "reindex") text += " · 已检查 " + (report.index_checked || 0) + " 项";
    if (report.scan_total) text += " · 扫描 " + (report.scan_checked || 0) + "/" + report.scan_total;
    if (report.scrape_candidates) text += " · 标签 " + (report.scrape_processed || 0) + "/" + report.scrape_candidates;
    if (report.artwork_candidates) text += " · 歌词封面 " + (report.artwork_processed || 0) + "/" + report.artwork_candidates;
    if (report.duplicate_candidates) text += " · 去重 " + (report.duplicate_checked || 0) + "/" + report.duplicate_candidates;
    text += " · 写入 " + (report.scrape_written || 0) + " · 跳过 " + ((report.scrape_skipped || 0) + (report.artwork_skipped || 0)) + " · 失败 " + ((report.scrape_failed || 0) + (report.artwork_failed || 0)) + " · 去重 " + (report.deduplicated || 0) + " · 升级 " + (report.upgrade_jobs || 0) + " · 补专 " + (report.expand_jobs || 0);
    if (report.cache_limit_bytes) text += " · SSD 缓存 " + libraryByteCount(report.cache_used_bytes) + "/" + libraryByteCount(report.cache_limit_bytes) + (report.cache_over_limit ? "（已达上限，新写入暂停）" : "");
    if (report.note) text += " · " + report.note;
    if (report.blocked_by) text += " · 已暂停：" + report.blocked_by + (report.blocked_reason ? "，" + report.blocked_reason : "");
    if (report.errors && report.errors.length) text += " · " + report.errors.slice(-2).join(" | ");
    return text;
  }
  var libraryRunFailCount = 0;
  function scheduleLibraryRunRefresh(running) {
    clearTimeout(libraryRunTimer);
    var statusBox = document.getElementById("auto-maintenance-status");
    var runBadge = document.querySelector(".automation-card .run-state");
    document.querySelectorAll("#run-auto-maintenance, #run-library-upgrade-now, #run-library-expand-now, #run-library-scrape-now").forEach(function (button) { button.disabled = !!running; });
    var stop = document.getElementById("stop-auto-maintenance");
    if (stop) stop.disabled = !running;
    if (!statusBox) return;
    libraryRunTimer = setTimeout(async function () {
      if (view !== "library") return;
      try {
        var response = await fetch("/v1/library/automation", {headers:{Accept:"application/json"}});
        var body = await response.json();
        if (!response.ok || !body || !body.ok) throw new Error("status");
        libraryRunFailCount = 0;
        libraryAutomation = body;
        statusBox.textContent = libraryAutomationSummary(body.report || {}, !!body.running);
        statusBox.classList.toggle("running", !!body.running);
        if (runBadge) {
          runBadge.textContent = body.running ? "运行中" : "空闲";
          runBadge.classList.toggle("running", !!body.running);
        }
        scheduleLibraryRunRefresh(!!body.running);
      } catch (err) {
        if (view !== "library") return;
        libraryRunFailCount = Math.min(libraryRunFailCount + 1, 5);
        var backoff = Math.min(60000, 5000 * Math.pow(2, libraryRunFailCount - 1));
        libraryRunTimer = setTimeout(function () {
          if (view === "library") scheduleLibraryRunRefresh(!!running);
        }, backoff);
      }
    }, running ? 3000 : 10000);
  }
  function renderLibrary() {
    var auto = libraryAutomation && libraryAutomation.settings ? libraryAutomation.settings : {enabled:true, scrape:true, dedupe:true, upgrade:true, expand:true, interval_hours:6};
    var autoReport = libraryAutomation && libraryAutomation.report ? libraryAutomation.report : {};
    var autoRunning = !!(libraryAutomation && libraryAutomation.running);
    var autoText = libraryAutomationSummary(autoReport, autoRunning);
    if (libraryTab !== "maintain" && libraryTab !== "tools") libraryTab = "maintain";
    var planHtml = '<section class="maintenance-plan automation-card"><div class="section-heading"><div><h2>曲库维护计划</h2><p class="section-copy">未变化文件直接复用索引，后台单通道低并发节流执行。</p></div>' +
      '<div class="inline-actions"><span class="run-state ' + (autoRunning ? "running" : "") + '">' + (autoRunning ? "运行中" : "空闲") + '</span>' +
      '<button type="button" id="run-auto-maintenance" class="primary"' + (autoRunning ? " disabled" : "") + '>全部运行</button>' +
      '<button type="button" id="stop-auto-maintenance" class="quiet"' + (!autoRunning ? " disabled" : "") + '>停止</button></div></div>' +
      '<div class="maintenance-status ' + (autoRunning ? "running" : "") + '" id="auto-maintenance-status" role="status" aria-live="polite">' + escapeText(autoText) + '</div>' +
      '<div class="plan-grid">' +
      '<div class="plan-item"><div><div class="plan-item-head"><label><input type="checkbox" id="auto-maintenance-scrape"' + (auto.scrape ? " checked" : "") + '> 刮削补齐</label></div><span class="plan-stat">已写 ' + displayNumber(autoReport.scrape_written || 0) + ' · 封面歌词 ' + displayNumber(autoReport.artwork_written || 0) + '</span></div>' +
      '<button type="button"' + (autoRunning ? " disabled" : "") + ' id="run-library-scrape-now">一键全库刮削（标签·歌手·专辑·封面·歌词）</button></div>' +
      '<div class="plan-item"><div><div class="plan-item-head"><label><input type="checkbox" id="auto-maintenance-dedupe"' + (auto.dedupe ? " checked" : "") + '> 最佳音质去重</label></div><span class="plan-stat">已合并 ' + displayNumber(autoReport.deduplicated || 0) + ' 组</span></div>' +
      '<button type="button" data-go-libtool="tools">查看重复组</button></div>' +
      '<div class="plan-item"><div><div class="plan-item-head"><label><input type="checkbox" id="auto-maintenance-upgrade"' + (auto.upgrade ? " checked" : "") + '> 音质升级</label></div>' +
      '<label class="meta" style="margin:4px 0 0"><input type="checkbox" id="auto-maintenance-upgrade-hires"' + (auto.upgrade_hires !== false ? " checked" : "") + '> 16-bit 追升 Hi-Res</label>' +
      '<span class="plan-stat">已排升级 ' + displayNumber(autoReport.upgrade_jobs || 0) + ' 项</span></div>' +
      '<button type="button" id="run-library-upgrade-now"' + (autoRunning ? " disabled" : "") + '>立即升级音质</button></div>' +
      '<div class="plan-item"><div><div class="plan-item-head"><label><input type="checkbox" id="auto-maintenance-expand"' + (auto.expand ? " checked" : "") + '> 补全专辑</label></div><span class="plan-stat">已排补专 ' + displayNumber(autoReport.expand_jobs || 0) + ' 张</span></div>' +
      '<button type="button" id="run-library-expand-now"' + (autoRunning ? " disabled" : "") + '>立即补全专辑</button></div>' +
      '</div>' +
      '<div class="plan-foot"><div class="option-grid" style="margin:0"><label><input type="checkbox" id="auto-maintenance-enabled"' + (auto.enabled ? " checked" : "") + '> 开启定时维护</label><label>间隔（小时）<input type="text" id="auto-maintenance-hours" value="' + escapeText(auto.interval_hours || 6) + '"></label></div>' +
      '<button type="button" id="save-auto-maintenance">保存维护计划</button></div>' +
      '<p id="auto-maintenance-result" class="meta"></p></section>';

    var duplicateHtml = "";
    if (duplicateRows.length) {
      duplicateRows.forEach(function (group) {
        duplicateHtml += '<p>' + escapeText((group.artists || []).join("、") + " / " + (group.album || "")) + " · " + escapeText(group.state || "") + " · " + escapeText(group.reason || "") +
          (group.state === "ready" ? ' <button type="button" data-merge="' + escapeText(group.group_id) + '">合并重复项</button>' : "") + "</p>";
      });
    } else {
      duplicateHtml = '<p class="meta">尚未扫描，或没有可合并的重复项。</p>';
    }

    var tabs = subTabsBar("library", [
      {id: "maintain", label: "维护计划与文件"},
      {id: "tools", label: "低频整理工具"}
    ], libraryTab);

    var bodyHtml = "";
    if (libraryTab === "maintain") {
      var filesCard = '<article><div class="section-heading"><div><h2>曲库文件浏览</h2><p class="section-copy">按页勾选或全选曲库，定向执行补缺、音质升级或扩成整专。</p></div>' +
        '<div class="inline-actions"><button type="button" id="reindex-library">重新索引</button><button type="button" id="list-gaps">查看缺轨</button></div></div>' +
        '<div class="selection-toolbar"><div class="action-row compact"><button type="button" id="library-select-page">选择本页</button><button type="button" id="library-select-all">全选全部</button><button type="button" id="library-clear-selection" class="quiet">清空</button></div><span id="library-selection-label" class="selection-count">已选 0 首</span></div>' +
        '<div class="pagination"><button type="button" id="library-page-prev">上一页</button><button type="button" id="library-page-next">下一页</button><span id="library-page-label" class="meta"></span></div>' +
        '<div id="library-file" class="file-picker"></div>' +
        '<div class="action-row"><button type="button" id="fill-gaps">所选补缺</button><button type="button" id="upgrade-album">所选升级音质</button><button type="button" id="expand-album">所选扩成整专</button></div>' +
        '<p id="library-ops-result" class="meta"></p></article>';
      bodyHtml = planHtml + filesCard;
      if (libraryRows.length) {
        bodyHtml += '<div class="cards" style="margin-top:16px">';
        libraryRows.slice(0, 12).forEach(function (entry) {
          bodyHtml += '<article><h2>' + escapeText(entry.file || entry.source_name || "未命名") + '</h2><p class="meta"><span class="pill">' + escapeText(entry.format || "") + '</span> <span class="pill">' + escapeText(entry.decode_state || "") + '</span> <span class="pill">' + escapeText(entry.origin || "") + '</span></p><p class="meta">' + (entry.file_present ? "在库" : "缺失") + " · " + escapeText((entry.sha256 || "").slice(0, 12)) + "</p></article>";
        });
        bodyHtml += '</div>';
      }
      setStatus("", "");
      list.innerHTML = tabs + bodyHtml;
    } else {
      bodyHtml = '<article><h2>定向刮削与歌词补写</h2><p class="meta">对所选文件补写标签、封面与同名 .lrc 歌词。</p>' +
        '<label><input type="checkbox" id="scrape-artwork"> 同时补歌词与封面</label>' +
        '<div class="action-row"><button type="button" id="scrape-preview">预演所选</button><button type="button" id="scrape-apply" class="primary">刮削所选</button><button type="button" id="scrape-whole-library">全库补齐标签·封面·歌词</button></div>' +
        '<div class="action-row compact"><button type="button" id="backfill-lrc">补写同名 lrc</button><button type="button" id="backfill-lrc-preview">预览数量</button></div>' +
        '<p id="backfill-lrc-result" class="meta"></p>' +
        '<details class="advanced-fold"><summary>单曲手动刮削与覆盖</summary><div class="advanced-fold-body">' +
        '<label>文件路径<input type="text" id="meta-path" placeholder="库内 .flac"></label>' +
        '<label>艺人<input type="text" id="meta-artist"></label><label>专辑<input type="text" id="meta-album"></label><label>曲名<input type="text" id="meta-title"></label>' +
        '<label>目录地址（本机 MusicBrainz，须先在设置中保存同一地址）<input type="text" id="meta-catalog" value="' + escapeText(catalogAllowedBase || "") + '" placeholder="留空使用官方 MusicBrainz"></label>' +
        '<label>歌词地址<input type="text" id="meta-lyrics" placeholder="留空用默认服务"></label>' +
        '<label>封面地址<input type="text" id="meta-cover" placeholder="留空用默认服务"></label>' +
        '<label>封面写入<select id="meta-cover-mode"><option value="sidecar">内嵌并保留同名 jpg</option><option value="embedded">只写入 FLAC 内嵌图片</option></select></label>' +
        '<label><input type="checkbox" id="meta-overwrite"> 覆盖与目录不同的字段</label>' +
        '<div class="action-row compact"><button type="button" id="complete-metadata">补齐标签封面歌词</button><button type="button" id="lookup-sources">查其它来源</button></div>' +
        '<p id="metadata-result" class="meta"></p><div id="sources-result" class="meta"></div>' +
        '</div></details></article>' +
        '<article><h2>重复歌曲复核</h2><p class="meta">按真实解码音质保留最高版本，旧文件移入隔离区可恢复。</p>' +
        '<div class="maintenance-status ' + (duplicateScanStatus && duplicateScanStatus.running ? "running" : "") + '" id="duplicate-scan-status" role="status" aria-live="polite">' + escapeText(duplicateScanLabel()) + '</div>' +
        '<div class="action-row compact"><button type="button" id="scan-duplicates" class="primary"' + (duplicateScanStatus && duplicateScanStatus.running ? " disabled" : "") + '>低频扫描重复</button><button type="button" id="stop-duplicate-scan" class="quiet"' + (duplicateScanStatus && duplicateScanStatus.running ? "" : " disabled") + '>停止扫描</button></div>' + duplicateHtml +
        '<details class="advanced-fold"><summary>恢复历史合并</summary><div class="advanced-fold-body">' +
        '<label>恢复编号<input type="text" id="restore-merge-id" placeholder="合并后返回的编号"></label><div class="action-row compact"><button type="button" id="restore-duplicates">恢复合并</button></div>' +
        '</div></details></article>' +
        '<article><form id="transcode-form"><h2>WAV / APE 无损转 FLAC（自动扫描）</h2><p class="meta">自动扫描曲库中的 .wav / .ape 文件，整数 PCM 无损转 FLAC 并校验 MD5。</p>' +
        '<div class="action-row compact"><button type="button" id="scan-tools-files" class="primary">自动扫描库内 WAV / APE / NCM</button><button type="button" id="transcode-scanned-all">一键全部转 FLAC</button></div><p id="scan-tools-summary" class="meta" aria-live="polite"></p>' +
        '<label><input type="checkbox" id="wav-auto" checked> 入库或索引时自动将 WAV 转为 FLAC</label>' +
        '<label>原 WAV 处理<select id="wav-disposal"><option value="keep">保留原文件</option><option value="recycle">移入可恢复回收目录</option><option value="delete">校验通过后删除</option></select></label>' +
        '<div class="action-row compact"><button type="button" id="save-wav" class="primary">保存转换设置</button></div><p id="wav-setting-note" class="meta"></p>' +
        '<details class="advanced-fold"><summary>手动批量转换 WAV</summary><div class="advanced-fold-body">' +
        '<label>单个 WAV<input type="text" id="transcode-source" placeholder="库内或待入库 .wav"></label>' +
        '<label>批量目录<input type="text" id="transcode-dir" placeholder="留空则只转单个文件"></label>' +
        '<label>多文件路径（每行一个）<textarea id="transcode-paths" rows="3"></textarea></label>' +
        '<div class="action-row compact"><button type="submit" class="primary">开始转换</button><button type="button" id="transcode-pause">暂停</button><button type="button" id="transcode-cancel">取消</button></div>' +
        '<p id="transcode-result" class="meta"></p></div></details></form></article>' +
        '<article><h2>目录整理与 NCM 解密</h2><p class="meta">整理“艺人/专辑”目录结构、合并合辑或解密 NCM。</p>' +
        '<div class="action-row compact"><button type="button" id="plan-artist-folders">查看艺人目录</button><button type="button" id="apply-artist-folders" class="primary">一键补全歌手目录</button></div>' +
        '<div class="action-row compact"><button type="button" id="preview-compilations">预览合辑</button><button type="button" id="merge-compilations">合并合辑</button></div><p id="compilation-result" class="meta"></p>' +
        '<label>NCM 路径<input type="text" id="ncm-source" placeholder="库内 .ncm 路径"></label><div class="action-row compact"><button type="button" id="decrypt-ncm">解密 NCM</button></div><p id="library-tools-result" class="meta"></p></article>' +
        guardCard() + tagWritebackCard();
      if (transcodeRows.length) {
        bodyHtml += '<article><h2>转码记录</h2>';
        transcodeRows.forEach(function (receipt) {
          bodyHtml += '<p class="meta">' + escapeText(receipt.request_id || "") + " · " + escapeText(receipt.format || "") + " · " + escapeText(receipt.output || "") + "</p>";
        });
        bodyHtml += "</article>";
      }
      setStatus("", "");
      list.innerHTML = tabs + '<div class="cards">' + bodyHtml + "</div>";
    }
    document.querySelectorAll("[data-go-libtool]").forEach(function (b) {
      b.addEventListener("click", function () { libraryTab = b.getAttribute("data-go-libtool"); renderLibrary(); });
    });
    bindLibrary();
  }
  function bindLibrary() {
    var form = document.getElementById("transcode-form");
    if (form) form.addEventListener("submit", submitTranscode);
    var scanToolsBtn = document.getElementById("scan-tools-files");
    if (scanToolsBtn) scanToolsBtn.addEventListener("click", scanLibraryToolFiles);
    var transcodeAllBtn = document.getElementById("transcode-scanned-all");
    if (transcodeAllBtn) transcodeAllBtn.addEventListener("click", transcodeAllScannedWAV);
    var saveWav = document.getElementById("save-wav");
    if (saveWav) saveWav.addEventListener("click", saveWAVSettings);
    var pauseWav = document.getElementById("transcode-pause");
    if (pauseWav) pauseWav.addEventListener("click", function () { controlTranscode("pause"); });
    var cancelWav = document.getElementById("transcode-cancel");
    if (cancelWav) cancelWav.addEventListener("click", function () { controlTranscode("cancel"); });
    loadWAVSettings();
    var saveAuto = document.getElementById("save-auto-maintenance");
    if (saveAuto) saveAuto.addEventListener("click", saveLibraryAutomation);
    var runAuto = document.getElementById("run-auto-maintenance");
    if (runAuto) runAuto.addEventListener("click", runLibraryAutomationNow);
    var runScrape = document.getElementById("run-library-scrape-now");
    if (runScrape) runScrape.addEventListener("click", runWholeLibraryScrape);
    var runUpgrade = document.getElementById("run-library-upgrade-now");
    if (runUpgrade) runUpgrade.addEventListener("click", runWholeLibraryUpgrade);
    var runExpand = document.getElementById("run-library-expand-now");
    if (runExpand) runExpand.addEventListener("click", runWholeLibraryExpansion);
    var wholeScrape = document.getElementById("scrape-whole-library");
    if (wholeScrape) wholeScrape.addEventListener("click", runWholeLibraryScrape);
    var stopAuto = document.getElementById("stop-auto-maintenance");
    if (stopAuto) stopAuto.addEventListener("click", stopLibraryAutomationNow);
    var reindex = document.getElementById("reindex-library");
    if (reindex) reindex.addEventListener("click", function () { libraryAction("/v1/library/reindex", {}, "library-ops-result"); });
    var gaps = document.getElementById("list-gaps");
    if (gaps) gaps.addEventListener("click", function () { libraryAction("/v1/library/gaps", null, "library-ops-result"); });
    var fill = document.getElementById("fill-gaps");
    if (fill) fill.addEventListener("click", function () { confirmTracks("fill", "补缺"); });
    var upgrade = document.getElementById("upgrade-album");
    if (upgrade) upgrade.addEventListener("click", function () { confirmTracks("upgrade", "音质升级"); });
    var expand = document.getElementById("expand-album");
    if (expand) expand.addEventListener("click", function () { confirmTracks("expand", "单曲升级整专"); });
    var pagePrev = document.getElementById("library-page-prev");
    if (pagePrev) pagePrev.addEventListener("click", function () { libraryFileOffset = Math.max(0, libraryFileOffset - 20); loadLibraryFiles(); });
    var pageNext = document.getElementById("library-page-next");
    if (pageNext) pageNext.addEventListener("click", function () { libraryFileOffset += 20; loadLibraryFiles(); });
    var selectPage = document.getElementById("library-select-page");
    if (selectPage) selectPage.addEventListener("click", function () { selectLibraryPage(true); });
    var selectAll = document.getElementById("library-select-all");
    if (selectAll) selectAll.addEventListener("click", function () { setLibrarySelectionAll(true); });
    var clearSelection = document.getElementById("library-clear-selection");
    if (clearSelection) clearSelection.addEventListener("click", function () { setLibrarySelectionAll(false); });
    var metadata = document.getElementById("complete-metadata");
    if (metadata) metadata.addEventListener("click", completeMetadata);
    var backfillLrc = document.getElementById("backfill-lrc");
    if (backfillLrc) backfillLrc.addEventListener("click", function () { backfillLyricsSidecars(false); });
    var backfillPreview = document.getElementById("backfill-lrc-preview");
    if (backfillPreview) backfillPreview.addEventListener("click", function () { backfillLyricsSidecars(true); });
    var lookup = document.getElementById("lookup-sources");
    if (lookup) lookup.addEventListener("click", lookupSources);
    var scrapePreview = document.getElementById("scrape-preview");
    if (scrapePreview) scrapePreview.addEventListener("click", function () { scrapeSelected(true); });
    var scrapeApply = document.getElementById("scrape-apply");
    if (scrapeApply) scrapeApply.addEventListener("click", function () { scrapeSelected(false); });
    loadLibraryFiles();
    var previewCompilations = document.getElementById("preview-compilations");
    if (previewCompilations) previewCompilations.addEventListener("click", function () { libraryAction("/v1/library/compilations", null, "compilation-result"); });
    var mergeCompilations = document.getElementById("merge-compilations");
    if (mergeCompilations) mergeCompilations.addEventListener("click", function () { libraryAction("/v1/library/compilations/merge", {}, "compilation-result"); });
    var planArtists = document.getElementById("plan-artist-folders");
    if (planArtists) planArtists.addEventListener("click", function () { libraryAction("/v1/library/artist-folders", null, "library-tools-result"); });
    var applyArtists = document.getElementById("apply-artist-folders");
    if (applyArtists) applyArtists.addEventListener("click", function () { libraryAction("/v1/library/artist-folders", {}, "library-tools-result"); });
    var decrypt = document.getElementById("decrypt-ncm");
    if (decrypt) decrypt.addEventListener("click", function () { libraryAction("/v1/library/ncm/decrypt", {source: document.getElementById("ncm-source").value.trim()}, "library-tools-result"); });
    var stopDuplicateScan = document.getElementById("stop-duplicate-scan");
    if (stopDuplicateScan) stopDuplicateScan.addEventListener("click", async function () {
      stopDuplicateScan.disabled = true;
      setStatus("info", "正在停止低频重复扫描");
      try {
        var response = await fetch("/v1/library/duplicates/stop", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: "{}"});
        var body = await response.json();
        if (!response.ok || !body || !body.ok) throw new Error(body && body.code ? body.code : "停止失败");
        duplicateScanStatus = body.status || duplicateScanStatus;
        setStatus("info", "已发送停止请求；扫描会在当前读块结束后退出。");
      } catch (err) {
        stopDuplicateScan.disabled = false;
        setStatus("fail", "停止扫描失败。");
      }
    });
    var scan = document.getElementById("scan-duplicates");
    if (scan) scan.addEventListener("click", scanDuplicates);
    var restore = document.getElementById("restore-duplicates");
    if (restore) restore.addEventListener("click", restoreDuplicates);
    document.querySelectorAll("[data-merge]").forEach(function (button) {
      button.addEventListener("click", function () { mergeDuplicates(button.getAttribute("data-merge")); });
    });
    var guardSave = document.getElementById("guard-save");
    if (guardSave) guardSave.addEventListener("click", function () {
      var dir = document.getElementById("guard-dir").value.trim();
      if (!dir) { document.getElementById("guard-result").textContent = "先填专辑目录。"; return; }
      saveGuard(dir, selectedGuardFields(), document.getElementById("guard-suppress").checked);
    });
    var guardClear = document.getElementById("guard-clear");
    if (guardClear) guardClear.addEventListener("click", function () {
      var dir = document.getElementById("guard-dir").value.trim();
      if (!dir) { document.getElementById("guard-result").textContent = "先填专辑目录。"; return; }
      saveGuard(dir, [], false);
    });
    var twbPreview = document.getElementById("twb-preview");
    if (twbPreview) twbPreview.addEventListener("click", previewTagWriteback);
    var twbApply = document.getElementById("twb-apply");
    if (twbApply) twbApply.addEventListener("click", applyTagWriteback);
    var twbRefresh = document.getElementById("twb-refresh");
    if (twbRefresh) twbRefresh.addEventListener("click", loadTagWritebackRuns);
    if (document.getElementById("twb-runs")) loadTagWritebackRuns();
    refreshGuards();
    scheduleLibraryRunRefresh(!!(libraryAutomation && libraryAutomation.running));
  }
  // Guards are per album directory: the field list comes from the server so
  // the page never invents a name the writer would not honour.
  var guardMeta = {fields: []};
  var guardRows = [];
  function guardCard() {
    return '<article><h2>字段锁与去重抑制</h2><p class="meta">按专辑目录保存。字段锁让自动写入（补齐标签、批量刮削、合并补标签）跳过这些字段，即使勾选覆盖也不改；抑制让这张专辑不参与重复扫描与合并。目录改名或移动后锁不再生效。</p>' +
      '<label>专辑目录<input type="text" id="guard-dir" placeholder="库内专辑文件夹，如 Artist/Album"></label>' +
      '<fieldset><legend>锁定的字段</legend><span id="guard-fields"></span></fieldset>' +
      '<label><input type="checkbox" id="guard-suppress"> 不参与重复扫描与合并</label>' +
      '<p><button type="button" id="guard-save" class="primary">保存</button> <button type="button" id="guard-clear">清除这张专辑</button></p>' +
      '<p id="guard-result" class="meta"></p><p id="guard-list" class="meta"></p></article>';
  }
  function tagWritebackCard() {
    return '<article id="tag-writeback-panel"><h2>标签批量写回与撤销</h2><p class="meta">预览并校验标签变更，确认后再写入；旧编码乱码会给出还原建议，写入批次可一键撤销。</p>' +
      '<label>音频路径或变更 JSON<textarea id="twb-source" rows="2" placeholder="库内 .flac 路径，或粘贴 changes JSON 数组"></textarea></label>' +
      '<div class="option-grid">' +
      '<label>标题<input type="text" id="twb-field-title" placeholder="不改则留空"></label>' +
      '<label>艺人<input type="text" id="twb-field-artist" placeholder="不改则留空"></label>' +
      '<label>专辑<input type="text" id="twb-field-album" placeholder="不改则留空"></label>' +
      '<label>专辑艺人<input type="text" id="twb-field-albumartist" placeholder="不改则留空"></label>' +
      '<label>日期<input type="text" id="twb-field-date" placeholder="不改则留空"></label>' +
      '<label>分类<input type="text" id="twb-field-genre" placeholder="不改则留空"></label>' +
      '<label>音轨号<input type="text" id="twb-field-tracknumber" placeholder="不改则留空"></label>' +
      '<label>作曲<input type="text" id="twb-field-composer" placeholder="不改则留空"></label>' +
      '</div>' +
      '<label>引文依据（可选）<input type="text" id="twb-quote" placeholder="标签或文件名中的原文"></label>' +
      '<label><input type="checkbox" id="twb-strict" checked> 严格校验（拦截高风险覆盖，strict_verify）</label>' +
      '<div class="action-row compact"><button type="button" id="twb-preview">预览与校验</button><button type="button" id="twb-apply" class="primary">执行写回</button><button type="button" id="twb-refresh">刷新批次</button></div>' +
      '<p id="twb-result" class="meta" aria-live="polite"></p><div id="twb-preview-result" class="meta"></div><div id="twb-runs"></div></article>';
  }
  function twbTagValue(value) {
    if (Array.isArray(value)) return value.join(" / ");
    return String(value == null ? "" : value);
  }
  function tagWritebackRequest(strict) {
    var sourceBox = document.getElementById("twb-source");
    var source = sourceBox ? (sourceBox.value || "").trim() : "";
    var quoteBox = document.getElementById("twb-quote");
    var quote = quoteBox ? (quoteBox.value || "").trim() : "";
    var payload = {};
    if (source.charAt(0) === "[" || source.charAt(0) === "{") {
      var parsed = JSON.parse(source);
      if (Array.isArray(parsed)) {
        payload.changes = parsed;
      } else if (parsed && typeof parsed === "object") {
        payload = Object.assign({}, parsed);
      } else {
        throw new Error("变更 JSON 必须是数组或对象。");
      }
    } else {
      if (!source) throw new Error("先填写库内音频路径或变更 JSON。");
      var tags = {};
      ["title", "artist", "album", "albumartist", "date", "genre", "tracknumber", "composer"].forEach(function (field) {
        var input = document.getElementById("twb-field-" + field);
        var value = input ? (input.value || "").trim() : "";
        if (value) tags[field] = value;
      });
      if (!Object.keys(tags).length) throw new Error("至少填写一个目标标签字段。");
      payload.path = source;
      payload.tags = tags;
      if (quote) payload.quote = quote;
    }
    payload.strict_verify = !!strict;
    return payload;
  }
  function renderTagWritebackPreview(body) {
    var host = document.getElementById("twb-preview-result");
    if (!host) return;
    var changes = Array.isArray(body.changes) ? body.changes : [];
    if (Array.isArray(body.changes)) lastTagWritebackChanges = changes.slice();
    var verifications = Array.isArray(body.verifications) ? body.verifications : [];
    var suggestions = Array.isArray(body.legacy_suggestions) ? body.legacy_suggestions : [];
    twbLegacySuggestions = suggestions.slice();
    var html = '<p class="meta">可写回 ' + escapeText(body.ready || 0) + ' 条 · 需复核 ' + escapeText(body.needs_review || 0) + ' 条</p>';
    if (!changes.length) html += '<p class="meta">没有预览变更。</p>';
    changes.forEach(function (change) {
      html += '<div class="twb-change"><p class="meta"><strong>' + escapeText(change.path || "") + '</strong> · ' + escapeText(change.status || "") + (change.reason ? ' · ' + escapeText(change.reason) : '') + '</p>';
      var before = change.before || {};
      var after = change.after || {};
      Object.keys(after).sort().forEach(function (key) {
        html += '<p class="meta">' + escapeText(key) + '：' + escapeText(twbTagValue(before[key]) || "（空）") + ' → ' + escapeText(twbTagValue(after[key]) || "（删除）") + '</p>';
      });
      html += '</div>';
    });
    if (verifications.length) {
      html += '<h3>校验结果</h3>';
      verifications.forEach(function (item) {
        var ok = !!(item.ok && item.verified && !item.needs_review);
        html += '<p class="meta">' + (ok ? '通过' : '需复核') + ' · ' + escapeText(item.path || "") + ' · ' + escapeText(item.field || item.tag || "") + ' = ' + escapeText(item.value || "") +
          (item.reason ? ' · ' + escapeText(item.reason) : '') + (item.quote ? ' · 依据：' + escapeText(item.quote) : '') + '</p>';
      });
    }
    if (suggestions.length) {
      html += '<h3>疑似旧编码乱码</h3>';
      suggestions.forEach(function (item, index) {
        html += '<p class="meta">' + escapeText(item.field || item.tag || "") + ' 原值 ' + escapeText(item.original || "") + ' → 候选 ' + escapeText(item.encoding || "") + '：' + escapeText(item.value || item.decoded || "") +
          ' <button type="button" data-twb-suggestion="' + index + '">填入</button></p>';
      });
    }
    host.innerHTML = html;
    host.querySelectorAll("[data-twb-suggestion]").forEach(function (button) {
      button.addEventListener("click", function () {
        var item = twbLegacySuggestions[parseInt(button.getAttribute("data-twb-suggestion"), 10)];
        if (!item) return;
        var field = item.field || "";
        var aliases = {album_artist: "albumartist", year: "date", track_number: "tracknumber", disc_number: "discnumber"};
        field = aliases[field] || field;
        var input = document.getElementById("twb-field-" + field);
        if (!input) {
          setStatus("info", "没有对应的标签输入框：" + field);
          return;
        }
        input.value = item.value || item.decoded || "";
        setStatus("ok", "已填入还原文本：" + input.value);
      });
    });
  }
  async function previewTagWriteback() {
    var result = document.getElementById("twb-result");
    try {
      var payload = tagWritebackRequest(false);
      if (result) result.textContent = "正在预览并校验…";
      var response = await fetch("/v1/library/tag-writeback/preview", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) throw new Error((body && (body.error || body.code)) || "预览失败");
      if (result) result.textContent = "预览完成。";
      renderTagWritebackPreview(body);
    } catch (err) {
      if (result) result.textContent = "预览失败：" + err.message;
    }
  }
  async function applyTagWriteback() {
    var result = document.getElementById("twb-result");
    try {
      var strictBox = document.getElementById("twb-strict");
      var strict = !!(strictBox && strictBox.checked);
      var payload = tagWritebackRequest(strict);
      if (result) result.textContent = "正在执行写回…";
      var response = await fetch("/v1/library/tag-writeback/apply", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (!response.ok || !body || body.ok === false) {
        if (body && Array.isArray(body.verifications) && body.verifications.length) {
          renderTagWritebackPreview({changes: lastTagWritebackChanges, verifications: body.verifications, legacy_suggestions: body.legacy_suggestions || []});
        }
        throw new Error((body && (body.error || body.code)) || "写回失败");
      }
      if (result) result.textContent = "写回完成：" + (body.status || "") + "，校验告警 " + (body.verify_warnings || 0) + " 条。";
      await loadTagWritebackRuns();
    } catch (err) {
      if (result) result.textContent = "写回失败：" + err.message;
    }
  }
  async function loadTagWritebackRuns() {
    var host = document.getElementById("twb-runs");
    if (!host) return;
    host.textContent = "正在读取历史批次…";
    try {
      var response = await fetch("/v1/library/tag-writeback/runs", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) throw new Error((body && (body.error || body.code)) || "读取失败");
      var runs = Array.isArray(body.runs) ? body.runs : [];
      if (!runs.length) {
        host.innerHTML = '<p class="meta">暂无写回批次。</p>';
        return;
      }
      var html = '<h3>历史批次</h3>';
      runs.forEach(function (run) {
        var count = Array.isArray(run.changes) ? run.changes.length : 0;
        var revertable = run.status === "applied" || run.status === "partial" || run.status === "interrupted";
        html += '<p class="meta"><code>' + escapeText(run.run_id || "") + '</code> · ' + escapeText(run.created_at || "") + ' · ' + escapeText(run.status || "") + ' · ' + escapeText(count) + ' 条' +
          (revertable ? ' <button type="button" data-twb-revert="' + escapeText(run.run_id || "") + '">撤销</button>' : '') + '</p>';
      });
      host.innerHTML = html;
      host.querySelectorAll("[data-twb-revert]").forEach(function (button) {
        button.addEventListener("click", function () { revertTagWriteback(button.getAttribute("data-twb-revert") || ""); });
      });
    } catch (err) {
      host.textContent = "读取历史批次失败：" + err.message;
    }
  }
  async function revertTagWriteback(runID) {
    if (!runID) return;
    var result = document.getElementById("twb-result");
    if (result) result.textContent = "正在撤销批次…";
    try {
      var body = await postSetting("/v1/library/tag-writeback/revert", {run_id: runID});
      if (result) result.textContent = "批次已撤销：" + (body.run_id || runID);
      await loadTagWritebackRuns();
    } catch (err) {
      if (result) result.textContent = "撤销失败：" + err.message;
    }
  }
  async function refreshGuards() {
    var target = document.getElementById("guard-list");
    try {
      var response = await fetch("/v1/library/guards", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!body || !body.ok) { if (target) target.textContent = "没有读到字段锁。"; return; }
      guardMeta.fields = body.fields || [];
      guardRows = body.albums || [];
      var fields = document.getElementById("guard-fields");
      if (fields) {
        fields.innerHTML = guardMeta.fields.map(function (field) {
          return '<label><input type="checkbox" data-guard-field="' + escapeText(field) + '"> ' + escapeText(fieldLabel(field)) + "</label>";
        }).join("");
      }
      if (target) {
        target.innerHTML = guardRows.length
          ? "已保存：" + guardRows.map(function (row) {
              var parts = [];
              if ((row.fields || []).length) parts.push((row.fields || []).join("、"));
              if (row.suppressed) parts.push("不参与合并");
              return '<a href="#" data-guard-dir="' + escapeText(row.dir) + '">' + escapeText(row.dir) + "</a>（" + escapeText(parts.join("；")) + "）";
            }).join("<br>")
          : "还没有保存的字段锁。";
        // Clicking a saved album loads its switches into the form, which is
        // the only way to edit one without retyping the path.
        target.querySelectorAll("[data-guard-dir]").forEach(function (link) {
          link.addEventListener("click", function (event) {
            event.preventDefault();
            fillGuard(link.getAttribute("data-guard-dir"));
          });
        });
      }
    } catch (err) {
      if (target) target.textContent = "没有读到字段锁。";
    }
  }
  function fieldLabel(field) {
    var names = {title: "曲名", artist: "艺人", album: "专辑", albumartist: "专辑艺人", date: "日期", genre: "分类", tracknumber: "音轨号", discnumber: "碟号", lyrics: "歌词", composer: "作曲"};
    return names[field] || field;
  }
  async function saveGuard(dir, fields, suppressed) {
    var result = document.getElementById("guard-result");
    try {
      var response = await fetch("/v1/library/guards", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({dir: dir, fields: fields, suppressed: suppressed})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "没有保存。";
        return;
      }
      if (result) result.textContent = (fields.length || suppressed) ? "已保存：" + body.dir : "已清除：" + body.dir;
      refreshGuards();
    } catch (err) {
      if (result) result.textContent = "保存中断。";
    }
  }
  function fillGuard(dir) {
    var input = document.getElementById("guard-dir");
    if (input) input.value = dir;
    var row = null;
    guardRows.forEach(function (item) { if (item.dir === dir) row = item; });
    document.querySelectorAll("[data-guard-field]").forEach(function (box) {
      box.checked = !!row && (row.fields || []).indexOf(box.getAttribute("data-guard-field")) >= 0;
    });
    var suppress = document.getElementById("guard-suppress");
    if (suppress) suppress.checked = !!row && !!row.suppressed;
  }
  function selectedGuardFields() {
    var out = [];
    document.querySelectorAll("[data-guard-field]").forEach(function (box) {
      if (box.checked) out.push(box.getAttribute("data-guard-field"));
    });
    return out;
  }
  // lookupSourcesAsks the streaming catalogues for candidates. They are
  // labelled as candidates: filling the form with them is the user's call, and
  // the tag writer still goes through the normal completion flow.
  // The walk takes minutes on a real library, so the page starts it and
  // polls: a request that never answers looks like a hang.
  function lyricsReportLine(report, running, dryRun) {
    var parts = [];
    parts.push((running ? "进行中" : (dryRun ? "预演完成" : "已完成")) + "：扫描 " + (report.scanned || 0) + " 首");
    if (report.renamed) parts.push("改名 " + report.renamed);
    if (report.written) parts.push("补写 " + report.written);
    if (report.kept) parts.push("已有 " + report.kept);
    if (report.missing) parts.push("无歌词 " + report.missing);
    if (report.failed && report.failed.length) parts.push("失败 " + report.failed.length);
    if (report.error) parts.push(report.error);
    return parts.join("；") + "。";
  }
  var lyricsBackfillPoll = 0;
  async function backfillLyricsSidecars(dryRun) {
    var result = document.getElementById("backfill-lrc-result");
    if (lyricsBackfillPoll) { clearInterval(lyricsBackfillPoll); lyricsBackfillPoll = 0; }
    try {
      var response = await fetch("/v1/library/lyrics/backfill", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({dry_run: dryRun})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (result) result.textContent = (body && (body.error || body.code)) || "没有完成。";
        return;
      }
      if (result) result.textContent = lyricsReportLine(body.report || {}, true, dryRun);
      lyricsBackfillPoll = setInterval(async function () {
        try {
          var pollResp = await fetch("/v1/library/lyrics/backfill", {headers: {Accept: "application/json"}});
          var status = null;
          try { status = await pollResp.json(); } catch (_) {}
          var target = document.getElementById("backfill-lrc-result");
          if (!pollResp.ok || !status || !status.ok) {
            clearInterval(lyricsBackfillPoll);
            lyricsBackfillPoll = 0;
            if (target) target.textContent = (status && (status.error || status.code)) || ("读取进度失败（HTTP " + pollResp.status + "），请稍后重试。");
            return;
          }
          if (target) target.textContent = lyricsReportLine(status.report || {}, status.running, dryRun);
          if (!status.running) { clearInterval(lyricsBackfillPoll); lyricsBackfillPoll = 0; }
        } catch (err) {
          clearInterval(lyricsBackfillPoll);
          lyricsBackfillPoll = 0;
          var target = document.getElementById("backfill-lrc-result");
          if (target) target.textContent = err.message;
        }
      }, 2000);
    } catch (err) {
      if (result) result.textContent = err.message;
    }
  }
  async function lookupSources() {
    if (loading) return;
    var out = document.getElementById("sources-result");
    var title = document.getElementById("meta-title").value.trim();
    var artist = document.getElementById("meta-artist").value.trim();
    if (!title && !artist) { if (out) out.textContent = "先填曲名或艺人。"; return; }
    if (out) out.textContent = "正在查网易云 / QQ / 酷狗 / 酷我…";
    setBusy(true);
    try {
      var response = await fetch("/v1/sources/lookup", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({title: title, artist: artist, query: (title + " " + artist).trim()})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) { if (out) out.textContent = (body && (body.error || body.code)) || "查询失败。"; return; }
      var rows = body.candidates || [];
      if (!rows.length) { if (out) out.textContent = "这些来源也没有找到。" + (body.note ? " " + body.note : ""); return; }
      out.innerHTML = rows.map(function (row, index) {
        return '<p>' + escapeText(row.source) + '：' + escapeText(row.title) + " — " + escapeText(row.artist) + (row.album ? " · " + escapeText(row.album) : "") + (row.exact ? "（对得上）" : "（候选）") + ' <button type="button" data-use-source="' + index + '">填进表单</button></p>';
      }).join("") + '<p class="meta">' + escapeText(body.note || "") + "</p>";
      out.querySelectorAll("[data-use-source]").forEach(function (button) {
        button.addEventListener("click", function () {
          var row = rows[parseInt(button.getAttribute("data-use-source"), 10)];
          if (!row) return;
          document.getElementById("meta-title").value = row.title || "";
          document.getElementById("meta-artist").value = row.artist || "";
          document.getElementById("meta-album").value = row.album || "";
        });
      });
    } catch (err) {
      if (out) out.textContent = "查询中断。";
    } finally {
      setBusy(false);
    }
  }
  function selectedTrackPaths() {
    return Object.keys(selectedTracks).filter(function (path) { return selectedTracks[path]; });
  }
  function updateLibrarySelectionLabel() {
    var label = document.getElementById("library-selection-label");
    if (!label) return;
    var count = librarySelectAll ? libraryFileTotal : selectedTrackPaths().length;
    label.textContent = (librarySelectAll ? "已全选 " : "已选 ") + count + " 首";
    label.classList.toggle("all", librarySelectAll);
  }
  function selectLibraryPage(checked) {
    librarySelectAll = false;
    libraryPageFiles.forEach(function (path) { selectedTracks[path] = checked; });
    document.querySelectorAll("#library-file .library-track").forEach(function (box) { box.checked = checked; });
    updateLibrarySelectionLabel();
  }
  function setLibrarySelectionAll(selected) {
    librarySelectAll = !!selected;
    selectedTracks = {};
    document.querySelectorAll("#library-file .library-track").forEach(function (box) { box.checked = librarySelectAll; });
    updateLibrarySelectionLabel();
  }
  function confirmTracks(scene, label) {
    var paths = selectedTrackPaths();
    var result = document.getElementById("library-ops-result");
    if (librarySelectAll) {
      if (scene === "upgrade") {
        if (result) result.textContent = "正在为全库有损曲目创建最佳音质升级任务。";
        runWholeLibraryUpgrade();
      } else if (result) {
        result.textContent = "全选全部只用于音质升级和重新刮削；补缺与扩专需要按专辑选择。";
      }
      return;
    }
    if (!paths.length) {
      if (result) result.textContent = "先选择曲目。下载仍受令牌规则约束，这一步不会入库。";
      return;
    }
    libraryAction("/v1/library/workflow", {scene: scene, label: label, paths: paths, confirmed: true}, "library-ops-result");
  }
  async function loadLibraryFiles() {
    var list = document.getElementById("library-file");
    var label = document.getElementById("library-page-label");
    if (!list) return;
    try {
      var response = await fetch("/v1/library/files?offset=" + libraryFileOffset + "&limit=20", {headers: {Accept: "application/json"}});
      var body = await response.json();
      var total = body.total || 0;
      if (typeof body.offset === "number") libraryFileOffset = body.offset;
      libraryFileTotal = total;
      libraryPageFiles = (body.files || []).slice();
      if (total > 0 && libraryFileOffset >= total) {
        libraryFileOffset = Math.max(0, Math.floor((total - 1) / 20) * 20);
        response = await fetch("/v1/library/files?offset=" + libraryFileOffset + "&limit=20", {headers: {Accept: "application/json"}});
        body = await response.json();
        total = body.total || 0;
        if (typeof body.offset === "number") libraryFileOffset = body.offset;
        libraryFileTotal = total;
        libraryPageFiles = (body.files || []).slice();
      }
      var html = "";
      libraryPageFiles.forEach(function (file) {
        html += '<label class="file-row"><input type="checkbox" class="library-track" value="' + escapeText(file) + '"' + ((librarySelectAll || selectedTracks[file]) ? " checked" : "") + "><span>" + escapeText(file) + "</span></label>";
      });
      list.innerHTML = html || '<p class="meta">这一页没有音频文件。</p>';
      if (label) label.textContent = (total && libraryPageFiles.length) ? ("第 " + (libraryFileOffset + 1) + "–" + (libraryFileOffset + libraryPageFiles.length) + " 首，共 " + total + " 首") : (total ? ("共 " + total + " 首") : "0 首");
      list.querySelectorAll(".library-track").forEach(function (box) {
        box.addEventListener("change", function () {
          librarySelectAll = false;
          selectedTracks[box.value] = box.checked;
          updateLibrarySelectionLabel();
        });
      });
      updateLibrarySelectionLabel();
    } catch (err) {
      list.innerHTML = '<p class="meta">没有读到库内文件。</p>';
    }
  }
  async function completeMetadata() {
    libraryAction("/v1/library/metadata", {
      path: document.getElementById("meta-path").value.trim(),
      artist: document.getElementById("meta-artist").value.trim(),
      album: document.getElementById("meta-album").value.trim(),
      title: document.getElementById("meta-title").value.trim(),
      catalog_base_url: document.getElementById("meta-catalog").value.trim(),
      lyrics_base_url: document.getElementById("meta-lyrics").value.trim(),
      cover_base_url: document.getElementById("meta-cover").value.trim(),
      cover_mode: document.getElementById("meta-cover-mode").value,
      overwrite: document.getElementById("meta-overwrite").checked
    }, "metadata-result");
  }
  async function saveLibraryAutomation() {
    var result = document.getElementById("auto-maintenance-result");
    try {
      var response = await fetch("/v1/library/automation", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({
        enabled: document.getElementById("auto-maintenance-enabled").checked,
        scrape: document.getElementById("auto-maintenance-scrape").checked,
        dedupe: document.getElementById("auto-maintenance-dedupe").checked,
        upgrade: document.getElementById("auto-maintenance-upgrade").checked,
        upgrade_hires: !!(document.getElementById("auto-maintenance-upgrade-hires") && document.getElementById("auto-maintenance-upgrade-hires").checked),
        expand: document.getElementById("auto-maintenance-expand").checked,
        interval_hours: parseInt(document.getElementById("auto-maintenance-hours").value, 10) || 6
      })});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有保存");
      if (result) result.textContent = "自动维护设置已保存。";
      await load(true);
    } catch (err) {
      if (result) result.textContent = "保存失败：" + err.message;
    }
  }
  async function runLibraryAutomationNow() {
    var result = document.getElementById("auto-maintenance-result");
    try {
      var response = await fetch("/v1/library/automation/run", {method:"POST", headers:{"Content-Type":"application/json"}, body:"{}"});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有启动");
      if (result) result.textContent = body.started ? "整库自动维护已启动，可在页面查看进度。" : "已有一轮自动维护正在运行。";
      await load(true);
    } catch (err) {
      if (result) result.textContent = "启动失败：" + err.message;
    }
  }
  async function runWholeLibraryScrape() {
    var result = document.getElementById("auto-maintenance-result");
    setStatus("info", "正在启动异步整库刮削…");
    try {
      var response = await fetch("/v1/library/scrape/whole", {method:"POST", headers:{"Content-Type":"application/json", Accept:"application/json"}, body:"{}"});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有启动");
      var message = body.started ? "整库刮削已启动；将并行扫描全部格式并持续补齐标签、歌词和封面。" : "已有维护正在运行，未重复启动。";
      if (result) result.textContent = message;
      setStatus(body.started ? "ok" : "review", message);
      await load(true);
    } catch (err) {
      if (result) result.textContent = "启动失败：" + err.message;
      setStatus("fail", "整库刮削没有启动。" + err.message);
    }
  }
  async function runWholeLibraryUpgrade() {
    var result = document.getElementById("auto-maintenance-result");
    setStatus("info", "正在启动全库音质升级…");
    try {
      var response = await fetch("/v1/library/upgrade/whole", {method:"POST", headers:{"Content-Type":"application/json", Accept:"application/json"}, body:"{}"});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有启动");
      var message = body.started ? "全库音质升级已启动；会为有损曲目逐个创建最佳音质检索任务。" : "已有维护正在运行，未重复启动。";
      if (result) result.textContent = message;
      setStatus(body.started ? "ok" : "review", message);
      await load(true);
    } catch (err) {
      if (result) result.textContent = "启动失败：" + err.message;
      setStatus("fail", "全库音质升级没有启动。" + err.message);
    }
  }
  async function runWholeLibraryExpansion() {
    var result = document.getElementById("auto-maintenance-result");
    setStatus("info", "正在启动全库单曲补整专…");
    try {
      var response = await fetch("/v1/library/expand/whole", {method:"POST", headers:{"Content-Type":"application/json", Accept:"application/json"}, body:"{}"});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有启动");
      var message = body.started ? "全库整专补全已启动；会先核对目录是否确认多曲目，再只排入确实缺轨的专辑。" : "已有维护正在运行，未重复启动。";
      if (result) result.textContent = message;
      setStatus(body.started ? "ok" : "review", message);
      await load(true);
    } catch (err) {
      if (result) result.textContent = "启动失败：" + err.message;
      setStatus("fail", "全库整专补全没有启动。" + err.message);
    }
  }
  async function stopLibraryAutomationNow() {
    var result = document.getElementById("auto-maintenance-result");
    setStatus("info", "正在安全停止当前整库维护…");
    try {
      var response = await fetch("/v1/library/automation/stop", {method:"POST", headers:{"Content-Type":"application/json", Accept:"application/json"}, body:"{}"});
      var body = await response.json();
      if (!response.ok || !body.ok) throw new Error(body.error || body.code || "没有停止");
      var message = body.stopping ? "停止请求已发送；当前网络请求或文件操作结束后退出，已完成结果会保留。" : "当前没有正在运行的整库维护。";
      if (result) result.textContent = message;
      setStatus("review", message);
      await load(true);
    } catch (err) {
      if (result) result.textContent = "停止失败：" + err.message;
      setStatus("fail", "停止请求失败。" + err.message);
    }
  }
  async function scrapeSelected(dryRun) {
    if (loading) return;
    if (librarySelectAll) {
      if (dryRun) {
        setStatus("fail", "全选全部不能逐首预演；请选择本页后预演，或直接启动后台重刮全库。");
        return;
      }
      await runWholeLibraryScrape();
      return;
    }
    var paths = selectedTrackPaths();
    if (!paths.length) { setStatus("fail", "先选择要刮削的曲目。"); return; }
    setBusy(true);
    setStatus("info", dryRun ? "正在预演批量刮削" : "正在批量刮削");
    try {
      var artwork = document.getElementById("scrape-artwork");
      var response = await fetch("/v1/library/scrape", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({
        paths: paths,
        catalog_base_url: document.getElementById("meta-catalog").value.trim(),
        overwrite: document.getElementById("meta-overwrite").checked,
        dry_run: dryRun,
        with_artwork: !!(artwork && artwork.checked)
      })});
      var body = await response.json();
      if (!response.ok || !body || body.ok === false) {
        setStatus("fail", (body && (body.error || body.code)) || "批量刮削没有完成。");
        return;
      }
      var text = (dryRun ? ("预演：将写入 " + body.planned + " 首") : ("已写入 " + body.written + " 首"))
        + "；未变化 " + body.unchanged + "；跳过 " + body.skipped + "；失败 " + body.failed;
      if (body.genre_written) text += "；其中写入分类 " + body.genre_written + " 首";
      if (body.lyrics_written) text += "；歌词 " + body.lyrics_written + " 首";
      if (body.cover_written) text += "；封面 " + body.cover_written + " 首";
      setStatus("ok", text + "。" + (body.note || ""));
    } catch (err) {
      setStatus("fail", "批量刮削中断。");
    } finally {
      setBusy(false);
    }
  }
  async function libraryAction(path, body, targetID) {
    var target = document.getElementById(targetID);
    try {
      var response = await fetch(path, {method: body === null ? "GET" : "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: body === null ? undefined : JSON.stringify(body)});
      var decoded = await response.json();
      if (!response.ok || decoded.ok === false) throw new Error(decoded.error || decoded.code || "没有完成");
      if (target) target.textContent = decoded.note || decoded.error || "已完成。";
      load(true);
    } catch (err) {
      if (target) target.textContent = err.message;
    }
  }
  var duplicateScanPolling = false;
  async function scanDuplicates() {
    if (loading || duplicateScanPolling) return;
    setBusy(true);
    setStatus("info", "正在启动低频重复扫描");
    var body = null;
    try {
      var response = await fetch("/v1/library/duplicates/start", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: "{}"});
      body = await response.json();
      if (!response.ok || !body || !body.ok) {
        if (body && body.code === "LIBRARY_SCAN_CANCELED") {
          setStatus("info", body.error || "重复扫描已停止；检查点已保存。");
          return;
        }
        setStatus("fail", "扫描启动失败。" + (body && body.code ? "（" + body.code + "）" : ""));
        return;
      }
      duplicateScanStatus = body.status || duplicateScanStatus;
      if (body.result) {
        duplicateRows = body.result.groups || [];
        body = body.result;
      }
    } catch (err) {
      setStatus("fail", "扫描启动连接中断；后台任务可能仍在运行，可重新打开库页查看状态。");
      return;
    } finally {
      setBusy(false);
    }
    duplicateScanPolling = true;
    try {
      while (duplicateScanStatus && duplicateScanStatus.running) {
        var duplicateLabel = document.getElementById("duplicate-scan-status");
        if (duplicateLabel) duplicateLabel.textContent = duplicateScanLabel();
        await new Promise(function (resolve) { setTimeout(resolve, 1000); });
        var statusResponse = await fetch("/v1/library/duplicates/status?include=result", {headers: {Accept: "application/json"}});
        var statusBody = await statusResponse.json();
        if (!statusResponse.ok || !statusBody || !statusBody.ok) throw new Error(statusBody && statusBody.code ? statusBody.code : "扫描状态不可用");
        duplicateScanStatus = statusBody.status || duplicateScanStatus;
        if (!duplicateScanStatus.running) {
          if (statusBody.result) {
            duplicateRows = statusBody.result.groups || [];
            body = statusBody.result;
          }
          break;
        }
      }
      if (duplicateScanStatus && duplicateScanStatus.cancelled) {
        setStatus("info", duplicateScanStatus.message || "重复扫描已停止；检查点已保存。");
        renderLibrary();
        return;
      }
      if (duplicateScanStatus && duplicateScanStatus.error) {
        setStatus("fail", "扫描失败。" + duplicateScanStatus.error);
        renderLibrary();
        return;
      }
      duplicateRows = (body && body.groups) || duplicateRows;
      if (!body || !Array.isArray(body.groups)) throw new Error("扫描结果缺失");
      if (body.truncated) {
        setStatus("info", "已显示前 " + duplicateRows.length + " 组，仍有候选未展开。自动维护会继续按最佳音质分批处理；同名未确认的不会合并。");
      } else {
        setStatus("ok", "扫描完成，" + duplicateRows.length + " 组。同名未确认的不会合并。");
      }
      renderLibrary();
    } catch (err) {
      setStatus("fail", "扫描状态连接中断；后台任务可能仍在运行，可重新打开库页查看状态。");
    } finally {
      duplicateScanPolling = false;
    }
  }
  async function mergeDuplicates(groupID) {
    if (loading || !groupID) return;
    setBusy(true);
    setStatus("info", "正在合并");
    try {
      var body = await postSetting("/v1/library/duplicates/merge", {group_id: groupID});
      var box = document.getElementById("restore-merge-id");
      if (box && body.merge_id) box.value = body.merge_id;
      setStatus("ok", "已合并，旧副本在隔离区。恢复编号 " + (body.merge_id || "") + "。");
      duplicateRows = [];
    } catch (err) {
      setStatus("fail", "合并失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function restoreDuplicates() {
    if (loading) return;
    var mergeID = document.getElementById("restore-merge-id").value.trim();
    if (!mergeID) { setStatus("fail", "先填写恢复编号。"); return; }
    setBusy(true);
    try {
      await postSetting("/v1/library/duplicates/restore", {merge_id: mergeID});
      setStatus("ok", "已从隔离区恢复。");
    } catch (err) {
      setStatus("fail", "恢复失败。" + (err && err.message ? "（" + err.message + "）" : ""));
    } finally {
      setBusy(false);
    }
  }
  async function loadWAVSettings() {
    var box = document.getElementById("wav-auto");
    if (!box) return;
    try {
      var response = await fetch("/v1/settings/wav", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!body || !body.wav) return;
      box.checked = !!body.wav.auto_convert_wav;
      var disposal = document.getElementById("wav-disposal");
      if (disposal && body.wav.wav_disposal) disposal.value = body.wav.wav_disposal;
      var note = document.getElementById("wav-setting-note");
      if (note) note.textContent = body.note || "";
    } catch (err) {}
  }
  async function saveWAVSettings() {
    var note = document.getElementById("wav-setting-note");
    try {
      var body = await postSetting("/v1/settings/wav", {auto_convert_wav: document.getElementById("wav-auto").checked, wav_disposal: document.getElementById("wav-disposal").value});
      if (note) note.textContent = (body && body.note) || "已保存";
    } catch (err) {
      if (note) note.textContent = err.message;
    }
  }
  var lastScannedToolFiles = {wav_ape: [], ncm: []};
  async function scanLibraryToolFiles() {
    var summary = document.getElementById("scan-tools-summary");
    if (summary) summary.textContent = "正在扫描曲库中的 WAV / APE / NCM 文件...";
    try {
      var body = await fetchJSON("/v1/library/tools/scan");
      lastScannedToolFiles = {wav_ape: body.wav_ape || [], ncm: body.ncm || []};
      var wavCount = lastScannedToolFiles.wav_ape.length;
      var ncmCount = lastScannedToolFiles.ncm.length;
      if (summary) {
        summary.textContent = "扫描完成：发现 " + wavCount + " 个 WAV/APE 文件，" + ncmCount + " 个 NCM 文件。" +
          (wavCount ? " 可直接点「一键全部转 FLAC」。" : "");
      }
      var pathsBox = document.getElementById("transcode-paths");
      if (pathsBox && wavCount) {
        pathsBox.value = lastScannedToolFiles.wav_ape.map(function (f) { return f.path; }).join("\n");
      }
      var ncmBox = document.getElementById("ncm-source");
      if (ncmBox && ncmCount && !ncmBox.value.trim()) {
        ncmBox.value = lastScannedToolFiles.ncm[0].path;
      }
    } catch (err) {
      if (summary) summary.textContent = "扫描失败：" + (err && err.message ? err.message : "未知错误");
    }
  }
  async function transcodeAllScannedWAV() {
    if (!lastScannedToolFiles.wav_ape.length) {
      await scanLibraryToolFiles();
    }
    if (!lastScannedToolFiles.wav_ape.length) {
      setStatus("ok", "当前曲库中没有需要转换的 WAV / APE 文件。");
      return;
    }
    var form = document.getElementById("transcode-form");
    if (form) form.dispatchEvent(new Event("submit", {cancelable: true, bubbles: true}));
  }
  async function controlTranscode(action) {
    var result = document.getElementById("transcode-result");
    if (!window.musicopsTranscodeBatch) {
      if (result) result.textContent = "还没有一批正在转换的文件。";
      return;
    }
    try {
      var response = await fetch("/v1/library/transcode/batch/control", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: JSON.stringify({batch_id: window.musicopsTranscodeBatch, action: action})});
      var body = await response.json();
      if (result) result.textContent = body.note || body.error || action;
    } catch (err) {
      if (result) result.textContent = err.message;
    }
  }
  async function submitTranscode(event) {
    event.preventDefault();
    if (loading) return;
    var source = document.getElementById("transcode-source");
    var dir = document.getElementById("transcode-dir");
    var extra = document.getElementById("transcode-paths");
    var paths = [];
    if (extra && extra.value.trim()) extra.value.split(/\n/).forEach(function (line) { if (line.trim()) paths.push(line.trim()); });
    if (source && source.value.trim()) paths.push(source.value.trim());
    if (!paths.length && !(dir && dir.value.trim())) { setStatus("fail", "先选择 WAV 文件或目录。"); return; }
    var totalPaths = paths.length;
    if (paths.length > 200) {
      paths = paths.slice(0, 200);
    }
    setBusy(true);
    setStatus("info", totalPaths > 200 ? ("正在提交前 200 个文件（共 " + totalPaths + " 个，可分批继续）") : "正在提交转换");
    try {
      var response = await fetch("/v1/library/transcode/batch", {method: "POST", headers: {"Content-Type": "application/json", Accept: "application/json"}, body: JSON.stringify({paths: paths, dir: dir ? dir.value.trim() : "", wav_disposal: document.getElementById("wav-disposal").value})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", "转换没有提交。" + (body && (body.error || body.code) ? "（" + (body.error || body.code) + "）" : ""));
        return;
      }
      window.musicopsTranscodeBatch = body.batch_id;
      window.musicopsTranscodeNote = body.note || "已提交";
      setStatus("ok", "已提交 " + (body.count || 0) + " 个文件");
    } catch (err) {
      setStatus("fail", "转换提交中断。");
    } finally {
      setBusy(false);
    }
    await load(true);
    var result = document.getElementById("transcode-result");
    if (result && window.musicopsTranscodeNote) result.textContent = window.musicopsTranscodeNote;
  }
  function renderLogs() {
    if (!logRows.length && !logEvents.length) {
      list.innerHTML = "";
      setStatus("", "还没有运行记录。");
      return;
    }
    setStatus("", "");
    var html = '<div class="cards">';
    logEvents.forEach(function (event) {
      html += '<article><h2>' + escapeText(event.phase || "旧事件") + '</h2><p class="meta"><span class="pill">' + escapeText(event.at || "") + "</span><span class=\"pill\">" + escapeText(event.task_id || "") + "</span></p><p>" + escapeText(event.message || "") + "</p></article>";
    });
    logRows.forEach(function (task) {
      html += '<article><h2>' + escapeText(task.task_id || "") + '</h2><p class="meta"><span class="pill">' + escapeText(task.state || "") + '</span><span class="pill">' + escapeText(task.command || "") + "</span></p><p>" + escapeText(task.message || "") + "</p></article>";
    });
    list.innerHTML = html + "</div>";
  }
  async function rollbackMigration() {
    var target = document.getElementById("migration-result");
    if (!window.confirm("只撤掉迁入的曲目索引、待核对任务和令牌记录。音乐文件和旧库归档会保留。")) return;
    try {
      var body = await postSetting("/v1/migration/rollback", {});
      if (target) target.textContent = body.audio_unchanged ? "已回退索引，音乐文件未改动。" : "已回退。";
      load(true);
    } catch (err) {
      if (target) target.textContent = err.message;
    }
  }
  function field(name, value) {
    var row = document.createElement("div");
    var term = document.createElement("dt");
    var data = document.createElement("dd");
    term.textContent = name;
    data.textContent = value || "—";
    detailFields.appendChild(term);
    detailFields.appendChild(data);
  }
  var detailFields = document.getElementById("detail-fields");
  async function openJob(id) {
    if (loading) return;
    setBusy(true);
    setStatus("info", "正在读取");
    try {
      var response = await fetch("/v1/jobs/" + encodeURIComponent(id), {headers: {Accept: "application/json"}});
      var body = await response.json();
      var job = body && body.inspection && body.inspection.job;
      if (!response.ok || !job) {
        setStatus("fail", "没有读到这条任务。");
        return;
      }
      var summary = body.summary || job;
      var actionID = summary.job_id || job.job_id;
      var reviewID = summary.stage === "needs_review" ? actionID : job.job_id;
      note.hidden = true;
      detail.hidden = false;
      var drawerBd = document.getElementById("drawer-backdrop");
      if (drawerBd) drawerBd.hidden = false;
      document.getElementById("detail-title").textContent = job.label || "未命名";
      detailFields.replaceChildren();
      field("整体状态", executionLabel(summary.execution_state, summary.paused, summary.retry_after_ns) || "未知");
      if (actionID && actionID !== job.job_id) field("当前环节", actionID);
      field("进度", body.progress);
      field("说明", body.headline);
      field("下载", body.downloaded ? "已下载" : "未下载");
      field("入库", body.library_published ? "已入库" : "未入库");
      if (body.result) {
        var failure = body.result;
        var diagnostic = [failure.error_class, failure.phase, failure.message].filter(Boolean).join(" · ");
        field("失败诊断", diagnostic || failure.state || "未返回详细原因");
      } else if (summary.error_class || summary.message) {
        field("失败诊断", [summary.error_class, summary.message].filter(Boolean).join(" · "));
      }
      currentJob = job;
      currentActionJobID = actionID || job.job_id;
      currentActionStage = summary.stage || "";
      currentReviewJobID = reviewID;
      showActions(summary, job);
      if (summary.stage === "needs_review") openReview(currentReviewJobID);
      else document.getElementById("review-box").hidden = true;
      setStatus("", "");
    } catch (err) {
      setStatus("fail", "读取中断。");
    } finally {
      setBusy(false);
    }
  }
  function showActions(state, root) {
    state = state || root;
    root = root || state;
    var terminal = state.stage === "completed" || state.stage === "failed" || state.stage === "cancelled" || state.stage === "skipped";
    var needsReview = state.stage === "needs_review";
    // The aggregate state may come from a descendant task. It is the action
    // target, while the root remains the stable card and title.
    document.getElementById("pause-job").hidden = terminal || needsReview || !!state.paused;
    document.getElementById("resume-job").hidden = terminal || needsReview || !state.paused;
    document.getElementById("cancel-job").hidden = terminal || needsReview || !!state.cancel_requested;
    document.getElementById("retry-job").hidden = state.stage !== "failed";
    document.getElementById("torrent-actions").hidden = !(state.stage === "downloading" || state.stage === "failed");
  }
  // torrentControl talks to the client, not just to the workflow: pausing the
  // job alone leaves the torrent running, and deleting keeps the files.
  async function torrentControl(action) {
    if (!currentJob || loading) return;
    if (action === "delete" && !window.confirm("从 qBittorrent 移除这个种子吗？已下载的文件会保留。")) return;
    setBusy(true);
    setStatus("info", "正在处理种子");
    try {
      var response = await fetch("/v1/jobs/" + encodeURIComponent(currentActionJobID) + "/download/control", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({action: action})});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", (body && (body.error || body.code)) || "没有执行。");
        return;
      }
      var done = {pause: "种子已暂停，文件保留。", resume: "种子已继续。", recheck: "已请求重新校验。", delete: "已从 qBittorrent 移除，文件保留。"};
      setStatus("ok", done[action] || "已完成。");
    } catch (err) {
      setStatus("fail", "请求中断。");
    } finally {
      setBusy(false);
    }
    openJob(currentJob.job_id);
  }
  async function openReview(id) {
    var box = document.getElementById("review-box");
    box.hidden = false;
    box.innerHTML = "<p>正在读取核对内容</p>";
    try {
      var response = await fetch("/v1/jobs/" + encodeURIComponent(id) + "/review", {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        box.innerHTML = "<p>核对内容没有读到。" + (body && body.code ? "（" + escapeText(body.code) + "）" : "") + "</p>";
        return;
      }
      var html = "<h3>待核对</h3><p>" + escapeText(body.message || "") + "</p><p class=\"meta\">期望：" + escapeText(body.expected_title || "") + (body.expected_artist ? " · " + escapeText(body.expected_artist) : "") + "</p>";
      html += "<p class=\"meta\">" + (body.sites || []).map(function (site) { return escapeText(site.site) + "：" + escapeText(site.status) + "（" + site.candidate_count + " 个结果" + (site.exact ? "，有精确匹配" : "") + (site.limited ? "，未搜全" : "") + (site.reason ? "，" + escapeText(site.reason) : "") + ")"; }).join("<br>") + "</p>";
      var candidates = body.candidates || [];
      if (candidates.length) {
        html += "<p>候选（只列出已观测到的结果）：</p>";
        candidates.forEach(function (candidate, index) {
          html += '<label class="candidate"><input type="radio" name="review-candidate" value="' + escapeText(candidate.candidate_id) + '" data-site="' + escapeText(candidate.site) + '"' + (index === 0 ? " checked" : "") + "> " + (candidate.exact ? '<span class="candidate-tag">精确</span> ' : '') + escapeText(candidate.title) + " · " + escapeText((candidate.artists || []).join(" / ")) + " · " + escapeText(candidate.site) + (candidate.quality ? " · " + escapeText(candidate.quality) : "") + (candidate.free ? " · FL 免费" : "") + (candidate.seeders != null ? " · 做种 " + candidate.seeders : "") + "</label>";
        });
      } else {
        html += "<p>没有观测到的候选。</p>";
      }
      var allowed = {};
      (body.actions || []).forEach(function (action) { allowed[action.action] = action; });
      html += '<p id="review-actions">';
      if (body.ai_review_available) html += '<button type="button" id="review-ai">AI 核对单项</button> ';
      if (allowed.accept && allowed.accept.allowed) html += '<button type="button" id="review-accept" class="primary">接受选中</button> ';
      else if (allowed.accept) html += '<span class="meta">接受不可用：' + escapeText(allowed.accept.reason || "") + "</span> ";
      if (allowed.retry && allowed.retry.allowed) html += '<button type="button" id="review-retry">重试</button> ';
      else if (allowed.retry) html += '<span class="meta">重试不可用：' + escapeText(allowed.retry.reason || "") + "</span> ";
      if (allowed.skip && allowed.skip.allowed) html += '<button type="button" id="review-skip">跳过</button>';
      else if (allowed.skip) html += '<span class="meta">跳过不可用：' + escapeText(allowed.skip.reason || "") + "</span>";
      // A saved torrent is the point where the album can go to qBittorrent.
      // The token checkpoint has the bytes too: downloading spends nothing
      // more, so it is offered there as well.
      if (body.review_kind === "candidate" || body.review_kind === "token") html += ' <button type="button" id="review-download" class="primary">继续下载</button>';
      html += "</p>";
      box.innerHTML = html;
      var aiReview = document.getElementById("review-ai");
      if (aiReview) aiReview.addEventListener("click", function () { reviewAction("ai"); });
      var accept = document.getElementById("review-accept");
      if (accept) accept.addEventListener("click", function () { reviewAction("accept"); });
      var retry = document.getElementById("review-retry");
      if (retry) retry.addEventListener("click", function () { reviewAction("retry"); });
      var skip = document.getElementById("review-skip");
      if (skip) skip.addEventListener("click", function () { reviewAction("skip"); });
      var download = document.getElementById("review-download");
      if (download) download.addEventListener("click", function () { reviewDownload(); });
    } catch (err) {
      box.innerHTML = "<p>核对内容读取中断。</p>";
    }
  }
  async function reviewAction(action) {
    if (!currentJob || loading) return;
    var message = action === "skip" ? "跳过这条任务吗？跳过后不再继续处理。" : (action === "retry" ? "重试这条任务吗？" : "");
    if (message && !window.confirm(message)) return;
    var site = "";
    var candidateID = "";
    var autoSkipped = false;
    if (action === "accept") {
      var picked = document.querySelector("input[name=\"review-candidate\"]:checked");
      if (!picked) { setStatus("fail", "先选一个候选。"); return; }
      site = picked.getAttribute("data-site");
      candidateID = picked.value;
    }
    setBusy(true);
    setStatus("info", action === "ai" ? "AI 正在核对候选" : "正在处理核对");
    try {
      var response = await fetch("/v1/jobs/" + encodeURIComponent(currentReviewJobID) + "/review", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({action: action, site: site, candidate_id: candidateID})});
      var body = await response.json();
      if (!response.ok && action === "ai" && body && body.code === "AI_NO_CONFIRMED_MATCH") {
        setStatus("info", "AI 没有确认候选，正在自动结束本轮核对");
        response = await fetch("/v1/jobs/" + encodeURIComponent(currentReviewJobID) + "/review", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({action: "skip"})});
        body = await response.json();
        if (response.ok && body && body.ok && body.stage === "skipped") {
          autoSkipped = true;
          setStatus("review", "AI 没有确认安全候选，已自动结束本轮，避免继续留在待核对。");
        }
      }
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", (body && body.message) || ("核对操作失败。" + (body && body.code ? "（" + body.code + "）" : "")));
        return;
      }
      if (Number(body.retry_after_ns || 0) > Date.now() * 1000000) {
        setStatus("ok", "已排除人工核对并进入后台冷却重试，将在 " + new Date(Number(body.retry_after_ns) / 1000000).toLocaleTimeString([], {hour:"2-digit", minute:"2-digit"}) + " 自动继续。");
      } else if (body.held || body.stage === "needs_review") {
        setStatus("review", body.message || "已提交余额对账，稍后自动收敛。");
      } else if (body.stage === "fallback") {
        setStatus("ok", "已自动切换流媒体回退，未重复使用令牌。");
      } else if (body.stage === "skipped") {
        setStatus("review", autoSkipped ? "AI 没有确认安全候选，已自动结束本轮，避免继续留在待核对。" : "没有可安全执行的后续路径，已自动结束。");
      } else {
        setStatus(action === "skip" ? "review" : "ok", action === "accept" ? "已接受候选，继续处理。" : (action === "retry" ? "已自动重试。" : "已自动处理。"));
      }
    } catch (err) {
      setStatus("fail", "核对操作中断。");
    } finally {
      setBusy(false);
    }
    openJob(currentJob.job_id);
  }
  async function reviewDownload() {
    if (!currentJob || loading) return;
    setBusy(true);
    setStatus("info", "正在交给 qBittorrent");
    try {
      var response = await fetch("/v1/jobs/" + encodeURIComponent(currentReviewJobID) + "/download", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", (body && body.error) || ("没有开始下载。" + (body && body.code ? "（" + body.code + "）" : "")));
        return;
      }
      setStatus("ok", "已交给 qBittorrent。");
    } catch (err) {
      setStatus("fail", "下载请求中断。");
    } finally {
      setBusy(false);
    }
    openJob(currentJob.job_id);
  }
  async function controlJob(action, message) {
    if (!currentJob || loading) return;
    if (message) {
      askConfirm(message, function () { runControlJobConfirmed(action); });
      return;
    }
    await runControlJobConfirmed(action);
  }
  async function runControlJobConfirmed(action) {
    if (!currentJob || loading) return;
    setBusy(true);
    setStatus("info", "正在处理");
    try {
      // A downloading job is controlled on both sides: the workflow task and
      // the qBittorrent torrent. Cancel means "remove the torrent, keep the
      // files" there; pausing the task alone would leave the torrent running.
      var downloading = currentActionStage === "downloading";
      var path = "/v1/jobs/" + encodeURIComponent(currentActionJobID) + (downloading ? "/download/control" : "/control");
      var payload = downloading ? {action: action === "cancel" ? "delete" : action} : {action: action};
      var response = await fetch(path, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(payload)});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) {
        setStatus("fail", (body && (body.error || body.code)) || "操作失败。");
        return;
      }
      var done = {pause: "已暂停。", resume: "已继续。", cancel: "已取消。", delete: "已取消，并从 qBittorrent 移除该种子（已下载的文件保留）。"};
      setStatus("ok", done[payload.action] || "已完成。");
    } catch (err) {
      setStatus("fail", "操作失败。");
    } finally {
      setBusy(false);
    }
    openJob(currentJob.job_id);
  }
  async function retryJob() {
    if (!currentJob || loading) return;
    askConfirm("重新执行这条任务？", async function () {
      setBusy(true);
      setStatus("info", "正在重试");
      try {
        var response = await fetch("/v1/jobs/" + encodeURIComponent(currentActionJobID) + "/review", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({action: "retry"})});
        var body = await response.json();
        if (!response.ok || !body || !body.ok) {
          setStatus("fail", "重试失败。" + (body && body.code ? "（" + body.code + "）" : ""));
          return;
        }
        setStatus("ok", "已重试。");
      } catch (err) {
        setStatus("fail", "重试中断。");
      } finally {
        setBusy(false);
      }
      openJob(currentJob.job_id);
    });
  }
  async function reloadThen(kind, text) {
    setBusy(false);
    await load();
    setStatus(kind, text);
  }
  var loadSeq = 0;
  var viewLoaded = {};
  var lastTasksSig = "";
  function fetchJSON(url, timeoutMs) {
    return fetchTimeout(url, {}, timeoutMs || 10000).then(function (r) { return r.json(); }).catch(function () { return null; });
  }
  function tasksSignature() {
    var counts = globalJobCounts || {};
    var head = jobs.slice(0, 40).map(function (j) {
      return (j.job_id || "") + ":" + (j.stage || "") + ":" + (j.execution_state || "") + ":" + (j.updated_ns || 0);
    }).join("|");
    return [view, taskFilter, activeCount, pipelinePaused ? 1 : 0, counts.total || 0, counts.queued || 0, counts.review || 0, counts.failed || 0, counts.finished || 0, jobs.length, jobsNext, head].join("#");
  }
  async function load(quiet) {
    if (quiet && (loading || document.hidden)) return;
    var seq = ++loadSeq;
    var reqView = view;
    loading = true;
    var hasCache = !!viewLoaded[reqView];
    if (!quiet) {
      if (hasCache && detail.hidden) {
        // Stale-While-Revalidate：秒切已缓存视图，后台静默更新
        render();
      } else {
        setBusy(true);
        setStatus("info", "正在读取");
      }
    }
    if (viewAliases[reqView]) reqView = viewAliases[reqView];
    try {
      if (reqView === "acquire") {
        var acqRes = await Promise.all([fetchJSON("/v1/sites"), fetchJSON("/v1/playlists"), fetchJSON("/v1/subscriptions")]);
        if (seq !== loadSeq) return;
        if (acqRes[0] && Array.isArray(acqRes[0].sites)) siteRows = acqRes[0].sites;
        if (acqRes[1] && Array.isArray(acqRes[1].playlists)) playlistRows = acqRes[1].playlists;
        if (acqRes[2] && Array.isArray(acqRes[2].subscriptions)) subscriptionRows = acqRes[2].subscriptions;
      } else if (reqView === "settings") {
        var setCalls = [
          fetchJSON("/v1/sites"),
          fetchJSON("/v1/settings/proxy"),
          fetchJSON("/v1/settings/ai"),
          fetchJSON("/v1/settings/qbittorrent"),
          fetchJSON("/v1/settings/solver"),
          fetchJSON("/v1/settings/lyrics"),
          fetchJSON("/v1/settings/discogs"),
          fetchJSON("/v1/settings/library"),
          fetchJSON("/v1/settings/servers"),
          fetchJSON("/v1/migration"),
          fetchJSON("/v1/settings/download"),
          fetchJSON("/v1/settings/cookies"),
          fetchJSON("/v1/settings/streaming/netease"),
          fetchJSON("/v1/settings/streaming/qobuz"),
          fetchJSON("/v1/settings/streaming/applemusic")
        ];
        if (settingsTab === "logs") setCalls.push(fetchJSON("/v1/logs"));
        var setRes = await Promise.all(setCalls);
        if (seq !== loadSeq) return;
        if (setRes[0] && Array.isArray(setRes[0].sites)) siteRows = setRes[0].sites;
        if (setRes[1] && setRes[1].ok) outboundProxy = setRes[1].proxy;
        if (setRes[2] && setRes[2].ok) aiSettings = setRes[2].ai;
        if (setRes[3] && setRes[3].ok) qbtSettings = setRes[3].qbittorrent;
        if (setRes[4] && setRes[4].ok) { solverSettings = setRes[4].solver; solverRuntime = setRes[4].runtime; }
        if (setRes[5] && setRes[5].ok) lyricsSettings = setRes[5].lyrics;
        if (setRes[6] && setRes[6].ok) discogsSettings = setRes[6].discogs;
        if (setRes[7] && setRes[7].ok) librarySettings = setRes[7].library;
        if (setRes[8] && setRes[8].ok) serverSettings = setRes[8].servers;
        if (setRes[9] && setRes[9].ok) migrationReport = setRes[9];
        if (setRes[10] && setRes[10].ok) {
          downloadSettings = setRes[10];
          streamingOrder = (downloadSettings.streaming_order && downloadSettings.streaming_order.length) ? downloadSettings.streaming_order.slice() : (downloadSettings.streaming_sources || []).map(function (step) { return step.name; });
        }
        if (setRes[11] && Array.isArray(setRes[11].sites)) cookieSettings = setRes[11].sites;
        if (setRes[12] && setRes[12].ok) neteaseStatus = setRes[12];
        if (setRes[13] && setRes[13].ok) qobuzStatus = setRes[13];
        if (setRes[14] && setRes[14].ok) appleMusicStatus = setRes[14];
        if (setRes[15]) {
          logRows = Array.isArray(setRes[15].tasks) ? setRes[15].tasks : [];
          logEvents = Array.isArray(setRes[15].events) ? setRes[15].events : [];
        }
      } else if (reqView === "library") {
        var dupPath = "/v1/library/duplicates/status" + (duplicateRows.length ? "" : "?include=result");
        var libRes = await Promise.all([
          fetchJSON("/v1/library/automation"),
          fetchJSON("/v1/library", 15000),
          fetchJSON("/v1/library/transcode"),
          fetchJSON(dupPath)
        ]);
        if (seq !== loadSeq) return;
        if (libRes[0] && libRes[0].ok) libraryAutomation = libRes[0];
        if (libRes[1] && Array.isArray(libRes[1].entries)) libraryRows = libRes[1].entries;
        if (libRes[1]) catalogAllowedBase = libRes[1].catalog_base_url || "";
        if (libRes[2] && Array.isArray(libRes[2].receipts)) transcodeRows = libRes[2].receipts;
        if (libRes[3] && libRes[3].ok) {
          duplicateScanStatus = libRes[3].status || duplicateScanStatus;
          if (libRes[3].result && Array.isArray(libRes[3].result.groups)) duplicateRows = libRes[3].result.groups;
        }
      } else {
        var jobsURL = (reqView === "review" || (reqView === "tasks" && taskFilter === "review")) ? "/v1/jobs?review=1&counts=1" : "/v1/jobs?roots=1&counts=1&live=1";
        var tasks = [fetchTimeout(jobsURL, {}, 25000).then(async function (r) {
          var data = null;
          try { data = await r.json(); } catch (_) {}
          return {ok: r.ok && !!(data && data.ok), status: r.status, data: data};
        })];
        if (reqView === "overview") {
          tasks.push(fetchJSON("/v1/library/automation"));
        }
        var settled = await Promise.all(tasks);
        if (seq !== loadSeq) return;
        var jobsRes = settled[0];
        if (jobsRes && jobsRes.ok) {
          var body = jobsRes.data;
          jobs = Array.isArray(body.jobs) ? body.jobs : [];
          jobsNext = body.next ? body.next : "";
          globalJobCounts = body.counts || null;
          activeCount = body.active_count || 0;
          pipelinePaused = !!body.pipeline_paused;
          autoReviewStatus = body.auto_review || autoReviewStatus;
          lastLoadedAt = Date.now();
        } else {
          var errMsg = (jobsRes && jobsRes.data && (jobsRes.data.error || jobsRes.data.code)) || ("HTTP " + (jobsRes ? jobsRes.status : 0));
          setStatus("fail", "读取任务列表失败（" + errMsg + "），已保留上次显示。");
        }
        if (settled[1] && settled[1].ok) libraryAutomation = settled[1];
      }
      if (seq !== loadSeq) return;
      viewLoaded[reqView] = true;
      var skipRedraw = false;
      if ((quiet || hasCache) && (reqView === "tasks" || reqView === "queue" || reqView === "review")) {
        var nextSig = tasksSignature();
        if (nextSig === lastTasksSig && list.childElementCount > 0) {
          skipRedraw = true;
          updateOpsState({counts: globalJobCounts, active_count: activeCount, pipeline_paused: pipelinePaused, auto_review: autoReviewStatus});
        } else {
          lastTasksSig = nextSig;
        }
      }
      if (!skipRedraw && detail.hidden && !(quiet && userEditingForm())) render();
      arm();
    } catch (err) {
      if (seq === loadSeq && !quiet && !hasCache) setStatus("fail", "读取超时或失败，请点顶部标签重试。");
    } finally {
      if (seq === loadSeq) {
        loading = false;
        if (!quiet) setBusy(false);
      }
    }
  }
  var jobsExpanded = false;
  async function loadMoreReview() {
    if (!jobsNext || loading) return;
    setBusy(true);
    setStatus("info", "正在加载更多任务...");
    try {
      var q = (view === "review" || (view === "tasks" && taskFilter === "review")) ? "review=1" : "roots=1";
      var response = await fetch("/v1/jobs?" + q + "&after=" + encodeURIComponent(jobsNext), {headers: {Accept: "application/json"}});
      var body = await response.json();
      if (!response.ok || !body || !body.ok) { setStatus("fail", "没有读到更多任务。"); return; }
      var seen = {};
      jobs.forEach(function (job) { seen[job.job_id || job.root_id || ""] = true; });
      var added = 0;
      (body.jobs || []).forEach(function (job) {
        var key = job.job_id || job.root_id || "";
        if (!key || !seen[key]) { jobs.push(job); seen[key] = true; added++; }
      });
      jobsNext = body.next || "";
      if (added > 0) jobsExpanded = true;
      render();
      setStatus("ok", added > 0 ? ("新增显示 " + added + " 条，当前共 " + jobs.length + " 条。") : "没有更多新任务了。");
    } catch (err) {
      setStatus("fail", "读取中断。");
    } finally {
      setBusy(false);
    }
  }
  var timer = 0;
  function arm() {
    clearTimeout(timer);
    if (document.hidden || jobsExpanded) return;
    if (view !== "overview" && view !== "tasks" && view !== "queue" && view !== "review") return;
    var queued = checkCount(globalJobCounts || {}, "queued");
    if (activeCount <= 0 && queued <= 0) return;
    timer = setTimeout(function () { load(true); }, (view === "overview" || view === "tasks") ? (activeCount > 0 ? 5000 : 30000) : (activeCount > 0 ? 2500 : 15000));
  }
  function switchView(nextView) {
    if (!nextView) return;
    if (viewAliases[nextView]) nextView = viewAliases[nextView];
    if (lyricsBackfillPoll) { clearInterval(lyricsBackfillPoll); lyricsBackfillPoll = 0; }
    view = nextView;
    jobsExpanded = false;
    closeDrawer();
    closeConfirm();
    setStatus("", "");
    lastTasksSig = "";
    load();
  }
  var paletteItems = [
    {label: "去往：概览（流水线与维护实时总览）", hint: "页面 · 1", run: function () { switchView("overview"); }},
    {label: "去往：获取（歌单导入 / 搜索 / 订阅）", hint: "页面 · 2 /", run: function () { switchView("acquire"); setTimeout(function () { var q = document.getElementById("search-query"); if (q) q.focus(); }, 30); }},
    {label: "去往：任务（筛选与批量队列）", hint: "页面 · 3", run: function () { switchView("tasks"); }},
    {label: "去往：曲库（维护计划与本地文件）", hint: "页面 · 4", run: function () { libraryTab = "maintain"; switchView("library"); }},
    {label: "去往：曲库低频工具（去重复核 / WAV 转码 / 合辑 / NCM）", hint: "曲库", run: function () { libraryTab = "tools"; switchView("library"); }},
    {label: "设置：下载源（Qobuz / 四站 PT / 流媒体回退）", hint: "设置", run: function () { settingsTab = "download"; switchView("settings"); }},
    {label: "设置：目录与网络（音乐库目录 / 出站代理 / qBittorrent）", hint: "设置", run: function () { settingsTab = "general"; switchView("settings"); }},
    {label: "设置：元数据与 AI（歌词封面 LrcApi / Discogs / AI）", hint: "设置", run: function () { settingsTab = "scrape"; switchView("settings"); }},
    {label: "设置：媒体服务器（Plex / Navidrome / Roon）", hint: "设置", run: function () { settingsTab = "media"; switchView("settings"); }},
    {label: "设置：系统与运行日志", hint: "设置", run: function () { settingsTab = "logs"; switchView("settings"); }},
    {label: "动作：全部运行曲库维护计划", hint: "曲库养护", run: function () { libraryTab = "maintain"; switchView("library"); setTimeout(runLibraryAutomationNow, 80); }},
    {label: "动作：一键全库刮削（标签·歌手·专辑·封面·歌词）", hint: "曲库养护", run: function () { libraryTab = "maintain"; switchView("library"); setTimeout(runWholeLibraryScrape, 80); }},
    {label: "动作：一键全库音质升级", hint: "曲库养护", run: function () { libraryTab = "maintain"; switchView("library"); setTimeout(runWholeLibraryUpgrade, 80); }},
    {label: "动作：一键补全单曲所属专辑", hint: "曲库养护", run: function () { libraryTab = "maintain"; switchView("library"); setTimeout(runWholeLibraryExpansion, 80); }},
    {label: "动作：AI 核对全部待定任务", hint: "任务队列", run: function () { taskFilter = "review"; switchView("tasks"); setTimeout(reviewAllAI, 80); }},
    {label: "动作：切换浅色 / 暗色 / 跟随系统主题", hint: "外观", run: function () { cycleTheme(); }}
  ];
  var paletteIndex = 0;
  var paletteFiltered = [];
  function renderPaletteList() {
    var ul = document.getElementById("palette-list");
    if (!ul) return;
    if (!paletteFiltered.length) {
      ul.innerHTML = '<li class="palette-item"><small>没有匹配的命令</small></li>';
      return;
    }
    if (paletteIndex >= paletteFiltered.length) paletteIndex = 0;
    ul.innerHTML = paletteFiltered.map(function (item, idx) {
      return '<li class="palette-item" role="option" data-palette-idx="' + idx + '" aria-selected="' + (idx === paletteIndex ? "true" : "false") + '"><span>' + escapeText(item.label) + '</span><small>' + escapeText(item.hint || "") + '</small></li>';
    }).join("");
  }
  function openPalette() {
    var bd = document.getElementById("palette-backdrop");
    var inp = document.getElementById("palette-input");
    if (!bd || !inp) return;
    bd.hidden = false;
    inp.value = "";
    paletteFiltered = paletteItems.slice();
    paletteIndex = 0;
    renderPaletteList();
    setTimeout(function () { inp.focus(); }, 10);
  }
  function closePalette() {
    var bd = document.getElementById("palette-backdrop");
    if (bd) bd.hidden = true;
  }
  function applyThemePref(pref) {
    var root = document.documentElement;
    var btn = document.getElementById("toggle-theme");
    if (pref === "light" || pref === "dark") root.setAttribute("data-theme", pref);
    else root.removeAttribute("data-theme");
    if (btn) btn.textContent = pref === "light" ? "浅色" : (pref === "dark" ? "暗色" : "跟随系统");
  }
  function cycleTheme() {
    var cur = "";
    try { cur = localStorage.getItem("musicops-theme") || ""; } catch (e) {}
    var next = cur === "" ? "light" : (cur === "light" ? "dark" : "");
    try {
      if (next) localStorage.setItem("musicops-theme", next);
      else localStorage.removeItem("musicops-theme");
    } catch (e) {}
    applyThemePref(next);
  }
  (function initThemeAndOverlays() {
    var saved = "";
    try { saved = localStorage.getItem("musicops-theme") || ""; } catch (e) {}
    applyThemePref(saved);
    var tBtn = document.getElementById("toggle-theme");
    if (tBtn) tBtn.addEventListener("click", cycleTheme);
    var pBtn = document.getElementById("open-palette");
    if (pBtn) pBtn.addEventListener("click", openPalette);
    var pBd = document.getElementById("palette-backdrop");
    if (pBd) pBd.addEventListener("click", function (ev) { if (ev.target === pBd) closePalette(); });
    var pInp = document.getElementById("palette-input");
    if (pInp) {
      pInp.addEventListener("input", function () {
        var q = pInp.value.trim().toLowerCase();
        paletteFiltered = !q ? paletteItems.slice() : paletteItems.filter(function (it) {
          return (it.label + " " + (it.hint || "")).toLowerCase().indexOf(q) >= 0;
        });
        paletteIndex = 0;
        renderPaletteList();
      });
      pInp.addEventListener("keydown", function (ev) {
        if (ev.key === "ArrowDown") { ev.preventDefault(); paletteIndex = Math.min(paletteFiltered.length - 1, paletteIndex + 1); renderPaletteList(); }
        else if (ev.key === "ArrowUp") { ev.preventDefault(); paletteIndex = Math.max(0, paletteIndex - 1); renderPaletteList(); }
        else if (ev.key === "Enter") {
          ev.preventDefault();
          var chosen = paletteFiltered[paletteIndex];
          closePalette();
          if (chosen && chosen.run) chosen.run();
        } else if (ev.key === "Escape") {
          ev.preventDefault();
          closePalette();
        }
      });
    }
    var pList = document.getElementById("palette-list");
    if (pList) pList.addEventListener("click", function (ev) {
      var li = ev.target.closest("[data-palette-idx]");
      if (!li) return;
      var chosen = paletteFiltered[Number(li.getAttribute("data-palette-idx"))];
      closePalette();
      if (chosen && chosen.run) chosen.run();
    });
    var dBd = document.getElementById("drawer-backdrop");
    if (dBd) dBd.addEventListener("click", closeDrawer);
    var cYes = document.getElementById("confirm-yes");
    var cNo = document.getElementById("confirm-no");
    if (cYes) cYes.addEventListener("click", function () { var fn = pendingConfirm; closeConfirm(); if (fn) fn(); });
    if (cNo) cNo.addEventListener("click", closeConfirm);
  })();
  document.getElementById("nav").addEventListener("click", function (event) {
    var button = event.target.closest("button");
    if (!button || !button.getAttribute("data-view")) return;
    switchView(button.getAttribute("data-view"));
  });
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      clearTimeout(timer);
      if (queueTimer) { clearTimeout(queueTimer); queueTimer = null; }
    } else if (view === "overview" || view === "tasks" || view === "queue" || view === "review") {
      load(true);
    }
  });
  document.addEventListener("keydown", function (event) {
    if ((event.ctrlKey || event.metaKey) && (event.key === "k" || event.key === "K")) {
      event.preventDefault();
      var pBd = document.getElementById("palette-backdrop");
      if (pBd && !pBd.hidden) closePalette(); else openPalette();
      return;
    }
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    var pBdOpen = document.getElementById("palette-backdrop");
    if (pBdOpen && !pBdOpen.hidden) return;
    var activeTag = document.activeElement ? (document.activeElement.tagName || "").toUpperCase() : "";
    if (event.key === "Escape") {
      if (pendingConfirm) { closeConfirm(); return; }
      if (!detail.hidden) { closeDrawer(); return; }
      if (activeTag === "INPUT" || activeTag === "TEXTAREA" || activeTag === "SELECT") {
        document.activeElement.blur();
      }
      return;
    }
    if (activeTag === "INPUT" || activeTag === "TEXTAREA" || activeTag === "SELECT") return;
    if (event.key === "/") {
      event.preventDefault();
      if (view !== "acquire") switchView("acquire");
      setTimeout(function () { var q = document.getElementById("search-query"); if (q) q.focus(); }, 30);
    } else if (event.key >= "1" && event.key <= "5") {
      var order = ["overview", "acquire", "tasks", "library", "settings"];
      var target = order[Number(event.key) - 1];
      if (target && target !== view) switchView(target);
    }
  });
  (function initDesktopChrome() {
    var rt = window.runtime;
    var ctrl = document.getElementById("win-controls");
    if (!rt || !ctrl || typeof rt.WindowMinimise !== "function") return;
    ctrl.hidden = false;
    var minBtn = document.getElementById("win-min");
    var maxBtn = document.getElementById("win-max");
    var closeBtn = document.getElementById("win-close");
    if (minBtn) minBtn.addEventListener("click", function () { rt.WindowMinimise(); });
    if (maxBtn) maxBtn.addEventListener("click", function () { rt.WindowToggleMaximise(); });
    if (closeBtn) closeBtn.addEventListener("click", function () { if (typeof rt.WindowHide === "function") rt.WindowHide(); else rt.Quit(); });
    var bar = document.querySelector(".app-bar");
    if (bar) bar.addEventListener("dblclick", function (e) { if (!e.target.closest("button, a, input")) rt.WindowToggleMaximise(); });
  })();
  list.addEventListener("click", function (event) {
    var goViewBtn = event.target.closest("button[data-go-view]");
    if (goViewBtn) { switchView(goViewBtn.getAttribute("data-go-view")); return; }
    var goTasksBtn = event.target.closest("button[data-go-tasks]");
    if (goTasksBtn) { taskFilter = goTasksBtn.getAttribute("data-go-tasks") || "all"; switchView("tasks"); return; }
    var subTabButton = event.target.closest("button[data-subtab]");
    if (subTabButton) {
      var parts = (subTabButton.getAttribute("data-subtab") || "").split(":");
      if (parts.length === 2) {
        if (parts[0] === "sites") siteTab = parts[1];
        else if (parts[0] === "library") libraryTab = parts[1];
        else if (parts[0] === "settings") {
          settingsTab = parts[1];
          if (settingsTab === "logs" && !logRows.length && !logEvents.length) { load(true); return; }
        }
        render();
      }
      return;
    }
    var filterButton = event.target.closest("button[data-task-filter]");
    if (filterButton) {
      var nextFilter = filterButton.getAttribute("data-task-filter") || "all";
      var switchedReview = (taskFilter === "review") !== (nextFilter === "review");
      taskFilter = nextFilter;
      selectedJobs = {};
      if (switchedReview) {
        jobsExpanded = false;
        jobsNext = "";
        load();
      } else {
        render();
      }
      return;
    }
    if (event.target.closest("#review-more") && !loading) { loadMoreReview(); return; }
    var selectButton = event.target.closest("button[data-batch-select]");
    if (selectButton) { setBatchSelection(selectButton.getAttribute("data-batch-select")); return; }
    var batchButton = event.target.closest("button[data-batch-action]");
    if (batchButton && !loading) { batchAction(batchButton.getAttribute("data-batch-action")); return; }
    var button = event.target.closest("button[data-job]");
    if (!button || loading) return;
    openJob(button.getAttribute("data-job"));
  });
  list.addEventListener("change", function (event) {
    var box = event.target.closest("input[data-batch]");
    if (!box) return;
    selectedJobs[box.getAttribute("data-batch")] = box.checked;
    updateBatchCount();
  });
  document.getElementById("back").addEventListener("click", function () {
    if (loading) return;
    closeDrawer();
  });
  document.getElementById("pause-job").addEventListener("click", function () { controlJob("pause", ""); });
  document.getElementById("resume-job").addEventListener("click", function () { controlJob("resume", ""); });
  document.getElementById("cancel-job").addEventListener("click", function () { controlJob("cancel", "取消后未开始的阶段不会继续，确定取消吗？"); });
  document.getElementById("retry-job").addEventListener("click", retryJob);
  document.getElementById("torrent-pause").addEventListener("click", function () { torrentControl("pause"); });
  document.getElementById("torrent-resume").addEventListener("click", function () { torrentControl("resume"); });
  document.getElementById("torrent-recheck").addEventListener("click", function () { torrentControl("recheck"); });
  document.getElementById("torrent-delete").addEventListener("click", function () { torrentControl("delete"); });
  load();
})();
`
